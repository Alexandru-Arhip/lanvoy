//go:build lab

package machines

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

const (
	labPVEAddress = "192.168.150.14"
	// The IDs of the guests the lab test makes by hand on lab-pve.
	labVMID = 9100
	labCTID = 9101
)

// labVMScript makes, by hand as an administrator would, a virtual machine on
// lab-pve from the lab's Debian image, set up through cloud-init with the
// lab's key, which installs its guest agent at first boot, and starts it.
const labVMScript = `set -eu
export LC_ALL=C.UTF-8
qm stop 9100 --skiplock 1 >/dev/null 2>&1 || true
qm destroy 9100 --purge 1 >/dev/null 2>&1 || true
install -d /var/lib/vz/snippets
printf '#cloud-config\npackages: [qemu-guest-agent]\nruncmd:\n  - [systemctl, start, qemu-guest-agent]\n' > /var/lib/vz/snippets/lanvoy-lab-agent.yaml
cp /home/debian/.ssh/authorized_keys /tmp/lanvoy-lab-key.pub
qm create 9100 --name lab-vm --memory 512 --cores 1 --net0 virtio,bridge=vmbr0 \
  --scsihw virtio-scsi-pci --scsi0 local:0,import-from=/var/lib/vz/template/iso/lanvoy-lab-debian.qcow2 \
  --boot order=scsi0 --ide2 local:cloudinit --serial0 socket --vga serial0 --agent 1 \
  --ciuser debian --sshkeys /tmp/lanvoy-lab-key.pub --ipconfig0 ip=dhcp \
  --cicustom vendor=local:snippets/lanvoy-lab-agent.yaml >/dev/null
qm start 9100
`

// labCTScript makes a container on lab-pve from Proxmox VE's Debian 13
// template, which pveam downloads and checks, with the lab's key for root,
// starts it and installs sudo, which the template lacks.
const labCTScript = `set -eu
export LC_ALL=C.UTF-8
pct stop 9101 >/dev/null 2>&1 || true
pct destroy 9101 --purge 1 >/dev/null 2>&1 || true
pveam update >/dev/null
template=$(pveam available --section system | awk '$2 ~ /^debian-13-standard_.*_amd64\.tar/ {print $2}' | sort -V | tail -n 1)
if ! pveam list local | grep -q "$template"; then pveam download local "$template" >/dev/null; fi
cp /home/debian/.ssh/authorized_keys /tmp/lanvoy-lab-key.pub
pct create 9101 "local:vztmpl/$template" --hostname lab-ct --memory 256 --cores 1 \
  --net0 name=eth0,bridge=vmbr0,ip=dhcp --rootfs local:2 --unprivileged 1 \
  --features nesting=1 --ssh-public-keys /tmp/lanvoy-lab-key.pub >/dev/null
pct start 9101
for i in $(seq 1 30); do pct exec 9101 -- getent hosts deb.debian.org >/dev/null 2>&1 && break; sleep 2; done
pct exec 9101 -- sh -c "apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq sudo >/dev/null"
`

// labGuestsGoneScript takes both guests and what made them away.
const labGuestsGoneScript = `export LC_ALL=C.UTF-8
qm stop 9100 --skiplock 1 >/dev/null 2>&1
qm destroy 9100 --purge 1 >/dev/null 2>&1
pct stop 9101 >/dev/null 2>&1
pct destroy 9101 --purge 1 >/dev/null 2>&1
rm -f /var/lib/vz/snippets/lanvoy-lab-agent.yaml /var/lib/vz/template/iso/lanvoy-lab-debian.qcow2 /tmp/lanvoy-lab-key.pub
true
`

// labRoot runs a script as root on lab-pve, as the lab's debian user.
func labRoot(t *testing.T, given Credentials, script string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 10*time.Minute)
	defer cancel()
	m, err := (sshconn.Client{}).Dial(ctx, labPVEAddress, given.Username, given.auth(), nil)
	if err != nil {
		t.Fatalf("reach lab-pve: %v", err)
	}
	defer func() { _ = m.Close() }()
	out, err := m.Run(ctx, "sudo -n sh -s", []byte(script))
	if err != nil {
		t.Fatalf("run on lab-pve: %v: %s", err, out)
	}
	return string(out)
}

