package machines

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/install"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox/proxmoxtest"
)

// standalone gives an installed pretend member a lone Proxmox VE of its
// own, as its installation leaves it.
func standalone(t *testing.T, m *pretendMachine, id string) *proxmoxtest.Cluster {
	t.Helper()
	c := proxmoxtest.New(t, proxmoxtest.State{ID: id, Quorate: true,
		Members: []proxmoxtest.Member{{Name: m.facts.HostName, Address: m.address, Online: true, CPUs: 2, Memory: 4 << 30}}})
	m.cluster = c
	m.facts.Products = []Product{{Name: "Proxmox VE", Version: "9.3.1"}}
	return c
}

func memberSpec(m Machine, name string) MemberSpec {
	return MemberSpec{Machine: m.ID, Label: m.HostName, Disk: "nvme0n1", Name: name, Address: netip.MustParseAddr("127.0.0.40")}
}

func TestFormingAClusterOfOneInstallsItsMemberCreatesTheClusterAndRecordsIt(t *testing.T) {
	f, _, m, inst := installFixture(t)
	f.machines.UseFlags(flags.New(f.db.Core))
	// The member's lone Proxmox VE, which its installation makes.
	pc := proxmoxtest.New(t, proxmoxtest.State{ID: "formedformedformed22", Quorate: true,
		Members: []proxmoxtest.Member{{Name: "pve-1", Address: "127.0.0.40", Online: true, CPUs: 2, Memory: 4 << 30}}})
	f.machines.clusterAddress = func(string) string { return pc.Address() }
	inst.onInstalled = func(pm *pretendMachine) {
		pm.cluster = pc
		pm.facts.Products = []Product{{Name: "Proxmox VE", Version: "9.3.1"}}
	}
	// A machine that left a cluster before, flagged, is installed anew.
	if err := f.machines.flags.Raise(t.Context(), leftFlag(m.ID), flags.Attention, "it left a cluster"); err != nil {
		t.Fatal(err)
	}
	// Its system goes on a mirror of two disks.
	member := memberSpec(m, "pve-1")
	member.Mirror = "sdb"
	params := FormClusterParameters{Name: "office", Subnet: 3, Repository: install.NoSubscription,
		Members: []MemberSpec{member}, RequestedBy: f.grace}
	p, report := f.previewAndRun(t, FormClusterKind, params)
	want := []string{
		"Install Proxmox VE 9 on " + m.HostName + "'s disks nvme0n1 and sdb, as a ZFS mirror, as pve-1 at 127.0.0.40, as installing a machine does, unless it runs Proxmox VE so already",
		"Create the Proxmox VE cluster office on pve-1, with its corosync link at 127.0.0.40",
		"Record the cluster office, trusting its certificate authority, and create Lanvoy's own account on its Proxmox VE API, lanvoy@pam, with the Administrator role and an API token",
		"Give Grace Example, who asked, the whole scope on the cluster office",
	}
	if got := stepNames(p.Steps); !slices.Equal(got, want) {
		t.Errorf("steps:\n got %q\nwant %q", got, want)
	}
	if len(p.ApprovalReasons) == 0 {
		t.Error("forming a cluster, which is not undone, needs no approval")
	}
	if report.State != changes.Succeeded {
		t.Fatalf("forming: %+v", report.Steps)
	}
	if a := inst.answers[0]; a.Mirror.Name != "sdb" {
		t.Errorf("the member's answer mirrors onto %q", a.Mirror.Name)
	}
	if destroys := p.Steps[0].Effects.Destroys; len(destroys) != 2 || !strings.Contains(destroys[1], "disk sdb") {
		t.Errorf("the member's install destroys %q", destroys)
	}
	if st := pc.State(); st.Name != "office" {
		t.Errorf("the pretend cluster: %+v", st)
	}
	clusters, err := f.machines.Clusters(t.Context())
	if err != nil || len(clusters) != 1 {
		t.Fatalf("clusters: %+v %v", clusters, err)
	}
	c := clusters[0]
	if c.Name != "office" || c.PlatformID != "formedformedformed22" || c.Status == nil || c.Status.Standalone ||
		len(c.Status.Members) != 1 || c.Status.Members[0].Machine != m.ID {
		t.Errorf("the cluster: %+v %+v", c, c.Status)
	}
	if n := f.count(t, "SELECT count(*) FROM accounts.scopes WHERE person_id = $1 AND cluster_id = $2 AND level = 'whole'", f.grace, c.ID); n != 1 {
		t.Error("Grace holds no whole scope on the cluster")
	}
	if built := f.machine(t, m.ID); built.State != Built || built.HostName != "pve-1" || built.Cluster == nil || built.Cluster.Member != "pve-1" {
		t.Errorf("the member: %+v %+v", built, built.Cluster)
	}
	if level, _ := f.flag(t, leftFlag(m.ID)); level != "" {
		t.Error("installed anew, the machine is still flagged as having left a cluster")
	}
	// Formed again, the member runs as planned and the cluster is there.
	_, again := f.previewAndRun(t, FormClusterKind, params)
	for _, s := range again.Steps {
		if s.Result != changes.AlreadyDone {
			t.Errorf("forming again: %s %s", s.Name, s.Result)
		}
	}
}

