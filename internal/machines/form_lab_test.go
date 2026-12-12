//go:build lab && install

package machines

import (
	"crypto/rand"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/catalog"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/install"
	"github.com/Alexandru-Arhip/lanvoy/internal/kube"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// The lab's blank members, and where their Redfish interfaces answer.
var labMembers = []struct{ name, iface string }{
	{"lab-m1", "192.168.150.1:8017"},
	{"lab-m2", "192.168.150.1:8018"},
	{"lab-m3", "192.168.150.1:8019"},
}

// labClusterSubnet is the plan's subnet on the lab's data network that the
// cluster's traffic runs on, without a VLAN.
const labClusterSubnet = 4

// labExtraDisks are the empty disks each member has besides its own, by
// their letter after vd, as lab/lab.sh's extra_disks gives them.
var labExtraDisks = map[string][]struct{ letter, size string }{
	"lab-m1": {{"b", "2G"}, {"c", "2G"}, {"d", "2G"}},
	"lab-m3": {{"b", "20G"}, {"c", "20G"}},
}

// labMemberBlank makes a member as make lab-up leaves it: off, defined as
// before, with empty disks and firmware variables of its own. A disk pulled
// while it ran returns with its definition.
func labMemberBlank(t *testing.T, name, definition string) {
	t.Helper()
	domainName := "lanvoy-" + name
	if domain(t, "domstate", domainName) != "shut off" {
		virsh(t, "destroy", domainName)
	}
	virsh(t, "define", definition)
	virsh(t, "vol-delete", "--pool", "lanvoy-lab", domainName+".qcow2")
	virsh(t, "vol-create-as", "lanvoy-lab", domainName+".qcow2", "20G", "--format", "qcow2")
	for _, disk := range labExtraDisks[name] {
		virsh(t, "vol-delete", "--pool", "lanvoy-lab", domainName+"-"+disk.letter+".qcow2")
		virsh(t, "vol-create-as", "lanvoy-lab", domainName+"-"+disk.letter+".qcow2", disk.size, "--format", "qcow2")
	}
	virsh(t, "start", "--paused", "--reset-nvram", domainName)
	virsh(t, "destroy", domainName)
}

// labClusterFixture is Lanvoy as it serves, with the three blank members'
// interfaces connected and each member inspected, the plan's lab subnet and
// the data subnet for the cluster's traffic, the catalog's images, the boot
// image and the company's emergency key.
func labClusterFixture(t *testing.T) (*Service, *changes.Engine, int64, []Machine, *fakeAddresses, *recordtest.DB) {
	t.Helper()
	image := os.Getenv("LANVOY_BOOT_IMAGE")
	if image == "" {
		t.Fatal("LANVOY_BOOT_IMAGE names no boot image; run make lab-cluster")
	}
	for _, m := range labMembers {
		if state := domain(t, "domstate", "lanvoy-"+m.name); state != "shut off" {
			t.Fatalf("%s is %s; make lab-up leaves it shut off", m.name, state)
		}
		definition := filepath.Join(t.TempDir(), m.name+".xml")
		if err := os.WriteFile(definition, []byte(domain(t, "dumpxml", "lanvoy-"+m.name)), 0o600); err != nil {
			t.Fatal(err)
		}
		labMemberBlank(t, m.name, definition)
		t.Cleanup(func() { labMemberBlank(t, m.name, definition) })
	}
	db := recordtest.New(t)
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, err := secrets.New(key)
	if err != nil {
		t.Fatal(err)
	}
	var grace int64
	if err := db.Core.QueryRow(t.Context(), "INSERT INTO accounts.people (name) VALUES ('Grace Example') RETURNING id").Scan(&grace); err != nil {
		t.Fatal(err)
	}
	svc := New(db.Core, box, sshconn.Client{})
	labUseAssets(svc, db)
	svc.UseFlags(flags.New(db.Core))
	engine := changes.New(db.Core, fakeApprovers{admin: grace}, svc.Kinds())
	plan := newFakeAddresses()
	plan.subnets[2] = fakeSubnet{network: netip.MustParsePrefix("192.168.150.0/24"), gateway: netip.MustParseAddr(labGateway),
		dns: []netip.Addr{netip.MustParseAddr(labGateway)}, domain: "lab"}
	plan.subnets[labClusterSubnet] = fakeSubnet{network: netip.MustParsePrefix("10.150.30.0/24")}
	plan.nextIn = map[int64]netip.Addr{2: netip.MustParseAddr("192.168.150.40"), labClusterSubnet: netip.MustParseAddr("10.150.30.11")}
	svc.UseAddresses(plan)
	for _, id := range []int{2, labClusterSubnet} {
		network := plan.subnets[int64(id)].network.String()
		if _, err := db.Core.Exec(t.Context(), "INSERT INTO facts.subnets (id, network) OVERRIDING SYSTEM VALUE VALUES ($1, $2)", id, network); err != nil {
			t.Fatal(err)
		}
	}
	labServe(t, svc)
	svc.UseBootImage(image)
	svc.UseImages(labImages{Store: catalog.New(db.Core, filepath.Join("..", "..", ".dev", "images"))})
	labKey, err := os.ReadFile(filepath.Join("..", "..", ".dev", "lab_ed25519"))
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(labKey)
	if err != nil {
		t.Fatal(err)
	}
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(t.Context(), grace, EmergencyKeysKind, EmergencyKeysParameters{
			Keys: []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))}})
	})
	var members []Machine
	for _, m := range labMembers {
		labConnectInterface(t, svc, engine, grace, m.iface)
		mi, err := svc.interfaceAt(t.Context(), m.iface, Redfish)
		if err != nil || mi == nil {
			t.Fatalf("%s's interface: %v", m.name, err)
		}
		if err := svc.readHardware(t.Context(), mi.MachineID); err != nil {
			t.Fatal(err)
		}
		params, err := svc.InspectParametersFor(t.Context(), mi.MachineID, 2)
		if err != nil {
			t.Fatal(err)
		}
		if _, report := labStep(t, svc, engine, grace, InspectKind, params); report.State != changes.Succeeded {
			t.Fatalf("inspecting %s: %+v", m.name, report.Steps)
		}
		machine, err := svc.Machine(t.Context(), mi.MachineID)
		if err != nil {
			t.Fatal(err)
		}
		members = append(members, machine)
	}
	return svc, engine, grace, members, plan, db
}

// labDataCard is the card a member's inspection found besides the one it
// reached the gateway on: its card on the data network.
func labDataCard(t *testing.T, svc *Service, m Machine) string {
	t.Helper()
	inspection, err := svc.Inspection(t.Context(), m.ID)
	if err != nil || inspection == nil {
		t.Fatalf("%s's inspection: %v", m.HostName, err)
	}
	for _, c := range inspection.Report.NetworkCards {
		if c.Name != inspection.Report.Reached {
			return c.Name
		}
	}
	t.Fatalf("%s's inspection found no card besides %s: %+v", m.HostName, inspection.Report.Reached, inspection.Report.NetworkCards)
	return ""
}