// labHandMadeGuests makes a virtual machine and a container on lab-pve by
// hand, as an administrator would before Lanvoy, and takes them away when
// the test ends.
func labHandMadeGuests(t *testing.T, given Credentials) {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "virsh", "--connect", "qemu:///system", "vol-list", "lanvoy-lab").Output()
	if err != nil {
		t.Fatalf("list the lab's images: %v", err)
	}
	name := regexp.MustCompile(`debian-13-genericcloud-amd64-\S+\.qcow2`).FindString(string(out))
	if name == "" {
		t.Fatal("the lab's Debian image is missing; run make lab-up first")
	}
	image := filepath.Join(t.TempDir(), "debian.qcow2")
	if out, err := exec.CommandContext(t.Context(), "virsh", "--connect", "qemu:///system", "vol-download", "--pool", "lanvoy-lab", name, image).CombinedOutput(); err != nil {
		t.Fatalf("copy the lab's Debian image: %v: %s", err, out)
	}
	f, err := os.Open(image)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	m, err := (sshconn.Client{}).Dial(t.Context(), labPVEAddress, given.Username, given.auth(), nil)
	if err != nil {
		t.Fatalf("reach lab-pve: %v", err)
	}
	if out, err := m.Stream(t.Context(), "sudo -n sh -c 'install -d /var/lib/vz/template/iso && cat > /var/lib/vz/template/iso/lanvoy-lab-debian.qcow2'", f); err != nil {
		t.Fatalf("copy the image into lab-pve: %v: %s", err, out)
	}
	_ = m.Close()
	t.Cleanup(func() { labRoot(t, given, labGuestsGoneScript) })
	labRoot(t, given, labVMScript)
	labRoot(t, given, labCTScript)
}

// labIPv4 returns a guest's first IPv4 address, without its prefix.
func labIPv4(g *Guest) string {
	for _, i := range g.Interfaces {
		for _, a := range i.Addresses {
			if ip, _, err := net.ParseCIDR(a); err == nil && ip.To4() != nil {
				return ip.String()
			}
		}
	}
	return ""
}