func TestAMemberJoinsOverSSHWithNoPasswordAndAFailedJoinIsRetried(t *testing.T) {
	f, _, m, inst := installFixture(t)
	pc := f.withCluster(t, false)
	f.connected(t)
	f.connectCluster(t, f.lab1.address, nil)
	clusters, _ := f.machines.Clusters(t.Context())
	id := clusters[0].ID
	var joiner *pretendMachine
	inst.onInstalled = func(pm *pretendMachine) {
		standalone(t, pm, "joinerjoinerjoiner33")
		pm.peers = map[string]*pretendMachine{f.lab1.address: f.lab1}
		// The first join ends well and joins nothing; the second fails.
		pm.silentJoins, pm.failJoins = 1, 1
		joiner = pm
	}
	params := AddMemberParameters{Cluster: id, Subnet: 3, Repository: install.NoSubscription, Member: memberSpec(m, "pve-2"), RequestedBy: f.grace}
	p, report := f.previewAndRun(t, AddMemberKind, params)
	names := stepNames(p.Steps)
	// lab-1, a lone host, makes a cluster first, which pve-2 joins.
	if len(names) != 5 || !strings.HasPrefix(names[0], "Install Proxmox VE 9 on") ||
		names[1] != "Create the Proxmox VE cluster lab-1 on lab-1, with its corosync link at "+f.lab1.address ||
		names[2] != "Let root on pve-2 sign in to the cluster's members over SSH with its key, and trust lab-1's host key, which Lanvoy made" ||
		names[3] != "Join pve-2 to the cluster lab-1 through lab-1, with its corosync link at 127.0.0.40, and check that the cluster lists it and holds its majority"+twoMembers ||
		names[4] != "Read the cluster lab-1 again, with its members" {
		t.Errorf("steps: %q", names)
	}
	if report.State != changes.Failed || report.Steps[3].Result != changes.StepFailed || !strings.Contains(report.Steps[3].Reason, "does not list pve-2") {
		t.Fatalf("a join that joined nothing: %s %+v", report.State, report.Steps)
	}
	if installed := f.machine(t, m.ID); installed.State != Built || installed.Cluster != nil {
		t.Errorf("after the failed join, the member is %s, in %+v", installed.State, installed.Cluster)
	}
	failed, err := f.engine.Retry(t.Context(), p.ChangeID, f.grace)
	if err != nil || failed.State != changes.Failed || !strings.Contains(failed.Steps[3].Reason, "unable to connect") {
		t.Fatalf("the first retry: %v %s %+v", err, failed.State, failed.Steps)
	}
	retried, err := f.engine.Retry(t.Context(), p.ChangeID, f.grace)
	if err != nil || retried.State != changes.Succeeded {
		t.Fatalf("retrying: %v %s %+v", err, retried.State, retried.Steps)
	}
	if !slices.Contains(authorized(pc), rootKey("pve-2")) {
		t.Errorf("the cluster's root keys: %q", authorized(pc))
	}
	hostKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(f.lab1.hostKey.PublicKey())))
	if !slices.Contains(joiner.knownHosts, f.lab1.address+" "+hostKey) {
		t.Errorf("the joiner's known hosts: %q", joiner.knownHosts)
	}
	c, err := f.machines.Cluster(t.Context(), id)
	if err != nil || len(c.Status.Members) != 2 || c.Status.Members[1].Name != "pve-2" || c.Status.Members[1].Machine != m.ID {
		t.Errorf("the cluster after the join: %+v %v", c.Status, err)
	}
	if level, _ := f.flag(t, twoMembersFlag(id)); level != flags.Attention {
		t.Error("the cluster of two is not flagged")
	}
}

