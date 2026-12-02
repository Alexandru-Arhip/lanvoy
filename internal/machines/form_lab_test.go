//go:build lab && install

package machines

import (
	"crypto/rand"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/catalog"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/install"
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

// labMemberBlank makes a member as make lab-up leaves it: off, defined as
// before, with an empty disk and firmware variables of its own.
func labMemberBlank(t *testing.T, name, definition string) {
	t.Helper()
	domainName := "lanvoy-" + name
	if domain(t, "domstate", domainName) != "shut off" {
		virsh(t, "destroy", domainName)
	}
	virsh(t, "define", definition)
	virsh(t, "vol-delete", "--pool", "lanvoy-lab", domainName+".qcow2")
	virsh(t, "vol-create-as", "lanvoy-lab", domainName+".qcow2", "20G", "--format", "qcow2")
	virsh(t, "start", "--paused", "--reset-nvram", domainName)
	virsh(t, "destroy", domainName)
}

// labClusterFixture is Lanvoy as it serves, with the three blank members'
// interfaces connected and each member inspected, the plan's lab subnet and
// the data subnet for the cluster's traffic, the catalog's images, the boot
// image and the company's emergency key.
func labClusterFixture(t *testing.T) (*Service, *changes.Engine, int64, []Machine, *fakeAddresses) {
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
	return svc, engine, grace, members, plan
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
// members over Redfish, its traffic on the data network, refuses to remove
// a member that holds a guest, removes an empty one, which leaves two, then
// adds it back.
func TestLabTheMembersFormACluster(t *testing.T) {
	svc, engine, grace, members, _ := labClusterFixture(t)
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
	}

	// A guest on lab-m3, made by hand, keeps it in the cluster.
	third, err := svc.Machine(ctx, members[2].ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.runAsLanvoy(ctx, third, "sudo -n sh -c 'export LC_ALL=C.UTF-8; qm create 9200 --name held --memory 64 >/dev/null'", nil); err != nil {
		t.Fatalf("make a guest on lab-m3: %v", err)
	}
	_, err = engine.Preview(ctx, grace, RemoveMemberKind, RemoveMemberParameters{Cluster: c.ID, Machine: third.ID})
	if err == nil || !strings.Contains(err.Error(), "lab-m3 holds ") || !strings.Contains(err.Error(), " 9200; move or delete them") {
		t.Errorf("removing lab-m3 with a guest: %v", err)
	}
	if _, err := svc.runAsLanvoy(ctx, third, "sudo -n sh -c 'export LC_ALL=C.UTF-8; qm destroy 9200 >/dev/null'", nil); err != nil {
		t.Fatalf("delete the guest: %v", err)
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

	// Added back, lab-m3 is installed anew, and the cluster has three again.
	add, err := svc.AddMemberParametersFor(ctx, grace, c.ID, 2, install.NoSubscription,
		MemberChoice{Machine: third.ID, Disk: "vda", Name: "lab-m3", Card: labDataCard(t, svc, third)})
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
}

// links0 is the address a member's first corosync link takes.
func (m MemberSpec) links0() string {
	link0, _ := m.links()
	return link0
}