// TestLabTheMembersFormACluster forms a cluster of the lab's three blank
// members over Redfish, its traffic on the data network; creates and runs
// guests on it; then refuses to remove a member that holds a guest, removes
// an empty one, which leaves two, and adds it back; last, attaches a backup
// server installed on lab-metal. Each part is a subtest, and a part that
// fails skips the rest, but for the members and the backup server.
func TestLabTheMembersFormACluster(t *testing.T) {
	svc, engine, grace, members, plan, db := labClusterFixture(t)
	var c Cluster
	if !t.Run("form", func(t *testing.T) { c = labFormCluster(t, svc, engine, grace, members) }) {
		return
	}
	if !t.Run("guests", func(t *testing.T) { labGuests(t, svc, engine, grace, db, plan, c) }) {
		return
	}
	t.Run("members", func(t *testing.T) { labChangeMembers(t, svc, engine, grace, members, c) })
	t.Run("backups", func(t *testing.T) { labBackups(t, svc, engine, grace, plan, c) })
}

// labFormCluster forms the cluster lab of the three members, and checks
// each takes its ID, with its traffic on the data network.
func labFormCluster(t *testing.T, svc *Service, engine *changes.Engine, grace int64, members []Machine) Cluster {
	ctx := t.Context()
	var choices []MemberChoice
	for i, m := range members {
		choices = append(choices, MemberChoice{Machine: m.ID, Disk: "vda", Name: labMembers[i].name, Card: labDataCard(t, svc, m)})
	}
	params, err := svc.FormClusterParametersFor(ctx, grace, "lab", 2, labClusterSubnet, install.NoSubscription, choices)
	if err != nil {
		t.Fatal(err)
	}
	if _, report := labStep(t, svc, engine, grace, FormClusterKind, params); report.State != changes.Succeeded {
		t.Fatalf("forming: %+v", report.Steps)
	}
	clusters, err := svc.Clusters(ctx)
	if err != nil || len(clusters) != 1 {
		t.Fatalf("clusters: %+v %v", clusters, err)
	}
	c := clusters[0]
	t.Logf("the cluster: %s, ID %s, %+v", c.Name, c.PlatformID, c.Status)
	if c.Name != "lab" || c.Status == nil || !c.Status.Majority || len(c.Status.Members) != 3 || c.ClusterSubnet != labClusterSubnet {
		t.Fatalf("the cluster: %+v %+v", c, c.Status)
	}
	for i, m := range members {
		built, err := svc.Machine(ctx, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		// Every member takes the cluster's ID, and its traffic runs on the
		// data network, with the main network as a fallback.
		out, err := svc.runAsLanvoy(ctx, built, "sudo -n sh -c 'cat /etc/pve/cluster-id; grep ring /etc/pve/corosync.conf; ip -br addr show vmbr1'", nil)
		t.Logf("%s: %s", labMembers[i].name, out)
		if err != nil || !strings.HasPrefix(string(out), c.PlatformID+"\n") || !strings.Contains(string(out), "ring0_addr: "+params.Members[i].links0()) ||
			!strings.Contains(string(out), "ring1_addr: "+params.Members[i].Address.String()) || !strings.Contains(string(out), params.Members[i].ClusterAddress) {
			t.Errorf("%s: %v: %s", labMembers[i].name, err, out)
		}
		if built.Cluster == nil || built.Cluster.Member != labMembers[i].name {
			t.Errorf("%s's cluster: %+v", labMembers[i].name, built.Cluster)
		}
		// Its system runs on ZFS and boots through proxmox-boot-tool, whose
		// command line sends the console to serial from the next start.
		if console := labConsole(t, svc, built); console.Boot != "proxmox-boot-tool" || !console.Next || !console.Lanvoy {
			t.Errorf("%s's console: %+v", labMembers[i].name, console)
		}
	}
	// The console setting takes Lanvoy's part off and puts it back.
	second, err := svc.Machine(ctx, members[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{false, true} {
		if _, report := labStep(t, svc, engine, grace, ConsoleKind, ConsoleParameters{Machines: []int64{second.ID}, On: on}); report.State != changes.Succeeded {
			t.Fatalf("lab-m2's console on %t: %+v", on, report.Steps)
		}
		out, err := svc.runAsLanvoy(ctx, second, "cat /etc/kernel/cmdline", nil)
		t.Logf("lab-m2's console on %t: %s", on, out)
		if console := labConsole(t, svc, second); err != nil || console.Next != on || strings.Contains(string(out), "console=ttyS0") != on {
			t.Errorf("lab-m2's console on %t: %+v, %v: %s", on, console, err, out)
		}
	}
	return c
}

// labConsole reads where a machine sends its console now.
func labConsole(t *testing.T, svc *Service, m Machine) Console {
	t.Helper()
	facts, err := svc.readNow(t.Context(), m)
	if err != nil || facts.Settings == nil {
		t.Fatalf("read %s's settings: %v", m.HostName, err)
	}
	return facts.Settings.Console
}

// labLostSubnet is a plan subnet in a VLAN the lab's network does not
// carry: a guest there boots, and Lanvoy never reaches it.
const labLostSubnet = 5

// labGuests creates a Debian virtual machine and a Debian container, each on
// the member Lanvoy suggests, which Lanvoy and Ada, whose scope covers the
// cluster, sign in to; switches their power; takes snapshots of both, rolls
// them back, copies and moves them; reads a ZFS pool made by hand on a
// member, degraded and healed; grows the virtual machine's memory and
// disk; refuses to remove the member holding a guest; deletes both; and
// fails a virtual machine whose first boot Lanvoy never sees end.
func labGuests(t *testing.T, svc *Service, engine *changes.Engine, grace int64, db *recordtest.DB, plan *fakeAddresses, c Cluster) {
	ctx := t.Context()
	adaKey, adaPrivate := newSSHKey(t)
	var ada int64
	if err := db.Superuser.QueryRow(ctx, "INSERT INTO accounts.people (name) VALUES ('Ada Example') RETURNING id").Scan(&ada); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO accounts.accounts (person_id, username, role, created_at) VALUES ($1, 'ada', 'engineer', now())", []any{ada}},
		{"INSERT INTO accounts.scopes (person_id, cluster_id, level, given_at) VALUES ($1, $2, 'whole', now())", []any{ada, c.ID}},
		{"INSERT INTO accounts.ssh_keys (person_id, fingerprint, line, added_at) VALUES ($1, $2, $3, now())",
			[]any{ada, ssh.FingerprintSHA256(adaKey.PublicKey()), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(adaKey.PublicKey())))}},
	} {
		if _, err := db.Superuser.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("give Ada the cluster: %v", err)
		}
	}
	// The storage for guests' disks: the one Proxmox VE's installer made
	// beside local.
	storage := "local"
	for _, st := range c.Status.Storage {
		if st.Name != "local" && slices.Contains(st.Content, "images") {
			storage = st.Name
		}
	}
	t.Logf("guests' disks go on %s", storage)

	create := func(kind, name string, memory, disk int64, subnet int64) (CreateGuestParameters, changes.Report) {
		t.Helper()
		_, suggested, reason, err := svc.Room(ctx, c.ID, GuestNeeds{Kind: kind, Memory: memory, Disk: disk, Storage: storage, Bridge: "vmbr0"})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: Lanvoy suggests %s, with the %s", name, suggested, reason)
		p, err := svc.CreateGuestParametersFor(ctx, grace, c.ID, GuestChoice{Kind: kind, Release: "debian-13", Name: name, CPUs: 1,
			Memory: memory, Disk: disk, Storage: storage, Bridge: "vmbr0", Subnet: subnet})
		if err != nil {
			t.Fatal(err)
		}
		if p.Member != suggested || !strings.HasPrefix(p.Reason, "which Lanvoy suggests, with the most free memory") {
			t.Errorf("%s goes on %s, %s", name, p.Member, p.Reason)
		}
		_, report := labStep(t, svc, engine, grace, CreateGuestKind, p)
		return p, report
	}
	signIn := func(m Machine) {
		t.Helper()
		if out, err := svc.runAsLanvoy(ctx, m, "sudo -n sh -c 'hostname; ip -4 -o addr show scope global'", nil); err != nil {
			t.Errorf("Lanvoy's own account on %s: %v", m.HostName, err)
		} else {
			t.Logf("%s: %s", m.HostName, out)
		}
		var hostKey string
		if err := db.Superuser.QueryRow(ctx, "SELECT host_key FROM live.machine_access WHERE machine_id = $1", m.ID).Scan(&hostKey); err != nil {
			t.Fatal(err)
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(hostKey))
		if err != nil {
			t.Fatal(err)
		}
		session, err := (sshconn.Client{}).Dial(ctx, m.Address, "ada", sshconn.Auth{PrivateKey: adaPrivate}, key)
		if err != nil {
			t.Errorf("Ada signs in to %s: %v", m.HostName, err)
			return
		}
		defer func() { _ = session.Close() }()
		if out, err := session.Run(ctx, "id -un", nil); err != nil || strings.TrimSpace(string(out)) != "ada" {
			t.Errorf("Ada on %s: %q %v", m.HostName, out, err)
		}
	}

	vm, report := create(proxmox.VirtualMachine, "lab-vm", 512<<20, 4<<30, 2)
	if report.State != changes.Succeeded {
		t.Fatalf("creating lab-vm: %+v", report.Steps)
	}
	ct, report := create(proxmox.Container, "lab-ct", 256<<20, 2<<30, 2)
	if report.State != changes.Succeeded {
		t.Fatalf("creating lab-ct: %+v", report.Steps)
	}
	guests := map[string]Machine{}
	for _, name := range []string{"lab-vm", "lab-ct"} {
		id, err := svc.guestNamed(ctx, c.ID, name)
		if err != nil || id == 0 {
			t.Fatalf("%s is not recorded: %v", name, err)
		}
		m, err := svc.Machine(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if m.State != Built || m.Cluster == nil || m.Cluster.Guest == nil {
			t.Errorf("%s is recorded as %+v", name, m)
		}
		signIn(m)
		guests[name] = m
	}
	if guests["lab-vm"].Cluster.Guest.Node != vm.Member || guests["lab-ct"].Cluster.Guest.Node != ct.Member {
		t.Errorf("the guests run on %s and %s, not %s and %s", guests["lab-vm"].Cluster.Guest.Node, guests["lab-ct"].Cluster.Guest.Node, vm.Member, ct.Member)
	}

	// Each is shut down, started, restarted and stopped by force, then
	// started again.
	for _, name := range []string{"lab-vm", "lab-ct"} {
		m := guests[name]
		for _, step := range []struct {
			kind   string
			params any
		}{
			{ShutDownKind, PowerParameters{Machines: []int64{m.ID}}},
			{PowerOnKind, PowerParameters{Machines: []int64{m.ID}}},
			{RestartKind, RestartParameters{Machines: []int64{m.ID}}},
			{ForceOffKind, PowerParameters{Machines: []int64{m.ID}}},
			{PowerOnKind, PowerParameters{Machines: []int64{m.ID}}},
		} {
			if _, report := labStep(t, svc, engine, grace, step.kind, step.params); report.State != changes.Succeeded {
				t.Fatalf("%s on %s: %+v", step.kind, name, report.Steps)
			}
		}
	}

	// Snapshots, copies and moves, while the disks hold what the members'
	// thin storage has room for twice over.
	labCopies(t, svc, engine, grace, db, c, signIn)
	labStorage(t, svc, engine, grace, c)
	labMaintenance(t, svc, engine, grace, c)

	// Room: three containers given 2 GiB each, one on each member, so the
	// largest member's guests no longer fit on the two others, which flags
	// the cluster with the reckoning in figures; one of the others stopped,
	// they fit again and the flag clears. The containers then go.
	reckon := func() Reckoning {
		t.Helper()
		if err := svc.observeCluster(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
		r, err := svc.reckoning(ctx, c.ID)
		if err != nil || r == nil {
			t.Fatalf("the reckoning: %+v %v", r, err)
		}
		t.Logf("the reckoning: %+v", *r)
		return *r
	}
	if r := reckon(); !r.Holds {
		t.Errorf("before the containers, the others could not hold %s's guests: %s", r.Member, r.Why)
	}
	rooms := map[string]Machine{}
	for _, name := range []string{"room-a", "room-b", "room-c"} {
		if _, report := create(proxmox.Container, name, 2<<30, 2<<30, 2); report.State != changes.Succeeded {
			t.Fatalf("creating %s: %+v", name, report.Steps)
		}
		id, err := svc.guestNamed(ctx, c.ID, name)
		if err != nil || id == 0 {
			t.Fatalf("%s is not recorded: %v", name, err)
		}
		if rooms[name], err = svc.Machine(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	full := reckon()
	if full.Holds || !strings.Contains(full.Why, "not given to running guests") {
		t.Errorf("with a container of 2 GiB on each member, the reckoning: %+v", full)
	}
	if level, _ := svc.flags.Current(ctx, clusterRoomFlag(c.ID)); level != flags.Attention ||
		!strings.Contains(labFlag(t, svc, clusterRoomFlag(c.ID)), "could not hold every guest of "+full.Member+", its largest member") {
		t.Errorf("the cluster's room flag: %s %q", level, labFlag(t, svc, clusterRoomFlag(c.ID)))
	}
	for _, m := range rooms {
		if m.Cluster.Guest.Node != full.Member {
			if _, report := labStep(t, svc, engine, grace, ShutDownKind, PowerParameters{Machines: []int64{m.ID}}); report.State != changes.Succeeded {
				t.Fatalf("shutting %s down: %+v", m.HostName, report.Steps)
			}
			break
		}
	}
	if r := reckon(); !r.Holds {
		t.Errorf("with a container stopped on another member, the reckoning: %+v", r)
	}
	if message := labFlag(t, svc, clusterRoomFlag(c.ID)); message != "" {
		t.Errorf("the cluster's room flag stays: %q", message)
	}
	for _, m := range rooms {
		if _, report := labStep(t, svc, engine, grace, DeleteGuestKind, DeleteGuestParameters{Machine: m.ID, RequestedBy: grace}); report.State != changes.Succeeded {
			t.Fatalf("deleting %s: %+v", m.HostName, report.Steps)
		}
	}

	// The virtual machine's memory grows with a restart; its disk, while it
	// runs.
	if err := svc.observeCluster(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	vmMachine := guests["lab-vm"]
	grow, err := svc.ChangeGuestParametersFor(ctx, vmMachine.ID, 1, 1<<30, 0)
	if err != nil {
		t.Fatal(err)
	}
	p, report := labStep(t, svc, engine, grace, ChangeGuestKind, grow)
	if report.State != changes.Succeeded || len(p.Steps) != 2 || !strings.HasPrefix(p.Steps[1].Name, "Restart the virtual machine lab-vm") {
		t.Errorf("growing lab-vm's memory: %+v", report.Steps)
	}
	if err := svc.observeCluster(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	grow, err = svc.ChangeGuestParametersFor(ctx, vmMachine.ID, 1, 1<<30, 6<<30)
	if err != nil {
		t.Fatal(err)
	}
	p, report = labStep(t, svc, engine, grace, ChangeGuestKind, grow)
	if report.State != changes.Succeeded || len(p.Steps) != 1 {
		t.Errorf("growing lab-vm's disk: %+v", report.Steps)
	}
	out, err := svc.runAsLanvoy(ctx, vmMachine, "awk '/MemTotal/ {print $2}' /proc/meminfo; lsblk -bdno SIZE /dev/sda", nil)
	t.Logf("lab-vm's memory and disk: %s", out)
	if fields := strings.Fields(string(out)); err != nil || len(fields) != 2 || fields[1] != strconv.FormatInt(6<<30, 10) {
		t.Errorf("lab-vm's memory and disk: %q %v", out, err)
	} else if kib, _ := strconv.ParseInt(fields[0], 10, 64); kib < 900<<10 {
		t.Errorf("lab-vm has %d KiB of memory", kib)
	}

	// The member holding lab-vm cannot leave the cluster while it does.
	if err := svc.observeCluster(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	moved, err := svc.Machine(ctx, guests["lab-vm"].ID)
	if err != nil {
		t.Fatal(err)
	}
	host, err := svc.Machine(ctx, moved.Cluster.Host)
	if err != nil {
		t.Fatal(err)
	}
	_, err = engine.Preview(ctx, grace, RemoveMemberKind, RemoveMemberParameters{Cluster: c.ID, Machine: host.ID})
	if err == nil || !strings.Contains(err.Error(), "holds ") || !strings.Contains(err.Error(), "lab-vm") {
		t.Errorf("removing %s, which holds lab-vm: %v", host.HostName, err)
	}

	// Both are deleted with their disks.
	for _, name := range []string{"lab-vm", "lab-ct"} {
		m := guests[name]
		if _, report := labStep(t, svc, engine, grace, DeleteGuestKind, DeleteGuestParameters{Machine: m.ID, RequestedBy: grace}); report.State != changes.Succeeded {
			t.Fatalf("deleting %s: %+v", name, report.Steps)
		}
		if id, _ := svc.guestNamed(ctx, c.ID, name); id != 0 {
			t.Errorf("%s is still a guest", name)
		}
	}

	// Tracing: k3s on a guest of its own, lab-k3s, from the release the
	// Kubernetes lab test checks, running a deployment, then connected. Its
	// node is lab-k3s, a guest whose member hosts it now; that member is
	// physical, with its asset; so a pod of the deployment traces down to
	// the member's asset, and the member up to lab-k3s and its pod. Then
	// lab-k3s goes.
	labTraceAGuestsNode(t, svc, engine, grace, c, create)

	// A virtual machine Lanvoy never reaches fails its first boot, with its
	// console's last output.
	plan.subnets[labLostSubnet] = fakeSubnet{network: netip.MustParsePrefix("10.150.99.0/24"), vlan: 999, gateway: netip.MustParseAddr("10.150.99.1")}
	plan.nextIn[labLostSubnet] = netip.MustParseAddr("10.150.99.10")
	timeout := svc.guestTimeout
	svc.guestTimeout = 3 * time.Minute
	_, report = create(proxmox.VirtualMachine, "lab-lost", 512<<20, 4<<30, labLostSubnet)
	svc.guestTimeout = timeout
	if report.State != changes.Failed {
		t.Fatalf("a virtual machine Lanvoy never reaches: %s", report.State)
	}
	failed := report.Steps[3].Reason
	t.Logf("lab-lost: %s", failed)
	if !strings.Contains(failed, "lab-lost did not answer at 10.150.99.10 within 3 minutes of its start") ||
		!strings.Contains(failed, "The console's last output:\n") || !strings.Contains(failed, "lab-lost") {
		t.Errorf("lab-lost's failure: %q", failed)
	}
	lost, err := svc.guestNamed(ctx, c.ID, "lab-lost")
	if err != nil || lost == 0 {
		t.Fatalf("lab-lost is not recorded: %v", err)
	}
	if _, report := labStep(t, svc, engine, grace, DeleteGuestKind, DeleteGuestParameters{Machine: lost, RequestedBy: grace}); report.State != changes.Succeeded {
		t.Fatalf("deleting lab-lost: %+v", report.Steps)
	}
}

// labCopies snapshots lab-vm and lab-ct while they run; writes a file in
// each and gives Bob the cluster's scope, then rolls each back: the file is
// gone, Bob's account is back, put in line right after the rollback, and
// each started again. It then copies each while it runs, as lab-vm2 and
// lab-ct2, which answer at their own names and addresses with their own
// host keys and machine IDs beside the originals, and deletes the copies;
// then moves lab-vm while it runs, and lab-ct with a brief stop.
func labCopies(t *testing.T, svc *Service, engine *changes.Engine, grace int64, db *recordtest.DB, c Cluster, signIn func(Machine)) {
	ctx := t.Context()
	guest := func(name string) Machine {
		t.Helper()
		if err := svc.observeCluster(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
		id, err := svc.guestNamed(ctx, c.ID, name)
		if err != nil || id == 0 {
			t.Fatalf("%s is not recorded: %v", name, err)
		}
		m, err := svc.Machine(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	run := func(m Machine, script string) string {
		t.Helper()
		out, err := svc.runAsLanvoy(ctx, m, script, nil)
		if err != nil {
			t.Fatalf("%s on %s: %v", script, m.HostName, err)
		}
		return strings.TrimSpace(string(out))
	}
	bootID := func(m Machine) string { return run(m, "cat /proc/sys/kernel/random/boot_id") }
	const marker = "/var/tmp/lanvoy-after-snapshot"

	// The snapshots, then a file and Bob's account after them.
	booted := map[string]string{}
	for _, name := range []string{"lab-vm", "lab-ct"} {
		m := guest(name)
		p, err := svc.SnapshotParametersFor(ctx, m.ID, "before", "before the lab writes its file")
		if err != nil {
			t.Fatal(err)
		}
		if _, report := labStep(t, svc, engine, grace, SnapshotGuestKind, p); report.State != changes.Succeeded {
			t.Fatalf("the snapshot of %s: %+v", name, report.Steps)
		}
		run(m, "sudo -n touch "+marker)
		booted[name] = bootID(m)
	}
	bobKey, bobPrivate := newSSHKey(t)
	var bob int64
	if err := db.Superuser.QueryRow(ctx, "INSERT INTO accounts.people (name) VALUES ('Bob Example') RETURNING id").Scan(&bob); err != nil {
		t.Fatal(err)
	}
	bobLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(bobKey.PublicKey())))
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO accounts.accounts (person_id, username, role, created_at) VALUES ($1, 'bob', 'engineer', now())", []any{bob}},
		{"INSERT INTO accounts.scopes (person_id, cluster_id, level, given_at) VALUES ($1, $2, 'whole', now())", []any{bob, c.ID}},
		{"INSERT INTO accounts.ssh_keys (person_id, fingerprint, line, added_at) VALUES ($1, $2, $3, now())",
			[]any{bob, ssh.FingerprintSHA256(bobKey.PublicKey()), bobLine}},
	} {
		if _, err := db.Superuser.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("give Bob the cluster: %v", err)
		}
	}
	bobSignsIn := func(m Machine) error {
		var hostKey string
		if err := db.Superuser.QueryRow(ctx, "SELECT host_key FROM live.machine_access WHERE machine_id = $1", m.ID).Scan(&hostKey); err != nil {
			return err
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(hostKey))
		if err != nil {
			return err
		}
		session, err := (sshconn.Client{}).Dial(ctx, m.Address, "bob", sshconn.Auth{PrivateKey: bobPrivate}, key)
		if err != nil {
			return err
		}
		return session.Close()
	}
	bobAccount := MachineAccount{Person: bob, Username: "bob", Name: "Bob Example", Active: true, Keys: []string{bobLine}}
	steps, err := svc.AccountSteps(ctx, bobAccount, []int64{guest("lab-vm").ID, guest("lab-ct").ID})
	if err != nil {
		t.Fatal(err)
	}
	runSteps(t, steps)
	for _, name := range []string{"lab-vm", "lab-ct"} {
		if err := bobSignsIn(guest(name)); err != nil {
			t.Fatalf("Bob signs in to %s before the rollback: %v", name, err)
		}
	}

	// Each rolls back: the file goes, Bob's account comes back.
	for _, name := range []string{"lab-vm", "lab-ct"} {
		m := guest(name)
		choice, err := svc.SnapshotChoiceFor(ctx, m.ID, "before")
		if err != nil {
			t.Fatal(err)
		}
		p, report := labStep(t, svc, engine, grace, RollbackGuestKind, choice)
		if report.State != changes.Succeeded || len(p.Steps) != 3 {
			t.Fatalf("rolling %s back: %+v", name, report.Steps)
		}
		if out := run(m, "if [ -e "+marker+" ]; then echo kept; else echo gone; fi"); out != "gone" {
			t.Errorf("the file written after the snapshot on %s: %s", name, out)
		}
		if err := bobSignsIn(m); err != nil {
			t.Errorf("Bob signs in to %s after the rollback: %v", name, err)
		}
		if after := bootID(m); after == booted[name] {
			t.Errorf("%s did not start again from the snapshot", name)
		}
		if _, report := labStep(t, svc, engine, grace, DeleteSnapshotKind, choice); report.State != changes.Succeeded {
			t.Fatalf("deleting %s's snapshot: %+v", name, report.Steps)
		}
		if m = guest(name); len(m.Cluster.Guest.Snapshots) != 0 {
			t.Errorf("%s keeps %+v", name, m.Cluster.Guest.Snapshots)
		}
	}

	// Each is copied while it runs, beside the original.
	for _, name := range []string{"lab-vm", "lab-ct"} {
		original := guest(name)
		p, err := svc.CloneGuestParametersFor(ctx, grace, original.ID, name+"2", 2)
		if err != nil {
			t.Fatal(err)
		}
		if _, report := labStep(t, svc, engine, grace, CloneGuestKind, p); report.State != changes.Succeeded {
			t.Fatalf("copying %s: %+v", name, report.Steps)
		}
		copied := guest(name + "2")
		if copied.State != Built || copied.Address == original.Address || copied.Cluster.Guest.Node != original.Cluster.Guest.Node {
			t.Errorf("%s2 is recorded as %+v", name, copied)
		}
		signIn(copied)
		ids := map[string]string{}
		for _, m := range []Machine{original, copied} {
			out := strings.Fields(run(m, "hostname; cat /etc/machine-id; sudo -n cat /home/lanvoy/.ssh/authorized_keys | wc -l"))
			t.Logf("%s: %q", m.HostName, out)
			if len(out) != 3 || out[0] != m.HostName || out[2] != "1" {
				t.Errorf("%s answers %q", m.HostName, out)
				continue
			}
			ids[m.HostName] = out[1]
		}
		if ids[original.HostName] == ids[copied.HostName] {
			t.Errorf("%s and its copy share the machine ID %s", name, ids[original.HostName])
		}
		var keys []string
		if err := db.Superuser.QueryRow(ctx, "SELECT array_agg(host_key) FROM live.machine_access WHERE machine_id IN ($1, $2)", original.ID, copied.ID).Scan(&keys); err != nil {
			t.Fatal(err)
		}
		if len(keys) != 2 || keys[0] == keys[1] {
			t.Errorf("%s and its copy share their host key", name)
		}
		if _, report := labStep(t, svc, engine, grace, DeleteGuestKind, DeleteGuestParameters{Machine: copied.ID, RequestedBy: grace}); report.State != changes.Succeeded {
			t.Fatalf("deleting %s2: %+v", name, report.Steps)
		}
	}

	// lab-vm moves while it runs; lab-ct, with a brief stop.
	for _, name := range []string{"lab-vm", "lab-ct"} {
		m := guest(name)
		before, from := bootID(m), m.Cluster.Guest.Node
		_, suggested, reason, err := svc.MigrationRoom(ctx, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: Lanvoy suggests moving it from %s to %s, with the %s", name, from, suggested, reason)
		p, err := svc.MigrateGuestParametersFor(ctx, m.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, report := labStep(t, svc, engine, grace, MigrateGuestKind, p); report.State != changes.Succeeded {
			t.Fatalf("moving %s: %+v", name, report.Steps)
		}
		if m = guest(name); m.Cluster.Guest.Node != suggested || m.Cluster.Guest.Node == from {
			t.Errorf("%s is on %s, not %s", name, m.Cluster.Guest.Node, suggested)
		}
		after := bootID(m)
		switch {
		case name == "lab-vm" && after != before:
			t.Errorf("lab-vm restarted as it moved")
		case name == "lab-ct" && after == before:
			t.Errorf("lab-ct did not start anew on %s", m.Cluster.Guest.Node)
		}
	}
}

// labMaintenance puts the member holding lab-vm and lab-ct into
// maintenance: lab-vm leaves it running, lab-ct starts anew on another
// member, and the member takes no new guest. It returns without its guests.
// The two other members then go into maintenance, which leaves the first
// one's refused, and return, taking their guests back. Last, the cluster
// updates member by member, lab-m2 asking for a restart.
func labMaintenance(t *testing.T, svc *Service, engine *changes.Engine, grace int64, c Cluster) {
	ctx := t.Context()
	guest := func(name string) Machine {
		t.Helper()
		if err := svc.observeCluster(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
		id, err := svc.guestNamed(ctx, c.ID, name)
		if err != nil || id == 0 {
			t.Fatalf("%s is not recorded: %v", name, err)
		}
		m, err := svc.Machine(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	bootID := func(m Machine) string {
		t.Helper()
		facts, err := svc.readNow(ctx, m)
		if err != nil {
			t.Fatalf("read %s: %v", m.HostName, err)
		}
		return facts.BootID
	}
	member := func(name string) Machine {
		t.Helper()
		now, err := svc.Cluster(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range now.Status.Members {
			if m.Name == name {
				machine, err := svc.Machine(ctx, m.Machine)
				if err != nil {
					t.Fatal(err)
				}
				return machine
			}
		}
		t.Fatalf("the cluster has no member %s", name)
		return Machine{}
	}
	step := func(kind string, p any, what string) {
		t.Helper()
		if _, report := labStep(t, svc, engine, grace, kind, p); report.State != changes.Succeeded {
			t.Fatalf("%s: %+v", what, report.Steps)
		}
	}
	maintain := func(name string) {
		t.Helper()
		p, err := svc.MaintenanceParametersFor(ctx, c.ID, member(name).ID, false)
		if err != nil {
			t.Fatalf("%s's maintenance: %v", name, err)
		}
		step(MaintainMemberKind, p, name+"'s maintenance")
	}
	giveBack := func(name string, moveBack bool) {
		t.Helper()
		p, err := svc.ReturnMemberParametersFor(ctx, c.ID, member(name).ID, moveBack)
		if err != nil {
			t.Fatalf("%s's return: %v", name, err)
		}
		step(ReturnMemberKind, p, name+"'s return")
	}
	nodes := func() (string, string) {
		t.Helper()
		return guest("lab-vm").Cluster.Guest.Node, guest("lab-ct").Cluster.Guest.Node
	}

	// lab-ct joins lab-vm, whose member then goes into maintenance.
	first, ctNode := nodes()
	if ctNode != first {
		p, err := svc.MigrateGuestParametersFor(ctx, guest("lab-ct").ID, first)
		if err != nil {
			t.Fatal(err)
		}
		step(MigrateGuestKind, p, "moving lab-ct to "+first)
	}
	vmBoot, ctBoot := bootID(guest("lab-vm")), bootID(guest("lab-ct"))
	maintain(first)
	vmNode, ctNode := nodes()
	t.Logf("%s's maintenance sent lab-vm to %s and lab-ct to %s", first, vmNode, ctNode)
	switch {
	case vmNode == first || ctNode == first:
		t.Errorf("lab-vm is on %s and lab-ct on %s, after %s's maintenance", vmNode, ctNode, first)
	case bootID(guest("lab-vm")) != vmBoot:
		t.Errorf("lab-vm restarted as it left %s", first)
	case bootID(guest("lab-ct")) == ctBoot:
		t.Errorf("lab-ct did not start anew on %s", ctNode)
	}
	disk := guest("lab-vm").Cluster.Guest.Disks[0].Storage
	rooms, suggested, _, err := svc.Room(ctx, c.ID, GuestNeeds{Kind: proxmox.VirtualMachine, Memory: 512 << 20, Disk: 4 << 30, Storage: disk, Bridge: "vmbr0"})
	i := slices.IndexFunc(rooms, func(r MemberRoom) bool { return r.Member == first })
	if err != nil || i < 0 || rooms[i].Why != "it is in maintenance" || suggested == first {
		t.Errorf("a new guest's room: %+v, %q, %v", rooms, suggested, err)
	}

	// It returns without its guests, which stay where they went.
	giveBack(first, false)
	if vm, ct := nodes(); vm != vmNode || ct != ctNode {
		t.Errorf("lab-vm is on %s and lab-ct on %s after %s returned without them", vm, ct, first)
	}

	// The two others go into maintenance, so the first holds both guests and
	// cannot go: no member is left for them.
	var others []string
	for _, m := range c.Status.Members {
		if m.Name != first {
			others = append(others, m.Name)
		}
	}
	slices.Sort(others)
	maintain(others[0])
	maintain(others[1])
	if vm, ct := nodes(); vm != first || ct != first {
		t.Errorf("lab-vm is on %s and lab-ct on %s, with %s and %s in maintenance", vm, ct, others[0], others[1])
	}
	_, err = svc.MaintenanceParametersFor(ctx, c.ID, member(first).ID, false)
	t.Logf("%s's maintenance: %v", first, err)
	if err == nil || !strings.HasPrefix(err.Error(), "the other members cannot hold every guest of "+first+": ") ||
		!strings.Contains(err.Error(), others[0]+": it is in maintenance; "+others[1]+": it is in maintenance") {
		t.Errorf("%s's maintenance, with the others in maintenance: %v", first, err)
	}

	// Each returns, taking its guests back.
	giveBack(others[1], true)
	giveBack(others[0], true)
	if vm, ct := nodes(); vm != vmNode || ct != ctNode {
		t.Errorf("lab-vm is on %s and lab-ct on %s, not back on %s and %s", vm, ct, vmNode, ctNode)
	}
	if bootID(guest("lab-vm")) != vmBoot {
		t.Errorf("lab-vm restarted as it moved back")
	}

	// The cluster updates member by member; lab-m2 asks for a restart.
	if _, err := svc.runAsLanvoy(ctx, member("lab-m2"), "sudo -n touch /var/run/reboot-required", nil); err != nil {
		t.Fatal(err)
	}
	boots := map[string]string{}
	for _, name := range []string{"lab-m1", "lab-m2", "lab-m3"} {
		boots[name] = bootID(member(name))
	}
	p, err := svc.UpdateClusterParametersFor(ctx, c.ID, false)
	if err != nil {
		t.Fatalf("the cluster's update: %v", err)
	}
	for _, mp := range p.Members {
		t.Logf("%s: %d updates, a kernel among them: %t; %d guests leave", mp.Member, len(mp.Updates.Install), mp.Updates.Kernel, len(mp.Guests))
	}
	if !slices.ContainsFunc(p.Members, func(mp MemberUpdatePlan) bool { return mp.Member == "lab-m2" }) {
		t.Errorf("lab-m2, which needs a restart, is left out of the update")
	}
	step(UpdateClusterKind, p, "the cluster's update")
	for _, name := range []string{"lab-m1", "lab-m2", "lab-m3"} {
		m := member(name)
		var pending []string
		if m.Updates != nil {
			for _, u := range m.Updates.Pending {
				if u.Official {
					pending = append(pending, u.Name)
				}
			}
		}
		restarted := bootID(m) != boots[name]
		t.Logf("%s: restarted %t, %d official updates pending", name, restarted, len(pending))
		switch {
		case len(pending) > 0:
			t.Errorf("%s still has updates pending: %q", name, pending)
		case !m.Cluster.Maintenance.IsZero():
			t.Errorf("%s stays in maintenance", name)
		case name == "lab-m2" && !restarted:
			t.Errorf("lab-m2 did not restart")
		case restarted && !labConsole(t, svc, m).Now:
			t.Errorf("%s did not start with its console on serial", name)
		}
	}
	if vm, ct := nodes(); vm != vmNode || ct != ctNode {
		t.Errorf("lab-vm is on %s and lab-ct on %s after the update, not back on %s and %s", vm, ct, vmNode, ctNode)
	}
	if bootID(guest("lab-vm")) != vmBoot {
		t.Errorf("lab-vm restarted during the update")
	}
}

// labChangeMembers removes lab-m3, which holds no guest, leaving two
// members, then adds it back.
func labChangeMembers(t *testing.T, svc *Service, engine *changes.Engine, grace int64, members []Machine, c Cluster) {
	ctx := t.Context()
	third, err := svc.Machine(ctx, members[2].ID)
	if err != nil {
		t.Fatal(err)
	}
	p, report := labStep(t, svc, engine, grace, RemoveMemberKind, RemoveMemberParameters{Cluster: c.ID, Machine: third.ID})
	if !strings.HasSuffix(p.Steps[1].Name, twoMembers) || report.State != changes.Succeeded {
		t.Fatalf("removing lab-m3: %+v", report.Steps)
	}
	if err := svc.observeCluster(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	c, err = svc.Cluster(ctx, c.ID)
	if err != nil || len(c.Status.Members) != 2 || slices.ContainsFunc(c.Status.Members, func(m MemberStatus) bool { return m.Name == "lab-m3" }) {
		t.Errorf("after the removal: %+v %v", c.Status, err)
	}
	if message := labFlag(t, svc, twoMembersFlag(c.ID)); !strings.Contains(message, "has two members") {
		t.Errorf("the cluster of two: %q", message)
	}
	if message := labFlag(t, svc, leftFlag(third.ID)); !strings.Contains(message, "install it anew or wipe it") {
		t.Errorf("lab-m3's flag: %q", message)
	}
	if state := domain(t, "domstate", "lanvoy-lab-m3"); state != "shut off" {
		t.Errorf("lab-m3 is %s after its removal", state)
	}

	// Added back, lab-m3 is installed anew on two disks, mirrored with ZFS,
	// and the cluster has three again.
	add, err := svc.AddMemberParametersFor(ctx, grace, c.ID, 2, install.NoSubscription,
		MemberChoice{Machine: third.ID, Disk: "vda", Mirror: "vdb", Name: "lab-m3", Card: labDataCard(t, svc, third)})
	if err != nil {
		t.Fatal(err)
	}
	if _, report := labStep(t, svc, engine, grace, AddMemberKind, add); report.State != changes.Succeeded {
		t.Fatalf("adding lab-m3 back: %+v", report.Steps)
	}
	c, err = svc.Cluster(ctx, c.ID)
	if err != nil || len(c.Status.Members) != 3 || !c.Status.Majority {
		t.Errorf("after adding lab-m3 back: %+v %v", c.Status, err)
	}
	if message := labFlag(t, svc, leftFlag(third.ID)); message != "" {
		t.Errorf("lab-m3 is still flagged: %q", message)
	}
	labSystemDisk(t, svc, engine, grace, c, third.ID)
}

// labSystemDisk checks that lab-m3 runs on a ZFS mirror of its two disks.
// One pulled while it runs, Lanvoy replaces it with the third, which takes
// the boot partitions: the system pool is healthy again, and
// proxmox-boot-tool lists the new disk.
func labSystemDisk(t *testing.T, svc *Service, engine *changes.Engine, grace int64, c Cluster, machine int64) {
	ctx := t.Context()
	m, err := svc.Machine(ctx, machine)
	if err != nil {
		t.Fatal(err)
	}
	run := func(script string) string {
		t.Helper()
		out, err := svc.runAsLanvoy(ctx, m, "sudo -n sh -c '"+script+"'", nil)
		if err != nil {
			t.Fatalf("%s on lab-m3: %v: %s", script, err, out)
		}
		return string(out)
	}
	// read is what the last read of lab-m3's storage found.
	var read []StorageRead
	rpool := func() *PoolEntry {
		t.Helper()
		if err := svc.observeCluster(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
		now, err := svc.Cluster(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		v, err := svc.ClusterStorage(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		read = slices.DeleteFunc(v.Reads, func(r StorageRead) bool { return r.Member != "lab-m3" })
		for i, p := range v.Pools {
			if p.Member == "lab-m3" && p.Name == "rpool" {
				return &v.Pools[i]
			}
		}
		return nil
	}
	until := func(what string, done func(*PoolEntry) bool) *PoolEntry {
		t.Helper()
		began := time.Now()
		for {
			if p := rpool(); p != nil && done(p) {
				t.Logf("%s after %s", what, time.Since(began).Round(time.Second))
				return p
			}
			if time.Since(began) > 2*time.Minute {
				t.Fatalf("%s: not within 2m; lab-m3's read %+v; %s", what, read, run("zpool status -P rpool"))
			}
			time.Sleep(5 * time.Second)
		}
	}
	// A member that has just joined answers through the cluster a little
	// later.
	p := until("lab-m3's system pool listed", func(*PoolEntry) bool { return true })
	if p.Health != "ONLINE" || len(p.Devices) != 1 || len(p.Devices[0].Devices) != 1 ||
		p.Devices[0].Devices[0].Name != "mirror-0" || len(disks(p.Devices)) != 2 {
		t.Fatalf("lab-m3's system pool: %+v", p)
	}
	t.Logf("lab-m3 runs on %+v", disks(p.Devices))
	third := strings.TrimSpace(run("readlink -f /dev/disk/by-id/virtio-sys-c"))

	// vdb pulled from the running member degrades the pool, which a write
	// notices at once.
	virsh(t, "detach-disk", "lanvoy-lab-m3", "vdb", "--live")
	run("dd if=/dev/urandom of=/var/tmp/probe bs=1M count=8 conv=fsync status=none; rm -f /var/tmp/probe")
	p = until("the system pool degraded", func(p *PoolEntry) bool { return p.Health != "ONLINE" })
	var old string
	for _, d := range disks(p.Devices) {
		if d.State != "ONLINE" {
			old = d.Name
		}
	}
	params, err := svc.ReplaceDiskParametersFor(ctx, c.ID, machine, "rpool", old, third)
	if err != nil {
		t.Fatal(err)
	}
	if !params.System || params.Source == "" {
		t.Errorf("rpool is not taken for the system pool: %+v", params)
	}
	preview, report := labStep(t, svc, engine, grace, ReplaceDiskKind, params)
	t.Logf("the replacement: %q", stepNames(preview.Steps))
	if report.State != changes.Succeeded {
		t.Fatalf("replacing %s in rpool: %+v", old, report.Steps)
	}
	until("the system pool rebuilt", func(p *PoolEntry) bool { return p.Health == "ONLINE" && inPool(&p.Pool, third) })
	status := run("proxmox-boot-tool status")
	uuid := strings.TrimSpace(run("blkid -s UUID -o value " + third + "2"))
	t.Logf("%s's boot partition %s; proxmox-boot-tool:\n%s", third, uuid, status)
	if uuid == "" || !strings.Contains(status, uuid) {
		t.Errorf("proxmox-boot-tool does not list %s2, %q", third, uuid)
	}
	if message := labFlag(t, svc, poolHealthFlag(c.ID, "lab-m3", "rpool")); message != "" {
		t.Errorf("the system pool is still flagged: %q", message)
	}
}

// links0 is the address a member's first corosync link takes.
func (m MemberSpec) links0() string {
	link0, _ := m.links()
	return link0
}

// labTraceWorkload is the deployment lab-k3s runs, from the image k3s's
// air-gap images hold, so nothing is pulled.
const labTraceWorkload = `apiVersion: v1
kind: Namespace
metadata:
  name: shop
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: shop
spec:
  replicas: 1
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      containers:
      - {name: web, image: ` + labBusyBox + `, imagePullPolicy: Never, command: ["sh", "-c", "while true; do sleep 5; done"]}
`

// labTraceAGuestsNode installs k3s on a guest of its own, connects it, and
// checks the relations a trace follows: the node is the guest, the guest runs
// on its member, the member is physical, with its asset.
func labTraceAGuestsNode(t *testing.T, svc *Service, engine *changes.Engine, grace int64, c Cluster,
	create func(kind, name string, memory, disk int64, subnet int64) (CreateGuestParameters, changes.Report)) {
	ctx := t.Context()
	k3s := labK3sDownload(t, "k3s", labK3sSum)
	images := labK3sDownload(t, labK3sImages, labK3sImagesSum)
	if _, report := create(proxmox.VirtualMachine, "lab-k3s", 2<<30, 8<<30, 2); report.State != changes.Succeeded {
		t.Fatalf("creating lab-k3s: %+v", report.Steps)
	}
	id, err := svc.guestNamed(ctx, c.ID, "lab-k3s")
	if err != nil || id == 0 {
		t.Fatalf("lab-k3s is not recorded: %v", err)
	}
	node, err := svc.Machine(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	on := func(script string, stdin []byte) string {
		t.Helper()
		out, err := svc.runAsLanvoy(ctx, node, script, stdin)
		if err != nil {
			t.Fatalf("%s on lab-k3s: %v: %s", script, err, out)
		}
		return string(out)
	}
	on("sudo -n install -D -m 0755 /dev/stdin /usr/local/bin/k3s", k3s)
	on("sudo -n install -D -m 0644 /dev/stdin /var/lib/rancher/k3s/agent/images/"+labK3sImages, images)
	on("sudo -n tee /etc/systemd/system/k3s.service >/dev/null",
		[]byte(labK3sUnit("server --disable=traefik,servicelb,metrics-server --tls-san="+node.Address)))
	on("sudo -n systemctl daemon-reload && sudo -n systemctl enable --now k3s.service 2>&1", nil)
	kubectl := "sudo -n /usr/local/bin/k3s kubectl "
	on(`for _ in $(seq 180); do [ "$(`+kubectl+`get nodes --no-headers 2>/dev/null | wc -l)" -eq 1 ] && break; sleep 1; done
`+kubectl+`wait --for=condition=Ready node --all --timeout=300s`, nil)
	on(kubectl+"apply -f -", []byte(labTraceWorkload))
	on(kubectl+"-n shop rollout status deployment/web --timeout=300s", nil)
	kubeconfig := strings.ReplaceAll(on("sudo -n cat /etc/rancher/k3s/k3s.yaml", nil), "https://127.0.0.1:6443", "https://"+node.Address+":6443")
	params, err := svc.ConnectKubernetesParametersFor(ctx, []byte(kubeconfig), "", "lab-k3s")
	if err != nil {
		t.Fatal(err)
	}
	if _, report := labStep(t, svc, engine, grace, ConnectKubernetesKind, params); report.State != changes.Succeeded {
		t.Fatalf("connecting lab-k3s's Kubernetes: %+v", report.Steps)
	}
	clusters, err := svc.KubernetesClusters(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(clusters, func(k KubernetesCluster) bool { return k.Name == "lab-k3s" })
	if i < 0 || clusters[i].Read == nil || len(clusters[i].Read.Nodes) != 1 {
		t.Fatalf("lab-k3s's Kubernetes: %+v", clusters)
	}
	k := clusters[i]
	web := slices.IndexFunc(k.Read.Workloads, func(w kube.Workload) bool { return w.Namespace == "shop" && w.Name == "web" })
	if web < 0 || len(k.Read.Workloads[web].Pods) != 1 || k.Read.Workloads[web].Pods[0].Node != k.Read.Nodes[0].Name {
		t.Fatalf("the deployment web: %+v", k.Read.Workloads)
	}
	traces, err := svc.TraceNodes(ctx, k.Read.Nodes)
	if err != nil {
		t.Fatal(err)
	}
	node, err = svc.Machine(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	member, err := svc.Machine(ctx, node.Cluster.Host)
	if err != nil {
		t.Fatal(err)
	}
	var asset int64
	if err := svc.db.QueryRow(ctx, "SELECT id FROM facts.assets WHERE machine_id = $1", member.ID).Scan(&asset); err != nil {
		t.Errorf("%s, hosting lab-k3s, has no asset: %v", member.HostName, err)
	}
	t.Logf("the pod %s runs on the node %s, traced to %+v; lab-k3s runs on %s, physical %v, asset %d",
		k.Read.Workloads[web].Pods[0].Name, k.Read.Nodes[0].Name, traces[0], member.HostName, member.Physical(), asset)
	if traces[0].Machine != id || traces[0].Physical != member.ID || !member.Physical() {
		t.Errorf("lab-k3s's node traces to %+v, want lab-k3s %d on %s %d", traces[0], id, member.HostName, member.ID)
	}
	// The cluster's page draws its members, lab-k3s among the guests, and
	// the deployment on it.
	if LabDocumentCluster == nil {
		t.Error("no check of the cluster's documentation is set")
	} else {
		LabDocumentCluster(t, svc.db, svc, c.ID, "lab-k3s", "shop/web")
	}
	if _, report := labStep(t, svc, engine, grace, DeleteGuestKind, DeleteGuestParameters{Machine: id, RequestedBy: grace}); report.State != changes.Succeeded {
		t.Fatalf("deleting lab-k3s: %+v", report.Steps)
	}
}

// LabDocumentCluster checks a cluster's documentation page: its members, the
// guest, and the workload on it. docs_lab_test.go sets it, since this
// package's tests cannot import the model, which imports this package.
var LabDocumentCluster func(t *testing.T, db *pgxpool.Pool, svc *Service, cluster int64, guest, workload string)