// thirdMember adds lab-3 to the fixture and to the pretend cluster.
func (f *fixture) thirdMember(t *testing.T, pc *proxmoxtest.Cluster) *pretendMachine {
	t.Helper()
	signer, err := ssh.ParsePrivateKey(f.givenKey)
	if err != nil {
		t.Fatal(err)
	}
	lab3 := newPretendMachine(t, "192.168.150.13", "lab-3", signer.PublicKey())
	lab3.cluster = pc
	lab3.facts.Products = []Product{{Name: "Proxmox VE", Version: "9.3.1"}}
	f.machines.dialer.(*pretendDialer).machines[lab3.address] = lab3
	pc.Update(func(s *proxmoxtest.State) {
		s.Members = append(s.Members, proxmoxtest.Member{Name: "lab-3", Address: lab3.address, Online: true, CPUs: 2, Memory: 4 << 30})
	})
	return lab3
}

func TestRemovingAMemberShutsItDownTakesItOutAndFlagsIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	pc := f.withCluster(t, true)
	lab3 := f.thirdMember(t, pc)
	f.connected(t)
	creds := f.debianKey()
	f.connectCluster(t, f.lab1.address, &creds)
	clusters, _ := f.machines.Clusters(t.Context())
	c := clusters[0]
	lab2, third := f.machineAt(t, f.lab2.address), f.machineAt(t, lab3.address)
	pc.Update(func(s *proxmoxtest.State) { s.Guests[1].Node = "lab-2" })
	pretendAuthorized.Lock()
	pretendAuthorized.keys[pc] = []string{rootKey("lab-1"), rootKey("lab-2"), rootKey("lab-3")}
	pretendAuthorized.Unlock()

	_, err := f.engine.Preview(t.Context(), f.grace, RemoveMemberKind, RemoveMemberParameters{Cluster: c.ID, Machine: lab2.ID})
	if err == nil || !strings.Contains(err.Error(), "lab-2 holds web 101; move or delete them before removing it") {
		t.Errorf("removing a member that holds a guest: %v", err)
	}
	lab3.mu.Lock()
	lab3.goesDown = true
	lab3.mu.Unlock()
	p, report := f.previewAndRun(t, RemoveMemberKind, RemoveMemberParameters{Cluster: c.ID, Machine: third.ID})
	want := []string{
		"Shut down lab-3 through its operating system, and wait until it no longer answers",
		"Take lab-3 out of the cluster office through lab-1: delete it from the cluster, its root key from the members' keys and its folder from /etc/pve/nodes, and check that the cluster holds its majority" + twoMembers,
		"Record that lab-3 left the cluster office, and flag it until it is installed anew or wiped: started as it is, it would disturb the cluster",
	}
	if got := stepNames(p.Steps); !slices.Equal(got, want) {
		t.Errorf("steps:\n got %q\nwant %q", got, want)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("removing lab-3: %+v", report.Steps)
	}
	if st := pc.State(); len(st.Members) != 2 || slices.ContainsFunc(st.Members, func(m proxmoxtest.Member) bool { return m.Name == "lab-3" }) {
		t.Errorf("the cluster's members: %+v", st.Members)
	}
	if slices.Contains(authorized(pc), rootKey("lab-3")) {
		t.Error("lab-3's root key is still trusted")
	}
	if got := f.machine(t, third.ID); got.Cluster != nil {
		t.Errorf("lab-3's cluster: %+v", got.Cluster)
	}
	if level, message := f.flag(t, leftFlag(third.ID)); level != flags.Attention || !strings.Contains(message, "install it anew or wipe it before starting it") {
		t.Errorf("lab-3's flag: %s %q", level, message)
	}
	f.observeOnce(t)
	if level, _ := f.flag(t, twoMembersFlag(c.ID)); level != flags.Attention {
		t.Error("the cluster of two is not flagged")
	}

	// From two members to one, the member that remains takes one expected
	// vote first.
	pc.Update(func(s *proxmoxtest.State) { s.Guests[1].Node = "lab-1" })
	f.lab2.mu.Lock()
	f.lab2.goesDown = true
	f.lab2.mu.Unlock()
	p, report = f.previewAndRun(t, RemoveMemberKind, RemoveMemberParameters{Cluster: c.ID, Machine: lab2.ID})
	if !strings.Contains(p.Steps[1].Name, "through lab-1, which takes 1 expected vote first, as the member that remains") || report.State != changes.Succeeded {
		t.Fatalf("removing lab-2: %q %s %+v", p.Steps[1].Name, report.State, report.Steps)
	}
	f.observeOnce(t)
	lab1 := f.machineAt(t, f.lab1.address)
	if _, err := f.engine.Preview(t.Context(), f.grace, RemoveMemberKind, RemoveMemberParameters{Cluster: c.ID, Machine: lab1.ID}); err == nil ||
		!strings.Contains(err.Error(), "the cluster's only member") {
		t.Errorf("removing the only member: %v", err)
	}
}