// labGuestByID returns the machine of the guest with id.
func labGuestByID(t *testing.T, svc *Service, id int) Machine {
	t.Helper()
	var machine int64
	if err := svc.db.QueryRow(t.Context(), "SELECT id FROM live.machines WHERE guest_id = $1 AND gone_at IS NULL", id).Scan(&machine); err != nil {
		t.Fatalf("the guest %d: %v", id, err)
	}
	m, err := svc.Machine(t.Context(), machine)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// TestLabLabPveIsAClusterOfOne connects lab-pve, a lone Proxmox VE host, as
// a cluster through the machine Lanvoy reaches, with no credentials, reads
// the virtual machine and the container made there by hand, joins each to
// its system connected over SSH, and records the virtual machine stopped by
// hand as an outside change.
func TestLabLabPveIsAClusterOfOne(t *testing.T) {
	svc, engine, grace, given := labFixtureAt(t, labPVEAddress)
	fl := flags.New(svc.db)
	svc.UseFlags(fl)
	ctx := t.Context()
	run := func(kind string, params any) changes.Report {
		t.Helper()
		p, err := engine.Preview(ctx, grace, kind, params)
		if err != nil {
			t.Fatalf("preview %s: %v", kind, err)
		}
		for _, s := range p.Steps {
			t.Logf("%s: %s", kind, s.Name)
		}
		if err := engine.Approve(ctx, p.ChangeID, grace, "123456", "the lab"); err != nil {
			t.Fatalf("approve %s: %v", kind, err)
		}
		report, err := engine.Start(ctx, p.ChangeID, grace)
		if err != nil || report.State != changes.Succeeded {
			t.Fatalf("%s: %v %s %+v", kind, err, report.State, report.Steps)
		}
		return report
	}
	give := func(c Credentials) string {
		t.Helper()
		handle, err := svc.GiveCredentials(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		return handle
	}

	labHandMadeGuests(t, given)
	run(ConnectKind, ConnectParameters{Address: labPVEAddress, Credentials: give(given), RequestedBy: grace})
	pve, err := svc.machineAt(ctx, labPVEAddress)
	if err != nil {
		t.Fatal(err)
	}
	run(ConnectClusterKind, ConnectClusterParameters{Address: labPVEAddress, RequestedBy: grace})

	clusters, err := svc.Clusters(ctx)
	if err != nil || len(clusters) != 1 {
		t.Fatalf("clusters: %+v %v", clusters, err)
	}
	c := clusters[0]
	platformID := strings.TrimSpace(labRoot(t, given, "cat /etc/pve/cluster-id"))
	t.Logf("the cluster: %s, ID %s, %+v", c.Name, c.PlatformID, c.Status)
	if c.PlatformID != platformID || c.Status == nil || !c.Status.Majority || len(c.Status.Members) != 1 ||
		c.Status.Members[0].Name != "lab-pve" || c.Status.Members[0].Machine != pve.ID || c.Status.Members[0].Memory < 3<<30 {
		t.Errorf("lab-pve's cluster: %+v %+v", c, c.Status)
	}
	if m, _ := svc.Machine(ctx, pve.ID); m.Cluster == nil || m.Cluster.Member != "lab-pve" {
		t.Errorf("lab-pve as a member: %+v", m.Cluster)
	}

	// The virtual machine reports its addresses once its first boot has
	// installed the guest agent.
	var vm, ct Machine
	deadline := time.Now().Add(5 * time.Minute)
	for {
		if err := svc.ObserveOnce(ctx); err != nil {
			t.Logf("observe: %v", err)
		}
		vm, ct = labGuestByID(t, svc, labVMID), labGuestByID(t, svc, labCTID)
		if labIPv4(vm.Cluster.Guest) != "" && labIPv4(ct.Cluster.Guest) != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the guests' addresses: %+v; %+v", vm.Cluster.Guest, ct.Cluster.Guest)
		}
		time.Sleep(10 * time.Second)
	}
	t.Logf("the virtual machine: %+v", *vm.Cluster.Guest)
	t.Logf("the container: %+v", *ct.Cluster.Guest)
	vg, cg := vm.Cluster.Guest, ct.Cluster.Guest
	if vm.State != Observed || vm.HostName != "lab-vm" || vg.Kind != proxmox.VirtualMachine || vg.State != "running" || vg.CPUs != 1 ||
		vg.Memory != 512<<20 || len(vg.Disks) != 1 || vg.Disks[0].Name != "scsi0" || vg.Disks[0].Size != 3<<30 ||
		len(vg.Cards) != 1 || vg.Cards[0].Bridge != "vmbr0" || vm.Cluster.Host != pve.ID || !usableUUID(vm.SystemUUID) || vg.UID == "" {
		t.Errorf("the virtual machine: %+v %+v", vm, vg)
	}
	if ct.HostName != "lab-ct" || cg.Kind != proxmox.Container || cg.State != "running" || cg.Memory != 256<<20 ||
		len(cg.Disks) != 1 || cg.Disks[0].Name != "rootfs" || cg.Disks[0].Size != 2<<30 || ct.SystemUUID != "" || len(cg.MACs()) != 1 {
		t.Errorf("the container: %+v %+v", ct, cg)
	}

	// Each guest's system, connected over SSH, joins its guest.
	vmReport := run(ConnectKind, ConnectParameters{Address: labIPv4(vg), Credentials: give(given), RequestedBy: grace})
	if !strings.HasSuffix(vmReport.Steps[0].Name, "as the virtual machine lab-vm of the cluster "+c.Name+": its system UUID matches") {
		t.Errorf("connecting the virtual machine: %q", vmReport.Steps[0].Name)
	}
	ctReport := run(ConnectKind, ConnectParameters{Address: labIPv4(cg), Credentials: give(Credentials{Username: "root", PrivateKey: given.PrivateKey}), RequestedBy: grace})
	if !strings.HasSuffix(ctReport.Steps[0].Name, "as the container lab-ct of the cluster "+c.Name+": its MAC address matches") {
		t.Errorf("connecting the container: %q", ctReport.Steps[0].Name)
	}
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Logf("observe: %v", err)
	}
	for _, g := range []Machine{vm, ct} {
		joined, err := svc.Machine(ctx, g.ID)
		if err != nil || !joined.OSReached || !joined.Reachable || joined.ReadError != "" || joined.Cluster == nil || joined.Cluster.Guest == nil {
			t.Errorf("%s joined to its guest: %+v %v", g.HostName, joined, err)
			continue
		}
		t.Logf("%s, read over SSH: %s %s on %s", joined.HostName, joined.Distribution, joined.Version, joined.Virtualization)
	}
	if n := svc.count(t, "SELECT count(*) FROM live.machines WHERE gone_at IS NULL"); n != 3 {
		t.Errorf("%d machines, want lab-pve and its two guests", n)
	}

	// Its storage: local, the folder the installer made, available with
	// its space and both guests, read from lab-pve itself.
	now, err := svc.Cluster(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	storage, err := svc.ClusterStorage(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("lab-pve's storage: %+v; reads %+v", storage.Storage, storage.Reads)
	if len(storage.Storage) != 1 || storage.Storage[0].Name != "local" || storage.Storage[0].Backing != "/var/lib/vz" ||
		len(storage.Storage[0].Members) != 1 || storage.Storage[0].Members[0].State != StorageAvailable ||
		storage.Storage[0].Members[0].Size <= 0 || storage.Storage[0].Members[0].Used <= 0 ||
		!slices.Equal(guestNames(storage.Storage[0].Guests), []string{"lab-ct", "lab-vm"}) {
		t.Errorf("lab-pve's storage: %+v", storage.Storage)
	}
	if len(storage.Reads) != 1 || storage.Reads[0].Error != "" || storage.Reads[0].ReadAt.IsZero() || len(storage.Pools) != 0 || storage.Ceph != nil {
		t.Errorf("lab-pve's storage read: %+v, pools %+v, Ceph %+v", storage.Reads, storage.Pools, storage.Ceph)
	}
	// Its disks, as a new pool takes them: the system's, in use, and the
	// four empty ones the browser walk creates its pools on.
	offered, err := svc.MemberDisks(ctx, c.ID, pve.ID)
	if err != nil {
		t.Fatal(err)
	}
	var uses []string
	for _, d := range offered {
		uses = append(uses, d.Path+" "+d.Use+" "+d.Why)
	}
	t.Logf("lab-pve's disks: %q", uses)
	if !slices.Equal(uses, []string{"/dev/vda in-use its partition /dev/vda1 is mounted", "/dev/vdb empty ", "/dev/vdc empty ", "/dev/vdd empty ", "/dev/vde empty "}) {
		t.Errorf("lab-pve's disks: %q", uses)
	}

	// A cluster of one has nowhere to move its guests: its maintenance waits
	// for the choice to shut them down, and shows them all stopping.
	_, err = svc.MaintenanceParametersFor(ctx, c.ID, pve.ID, false)
	t.Logf("lab-pve's maintenance: %v", err)
	if err == nil || err.Error() != "lab-pve holds guests that cannot move: lab-vm (the cluster has no other member); lab-ct (the cluster has no other member); choose to shut them down, or cancel" {
		t.Errorf("lab-pve's maintenance without the choice: %v", err)
	}
	maintenance, err := svc.MaintenanceParametersFor(ctx, c.ID, pve.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := engine.Preview(ctx, grace, MaintainMemberKind, maintenance)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range preview.Steps {
		t.Logf("%s: %s", MaintainMemberKind, s.Name)
	}
	if names := stepNames(preview.Steps); len(names) != 3 ||
		!strings.HasPrefix(names[0], "Shut down the virtual machine lab-vm through its cluster, since it cannot move off lab-pve") ||
		!strings.HasPrefix(names[1], "Shut down the container lab-ct through its cluster, since it cannot move off lab-pve") ||
		names[2] != "Mark lab-pve as in maintenance, so it takes no new guests; lab-vm stays on it, shut down; lab-ct stays on it, shut down" {
		t.Errorf("lab-pve's maintenance: %q", names)
	}

	// The virtual machine stopped by hand shows at the next read, as an
	// outside change.
	labRoot(t, given, "export LC_ALL=C.UTF-8; qm stop 9100 >/dev/null")
	stoppedAt := time.Now()
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Logf("observe: %v", err)
	}
	t.Logf("read %s after the stop", time.Since(stoppedAt).Round(time.Second))
	stopped := labGuestByID(t, svc, labVMID)
	if stopped.Cluster.Guest.State != "stopped" || !slices.Contains(svc.outsideFacts(t, vm.ID), "state: running -> stopped") {
		t.Errorf("the virtual machine stopped by hand: %s, %q", stopped.Cluster.Guest.State, svc.outsideFacts(t, vm.ID))
	}
	for _, subject := range []string{majorityFlag(c.ID), twoMembersFlag(c.ID), clusterLostFlag(c.ID)} {
		if message := labFlag(t, svc, subject); message != "" {
			t.Errorf("flagged: %s", message)
		}
	}
}

// count counts rows, for the lab tests.
func (s *Service) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// outsideFacts lists a machine's outside changes, as "fact: before ->
// after".
func (s *Service) outsideFacts(t *testing.T, machine int64) []string {
	t.Helper()
	rows, err := s.db.Query(t.Context(), "SELECT fact || ': ' || before || ' -> ' || after FROM history.outside_changes WHERE machine_id = $1 ORDER BY id", machine)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var list []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		list = append(list, s)
	}
	return list
}