func TestAMembersInterfaceOnTheClustersSubnetIsAVLANOrABridge(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.machines.UseAddresses(newFakeAddresses())
	spec := MemberSpec{Name: "pve-1", Address: netip.MustParseAddr("192.168.150.41"), ClusterCard: "eno2", ClusterAddress: "10.20.0.11/24"}
	vlan, err := f.machines.clusterInterface(t.Context(), 1, spec)
	if err != nil || vlan.text() != "VLAN interface vmbr0.20, VLAN 20 on vmbr0, with 10.20.0.11/24" {
		t.Errorf("on a subnet with a VLAN: %q %v", vlan.text(), err)
	}
	spec.ClusterAddress = "192.168.150.101/24"
	bridge, err := f.machines.clusterInterface(t.Context(), 2, spec)
	if err != nil || bridge.text() != "bridge vmbr1 over eno2, with 192.168.150.101/24" {
		t.Errorf("on a subnet without a VLAN: %q %v", bridge.text(), err)
	}
	spec.ClusterCard = ""
	if _, err := f.machines.clusterInterface(t.Context(), 2, spec); err == nil {
		t.Error("a bridge with no card")
	}
	if link0, link1 := spec.links(); link0 != "192.168.150.101" || link1 != "192.168.150.41" {
		t.Errorf("the links on the cluster's subnet: %s, %s", link0, link1)
	}
	spec.ClusterAddress = ""
	if link0, link1 := spec.links(); link0 != "192.168.150.41" || link1 != "" {
		t.Errorf("the links on the main network: %s, %s", link0, link1)
	}
	if _, err := f.machines.FormClusterParametersFor(t.Context(), f.grace, "office", 2, 1, install.NoSubscription, nil); err == nil ||
		!strings.Contains(err.Error(), "choose the cluster's members") {
		t.Errorf("forming of no members: %v", err)
	}
	params, err := f.machines.FormClusterParametersFor(t.Context(), f.grace, "office", 2, 1, install.NoSubscription,
		[]MemberChoice{{Machine: f.connected(t).ID, Disk: "vda", Name: "pve-1"}})
	if err != nil || len(params.Members) != 1 || params.Members[0].ClusterAddress == "" || params.Members[0].ClusterCard != "" ||
		params.Members[0].Address == netip.MustParsePrefix(params.Members[0].ClusterAddress).Addr() {
		t.Errorf("the offered addresses: %+v %v", params, err)
	}
}

func TestAClusterNameAndItsMembersAreChecked(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, tc := range []struct {
		params FormClusterParameters
		want   string
	}{
		{FormClusterParameters{Name: "a cluster", Members: []MemberSpec{{}}}, "is no cluster name"},
		{FormClusterParameters{Name: "office"}, "at least one member"},
		{FormClusterParameters{Name: "office", Members: []MemberSpec{{Machine: 1, Disk: "vda", Name: "pve-1", Address: netip.MustParseAddr("10.0.0.1")},
			{Machine: 2, Disk: "vda", Name: "pve-1", Address: netip.MustParseAddr("10.0.0.2")}}}, "two members are named pve-1"},
		{FormClusterParameters{Name: "office", ClusterSubnet: 1, Members: []MemberSpec{{Machine: 1, Disk: "vda", Name: "pve-1", Address: netip.MustParseAddr("10.0.0.1")}}},
			"needs its address on the cluster's subnet"},
	} {
		if _, err := f.engine.Preview(t.Context(), f.grace, FormClusterKind, tc.params); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v, want %q", tc.params, err, tc.want)
		}
	}
}
