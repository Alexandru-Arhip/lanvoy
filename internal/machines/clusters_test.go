package machines

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox/proxmoxtest"
)

// clusterRun answers the scripts a member of a pretend cluster answers: what
// connecting a cluster reads, and pveum making Lanvoy's API token. ok is
// false for any other script.
func (p *pretendMachine) clusterRun(username string, privileged bool, script string, stdin []byte) ([]byte, bool, error) {
	if out, ok, err := p.guestRun(username, privileged, script, stdin); ok {
		return out, ok, err
	}
	switch script {
	case asRoot(username, clusterLookScript):
		if !privileged {
			return nil, true, errors.New("exit status 1: sudo: a password is required")
		}
		if p.cluster == nil {
			return []byte("version=\nstatus=\nauthority:\n"), true, nil
		}
		version := p.pveVersion
		if version == "" {
			version = "9.3.1"
		}
		return fmt.Appendf(nil, "version=%s\nstatus=%s\nauthority:\n%s", version, p.cluster.StatusJSON(), p.cluster.Authority()), true, nil
	case asRoot(username, createClusterScript), asRoot(username, joinScript), asRoot(username, delnodeScript),
		asRoot(username, rootKeyScript), asRoot(username, authorizeScript), asRoot(username, trustedKeyScript),
		asRoot(username, knownHostScript), asRoot(username, knownHostCheckScript):
		if !privileged {
			return nil, true, errors.New("exit status 1: sudo: a password is required")
		}
		out, err := p.formRun(username, script, stdin)
		return out, true, err
	case asRoot(username, tokenScript):
		if !privileged {
			return nil, true, errors.New("exit status 1: sudo: a password is required")
		}
		if p.cluster == nil {
			return nil, true, errors.New("exit status 127: sh: 3: pveum: not found")
		}
		out, _ := json.Marshal(map[string]any{"full-tokenid": APIToken, "info": map[string]string{"privsep": "0"}, "value": p.cluster.AddToken(APIToken)})
		return out, true, nil
	}
	return nil, false, nil
}

// pretendAuthorized are the root keys each pretend cluster's members share,
// as /etc/pve/priv/authorized_keys holds them.
var pretendAuthorized = struct {
	sync.Mutex
	keys map[*proxmoxtest.Cluster][]string
}{keys: map[*proxmoxtest.Cluster][]string{}}

func authorized(c *proxmoxtest.Cluster) []string {
	pretendAuthorized.Lock()
	defer pretendAuthorized.Unlock()
	return slices.Clone(pretendAuthorized.keys[c])
}

// rootKey is the key root on a pretend member signs in to the others with.
func rootKey(host string) string {
	return "ssh-rsa AAAAB3NzaC1yc2E" + strings.ReplaceAll(host, "-", "") + " root@" + host
}

// formRun answers the scripts that form a cluster and change its members,
// as a Proxmox VE member does them.
func (p *pretendMachine) formRun(username, script string, stdin []byte) ([]byte, error) {
	lines := strings.Split(string(stdin), "\n")
	for len(lines) < 3 {
		lines = append(lines, "")
	}
	if p.cluster == nil {
		return nil, errors.New("exit status 127: sh: 1: pvecm: not found")
	}
	switch script {
	case asRoot(username, createClusterScript):
		if name := p.cluster.State().Name; name != "" {
			if name == lines[0] {
				return nil, nil
			}
			return nil, errors.New("exit status 3: it belongs to another cluster already")
		}
		p.cluster.Update(func(s *proxmoxtest.State) { s.Name, s.Quorate = lines[0], true })
		p.links = []string{lines[1], lines[2]}
	case asRoot(username, rootKeyScript):
		return []byte(rootKey(p.facts.HostName) + "\n"), nil
	case asRoot(username, authorizeScript), asRoot(username, trustedKeyScript):
		key := strings.TrimSpace(string(stdin))
		pretendAuthorized.Lock()
		defer pretendAuthorized.Unlock()
		held := slices.Contains(pretendAuthorized.keys[p.cluster], key)
		if script == asRoot(username, trustedKeyScript) {
			if !held {
				return nil, errors.New("exit status 1")
			}
			return nil, nil
		}
		if !held {
			pretendAuthorized.keys[p.cluster] = append(pretendAuthorized.keys[p.cluster], key)
		}
	case asRoot(username, knownHostScript):
		if line := strings.TrimSpace(string(stdin)); !slices.Contains(p.knownHosts, line) {
			p.knownHosts = append(p.knownHosts, line)
		}
	case asRoot(username, knownHostCheckScript):
		if !slices.Contains(p.knownHosts, strings.TrimSpace(string(stdin))) {
			return nil, errors.New("exit status 1")
		}
	case asRoot(username, joinScript):
		if p.silentJoins > 0 {
			p.silentJoins--
			return nil, nil
		}
		if p.failJoins > 0 {
			p.failJoins--
			return nil, errors.New("exit status 255: unable to connect to the peer")
		}
		if p.cluster.State().Name != "" {
			return nil, errors.New("exit status 3: it belongs to a cluster already")
		}
		peer := p.peers[lines[0]]
		if peer == nil {
			return nil, fmt.Errorf("exit status 255: ssh: connect to host %s port 22: No route to host", lines[0])
		}
		peer.mu.Lock()
		cluster, hostKey := peer.cluster, peer.hostKey.PublicKey()
		peer.mu.Unlock()
		if !slices.Contains(authorized(cluster), rootKey(p.facts.HostName)) {
			return nil, fmt.Errorf("exit status 255: root@%s: Permission denied (publickey)", lines[0])
		}
		if !slices.Contains(p.knownHosts, lines[0]+" "+strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey)))) {
			return nil, errors.New("exit status 255: Host key verification failed")
		}
		cluster.Update(func(s *proxmoxtest.State) {
			s.Members = append(s.Members, proxmoxtest.Member{Name: p.facts.HostName, Address: p.address, Online: true, CPUs: 2, Memory: 4 << 30})
		})
		p.cluster, p.links = cluster, []string{lines[1], lines[2]}
	case asRoot(username, delnodeScript):
		name := lines[0]
		// Of two members, the one that remains holds no majority alone
		// until it takes one expected vote.
		if len(p.cluster.State().Members) == 2 && lines[1] != "yes" {
			return nil, errors.New("exit status 255: cluster not ready - no quorum?")
		}
		p.cluster.Update(func(s *proxmoxtest.State) {
			s.Members = slices.DeleteFunc(s.Members, func(m proxmoxtest.Member) bool { return m.Name == name })
			s.Quorate = true
		})
		pretendAuthorized.Lock()
		pretendAuthorized.keys[p.cluster] = slices.DeleteFunc(pretendAuthorized.keys[p.cluster], func(k string) bool {
			return strings.HasSuffix(k, " root@"+name)
		})
		pretendAuthorized.Unlock()
	}
	return nil, nil
}

const clusterID = "mhnvtcwukmwyjjsbshvv"

// The pretend guests: a virtual machine and a container on lab-1.
const (
	vmUUID = "6f1c2a9e-0000-4000-8000-000000000100"
	ctMAC  = "bc:24:11:00:00:02"
)

func pretendGuests() []proxmoxtest.Guest {
	return []proxmoxtest.Guest{
		{ID: 100, UID: "akqrgcd56vohpafjqfk4", Kind: proxmox.VirtualMachine, Name: "db", Node: "lab-1", State: "running", CPUs: 2, Memory: 2 << 30,
			UUID: vmUUID, Agent: true,
			Cards:      []proxmox.Card{{Name: "net0", MAC: "bc:24:11:00:00:01", Bridge: "vmbr0"}},
			Disks:      []proxmox.Disk{{Name: "scsi0", Storage: "local-lvm", Volume: "vm-100-disk-0", Size: 32 << 30}},
			Interfaces: []proxmox.Interface{{Name: "eth0", MAC: "bc:24:11:00:00:01", Addresses: []string{"192.168.150.50/24"}}}},
		{ID: 101, Kind: proxmox.Container, Name: "web", Node: "lab-1", State: "running", CPUs: 1, Memory: 512 << 20,
			Cards:      []proxmox.Card{{Name: "net0", MAC: ctMAC, Bridge: "vmbr0"}},
			Disks:      []proxmox.Disk{{Name: "rootfs", Storage: "local-lvm", Volume: "vm-101-disk-0", Size: 8 << 30}},
			Interfaces: []proxmox.Interface{{Name: "eth0", MAC: ctMAC, Addresses: []string{"192.168.150.51/24"}}}},
	}
}

// withCluster makes lab-1, and lab-2 when two, the members of a pretend
// Proxmox VE cluster holding the pretend guests, standalone with one member.
func (f *fixture) withCluster(t *testing.T, two bool) *proxmoxtest.Cluster {
	t.Helper()
	state := proxmoxtest.State{
		ID: clusterID, Quorate: true,
		Members: []proxmoxtest.Member{{Name: "lab-1", Address: f.lab1.address, Online: true, CPUs: 2, Memory: 4 << 30, Used: 1 << 30, Disk: 20 << 30}},
		Guests:  pretendGuests(),
		Storage: []proxmox.Storage{{Name: "local", Node: "lab-1", Type: "dir", Size: 20 << 30, Used: 6 << 30}},
	}
	members := []*pretendMachine{f.lab1}
	if two {
		state.Name = "office"
		state.Members = append(state.Members, proxmoxtest.Member{Name: "lab-2", Address: f.lab2.address, Online: true, CPUs: 2, Memory: 4 << 30})
		members = append(members, f.lab2)
	}
	c := proxmoxtest.New(t, state)
	for _, m := range members {
		m.mu.Lock()
		m.cluster = c
		m.facts.Products = []Product{{Name: "Proxmox VE", Version: "9.3.1"}}
		m.mu.Unlock()
	}
	f.machines.clusterAddress = func(string) string { return c.Address() }
	f.machines.UseFlags(flags.New(f.db.Core))
	return c
}

// connectCluster previews connecting the cluster through address, with the
// given credentials if any, as Grace asks, approves and starts it.
func (f *fixture) connectCluster(t *testing.T, address string, c *Credentials) (changes.Preview, changes.Report) {
	t.Helper()
	params := ConnectClusterParameters{Address: address, RequestedBy: f.grace}
	if c != nil {
		params.Credentials = f.give(t, *c)
	}
	return f.previewAndRun(t, ConnectClusterKind, params)
}

// guest returns the machine of the guest with id in the only cluster.
func (f *fixture) guest(t *testing.T, id int) Machine {
	t.Helper()
	var machine int64
	if err := f.db.Superuser.QueryRow(t.Context(),
		"SELECT id FROM live.machines WHERE guest_id = $1 AND gone_at IS NULL", id).Scan(&machine); err != nil {
		t.Fatalf("the guest %d: %v", id, err)
	}
	return f.machine(t, machine)
}

func stepNames(steps []changes.PlannedStep) []string {
	names := make([]string, len(steps))
	for i, s := range steps {
		names[i] = s.Name
	}
	return names
}

func TestConnectingAClusterThroughAMemberLanvoyReachesNeedsNoCredentials(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	pc := f.withCluster(t, false)
	lab1 := f.connected(t)
	p, report := f.connectCluster(t, f.lab1.address, nil)
	if !p.Access {
		t.Error("connecting a cluster is not an access change")
	}
	fp, _ := proxmox.Fingerprint(pc.Authority())
	want := []string{
		"Record lab-1 as a Proxmox VE cluster of one, ID " + clusterID + ", trusting its certificate authority, SHA-256 " + fp,
		"Create Lanvoy's own account on the Proxmox VE API of lab-1, lanvoy@pam, with the Administrator role and an API token",
		"Give Grace Example, who asked, the whole scope on the cluster lab-1",
	}
	if got := stepNames(p.Steps); !slices.Equal(got, want) {
		t.Errorf("steps:\n got %q\nwant %q", got, want)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("connect: %s %+v", report.State, report.Steps)
	}
	clusters, err := f.machines.Clusters(t.Context())
	if err != nil || len(clusters) != 1 {
		t.Fatalf("clusters: %v %v", clusters, err)
	}
	c := clusters[0]
	if c.PlatformID != clusterID || c.Name != "lab-1" || c.Status == nil || !c.Status.Standalone || !c.Status.Majority ||
		len(c.Status.Members) != 1 || c.Status.Members[0].Machine != lab1.ID || c.Status.Members[0].Memory != 4<<30 {
		t.Errorf("the cluster: %+v %+v", c, c.Status)
	}
	if got := f.machine(t, lab1.ID).Cluster; got == nil || got.ID != c.ID || got.Member != "lab-1" || got.Guest != nil {
		t.Errorf("lab-1's cluster: %+v", got)
	}
	if !slices.Equal(pc.Tokens(), []string{APIToken}) {
		t.Errorf("tokens: %v", pc.Tokens())
	}
	if n := f.count(t, "SELECT count(*) FROM live.clusters WHERE position($1::bytea IN token_secret) > 0", []byte(pc.AddToken("other"))); n != 0 {
		t.Error("a token kept in plain text")
	}
	if n := f.count(t, "SELECT count(*) FROM accounts.scopes WHERE person_id = $1 AND cluster_id = $2 AND level = 'whole'", f.grace, c.ID); n != 1 {
		t.Error("Grace holds no whole scope on the cluster")
	}
	vm, ct := f.guest(t, 100), f.guest(t, 101)
	if vm.State != Observed || vm.SystemUUID != vmUUID || vm.HostName != "db" || vm.OSReached || vm.Cluster == nil || vm.Cluster.Host != lab1.ID {
		t.Errorf("the virtual machine: %+v %+v", vm, vm.Cluster)
	}
	g := vm.Cluster.Guest
	if g.State != "running" || g.CPUs != 2 || g.Memory != 2<<30 || len(g.Disks) != 1 || g.Disks[0].Size != 32<<30 ||
		len(g.Interfaces) != 1 || g.Interfaces[0].Addresses[0] != "192.168.150.50/24" {
		t.Errorf("the virtual machine's guest: %+v", g)
	}
	if ct.SystemUUID != "" || ct.Cluster.Guest.Kind != proxmox.Container || ct.Cluster.Guest.MACs()[0] != ctMAC {
		t.Errorf("the container: %+v %+v", ct, ct.Cluster.Guest)
	}
	if o := f.outside(t, vm.ID); len(o) != 0 {
		t.Errorf("discovering a guest made outside changes: %v", o)
	}
	// Connecting again finds everything in place.
	_, again := f.connectCluster(t, f.lab1.address, nil)
	for _, s := range again.Steps {
		if s.Result != changes.AlreadyDone {
			t.Errorf("connecting again: %s %s", s.Name, s.Result)
		}
	}
}

func TestConnectingAClusterConnectsTheMembersLanvoyDoesNotReach(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.withCluster(t, true)
	f.connected(t)
	_, err := f.engine.Preview(t.Context(), f.grace, ConnectClusterKind, ConnectClusterParameters{Address: f.lab1.address})
	if err == nil || !strings.Contains(err.Error(), "Lanvoy does not reach lab-2, a member at "+f.lab2.address) {
		t.Errorf("without credentials for lab-2: %v", err)
	}
	creds := f.debianKey()
	p, report := f.connectCluster(t, f.lab1.address, &creds)
	names := stepNames(p.Steps)
	if len(names) != 6 || !strings.HasPrefix(names[0], "Record the machine lab-2") || !strings.HasPrefix(names[1], "Create Lanvoy's own account, lanvoy") ||
		!strings.HasPrefix(names[2], "Record the Proxmox VE cluster office, ID "+clusterID+", with its members lab-1 and lab-2,") ||
		names[5] != "Forget the credentials given to connect the cluster's members" {
		t.Errorf("steps: %q", names)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("connect: %s %+v", report.State, report.Steps)
	}
	lab2 := f.machineAt(t, f.lab2.address)
	if !lab2.OSReached || lab2.Cluster == nil || lab2.Cluster.Name != "office" || lab2.Cluster.Member != "lab-2" {
		t.Errorf("lab-2: %+v %+v", lab2, lab2.Cluster)
	}
	if n := f.count(t, "SELECT count(*) FROM engine.given_credentials"); n != 0 {
		t.Error("the credentials are kept")
	}
}

func TestConnectingSomethingElseThanAClusterOfProxmoxVE9IsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.connected(t)
	if _, err := f.engine.Preview(t.Context(), f.grace, ConnectClusterKind, ConnectClusterParameters{Address: f.lab1.address}); err == nil ||
		!strings.Contains(err.Error(), "runs no Proxmox VE") {
		t.Errorf("a machine without Proxmox VE: %v", err)
	}
	pc := f.withCluster(t, false)
	pc.Update(func(s *proxmoxtest.State) { s.ID = "" })
	if _, err := f.engine.Preview(t.Context(), f.grace, ConnectClusterKind, ConnectClusterParameters{Address: f.lab1.address}); err == nil ||
		!strings.Contains(err.Error(), "pve-cluster 9.1.13") {
		t.Errorf("a cluster without an ID: %v", err)
	}
	if _, err := f.engine.Preview(t.Context(), f.grace, ConnectClusterKind, ConnectClusterParameters{Address: f.lab2.address}); err == nil ||
		!strings.Contains(err.Error(), "give credentials that work on it") {
		t.Errorf("a member Lanvoy does not reach, without credentials: %v", err)
	}
	pc.Update(func(s *proxmoxtest.State) { s.ID = clusterID })
	f.lab1.mu.Lock()
	f.lab1.pveVersion = "8.4.1"
	f.lab1.mu.Unlock()
	if _, err := f.engine.Preview(t.Context(), f.grace, ConnectClusterKind, ConnectClusterParameters{Address: f.lab1.address}); err == nil ||
		!strings.Contains(err.Error(), "runs Proxmox VE 8.4.1; Lanvoy supports Proxmox VE 9") {
		t.Errorf("Proxmox VE 8: %v", err)
	}
}

func TestWhatAGuestDoesOutsideLanvoyIsAnOutsideChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	pc := f.withCluster(t, false)
	f.connected(t)
	f.connectCluster(t, f.lab1.address, nil)
	vm := f.guest(t, 100)
	pc.Update(func(s *proxmoxtest.State) {
		// The cluster's list still says running, as it does for up to ten
		// seconds; the member tells.
		s.Guests[0].State, s.Guests[0].Listed, s.Guests[0].Memory = "stopped", "running", 4<<30
		// A container created by hand, and the one there deleted.
		s.Guests[1] = proxmoxtest.Guest{ID: 102, Kind: proxmox.Container, Name: "cache", Node: "lab-1", State: "stopped", Memory: 256 << 20,
			Cards: []proxmox.Card{{Name: "net0", MAC: "bc:24:11:00:00:03", Bridge: "vmbr0"}}}
	})
	ct := f.guest(t, 101)
	f.observeOnce(t)
	if got, want := f.outside(t, vm.ID), []string{"state: running -> stopped", "memory: 2 GiB -> 4 GiB"}; !slices.Equal(got, want) {
		t.Errorf("the virtual machine stopped by hand: %q, want %q", got, want)
	}
	if g := f.machine(t, vm.ID).Cluster.Guest; g.State != "stopped" || g.AddressesNote != "it is not running" || len(g.Interfaces) != 0 {
		t.Errorf("the stopped virtual machine: %+v", g)
	}
	if got := f.machine(t, ct.ID); got.GoneAt.IsZero() || !slices.Equal(f.outside(t, ct.ID), []string{"guest: container web, ID 101 -> deleted"}) {
		t.Errorf("the deleted container: gone %v, %q", got.GoneAt, f.outside(t, ct.ID))
	}
	added := f.guest(t, 102)
	if !slices.Equal(f.outside(t, added.ID), []string{"guest: none -> container cache, ID 102 on lab-1"}) {
		t.Errorf("the container created by hand: %q", f.outside(t, added.ID))
	}
	// The ID of a virtual machine deleted and created again names a new
	// machine: its new identifier from Proxmox VE tells, even with the same
	// system UUID, as a restored copy has.
	pc.Update(func(s *proxmoxtest.State) { s.Guests[0].UID = "bbbbbbbbbbbbbbbbbbbb" })
	f.observeOnce(t)
	again := f.guest(t, 100)
	if again.ID == vm.ID || f.machine(t, vm.ID).GoneAt.IsZero() {
		t.Errorf("a virtual machine created again under its ID: %d after %d", again.ID, vm.ID)
	}
	if again.SystemUUID != vmUUID {
		t.Errorf("the new machine's UUID is %q, which the one gone no longer holds", again.SystemUUID)
	}
	// Without identifiers, as from Proxmox VE before 9.3, a new system UUID
	// tells.
	pc.Update(func(s *proxmoxtest.State) {
		s.Guests[0].UID, s.Guests[0].UUID = "", "6f1c2a9e-0000-4000-8000-000000000999"
	})
	f.observeOnce(t)
	if third := f.guest(t, 100); third.ID == again.ID || third.SystemUUID != "6f1c2a9e-0000-4000-8000-000000000999" {
		t.Errorf("a virtual machine created again without identifiers: %d after %d", third.ID, again.ID)
	}
}

func TestAClusterWithoutAMajorityRefusesChangesAndIsFlagged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	pc := f.withCluster(t, true)
	creds := f.debianKey()
	f.connected(t)
	f.connectCluster(t, f.lab1.address, &creds)
	c, _ := f.machines.Clusters(t.Context())
	id := c[0].ID
	if level, message := f.flag(t, twoMembersFlag(id)); level != flags.Attention || !strings.Contains(message, "office has two members") {
		t.Errorf("a cluster of two: %s %q", level, message)
	}
	pc.Update(func(s *proxmoxtest.State) { s.Quorate, s.Members[1].Online = false, false })
	f.observeOnce(t)
	if level, message := f.flag(t, majorityFlag(id)); level != flags.ActNow || !strings.Contains(message, "1 of its 2 members answer") {
		t.Errorf("a cluster without a majority: %s %q", level, message)
	}
	lab1 := f.machineAt(t, f.lab1.address)
	_, err := f.engine.Preview(t.Context(), f.grace, TimeZoneKind, TimeZoneParameters{Machine: lab1.ID, From: "Etc/UTC", To: "Europe/Bucharest"})
	if err == nil || !strings.Contains(err.Error(), "cluster office has lost its majority") {
		t.Errorf("a change on a member without a majority: %v", err)
	}
	_, err = f.engine.Preview(t.Context(), f.grace, CreateLocalUserKind, CreateLocalUserParameters{
		Username: "backup", Comment: "Backups", Keys: []string{publicKey(t, "backup")}, Machines: []int64{lab1.ID},
	})
	if err == nil || !strings.Contains(err.Error(), "cluster office has lost its majority") {
		t.Errorf("a local user on a member without a majority: %v", err)
	}
	pc.Update(func(s *proxmoxtest.State) { s.Quorate, s.Members[1].Online = true, true })
	f.observeOnce(t)
	if level, _ := f.flag(t, majorityFlag(id)); level != "" {
		t.Error("the majority flag stays")
	}
	// lab-2, taken out of the cluster by hand, is no longer its member.
	pc.Update(func(s *proxmoxtest.State) { s.Name, s.Members = "", s.Members[:1] })
	f.observeOnce(t)
	if got := f.machineAt(t, f.lab2.address).Cluster; got != nil {
		t.Errorf("lab-2 out of the cluster: %+v", got)
	}
	if got := f.machineAt(t, f.lab1.address).Cluster; got == nil || got.Member != "lab-1" {
		t.Errorf("lab-1 alone: %+v", got)
	}
	if level, _ := f.flag(t, twoMembersFlag(id)); level != "" {
		t.Error("the flag for two members stays")
	}
}

func TestAClusterThatDoesNotAnswerKeepsWhatWasReadAndIsFlagged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	pc := f.withCluster(t, false)
	f.connected(t)
	f.connectCluster(t, f.lab1.address, nil)
	c, _ := f.machines.Clusters(t.Context())
	id, readAt := c[0].ID, c[0].ReadAt
	pc.Update(func(s *proxmoxtest.State) { s.Down = true })
	for range MissedReadsAllowed {
		f.observeOnce(t)
	}
	got, err := f.machines.Cluster(t.Context(), id)
	if err != nil || got.Reachable || !got.ReadAt.Equal(readAt) || got.Status == nil || got.MissedReads != MissedReadsAllowed {
		t.Errorf("an unreachable cluster: %+v %v", got, err)
	}
	if g := f.guest(t, 100).Cluster.Guest; g.State != "running" {
		t.Errorf("the guest's last state: %+v", g)
	}
	if level, message := f.flag(t, clusterLostFlag(id)); level != flags.ActNow || !strings.Contains(message, "lab-1 has not answered since") {
		t.Errorf("the unreachable flag: %s %q", level, message)
	}
	pc.Update(func(s *proxmoxtest.State) { s.Down = false })
	f.observeOnce(t)
	if level, _ := f.flag(t, clusterLostFlag(id)); level != "" {
		t.Error("the unreachable flag stays")
	}
	if n := f.count(t, "SELECT count(*) FROM history.entries WHERE kind IN ('cluster lost', 'cluster regained') AND summary LIKE 'lab-1%'"); n != 2 {
		t.Errorf("the cluster's history: %d entries", n)
	}
}

func TestAVirtualMachineConnectedOverSSHJoinsItsGuest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.withCluster(t, false)
	f.connected(t)
	f.connectCluster(t, f.lab1.address, nil)
	vm := f.guest(t, 100)
	f.lab2.mu.Lock()
	f.lab2.facts.SystemUUID, f.lab2.facts.Virtualization = strings.ToUpper(vmUUID), "kvm"
	f.lab2.mu.Unlock()
	p, err := f.engine.Preview(t.Context(), f.grace, ConnectKind, ConnectParameters{Address: f.lab2.address, Credentials: f.give(t, f.debianKey())})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(p.Steps[0].Name, ", as the virtual machine db of the cluster lab-1: its system UUID matches") {
		t.Errorf("the record step: %q", p.Steps[0].Name)
	}
	if report := f.approveAndStart(t, p); report.State != changes.Succeeded {
		t.Fatalf("connect: %s %+v", report.State, report.Steps)
	}
	joined := f.machine(t, vm.ID)
	if !joined.OSReached || joined.HostName != "lab-2" || joined.Cluster == nil || joined.Cluster.Guest.ID != 100 {
		t.Errorf("the virtual machine: %+v", joined)
	}
	f.observeOnce(t)
	if got := f.machine(t, vm.ID); got.HostName != "lab-2" || !got.Reachable {
		t.Errorf("read again: %+v", got)
	}
}

func TestAContainerJoinsItsGuestByTheMACAddressItsClusterGaveIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.lab2.mu.Lock()
	f.lab2.facts.SystemUUID, f.lab2.facts.Virtualization = "", "lxc"
	f.lab2.network.links[1]["address"] = ctMAC
	f.lab2.mu.Unlock()
	_, err := f.engine.Preview(t.Context(), f.grace, ConnectKind, ConnectParameters{Address: f.lab2.address, Credentials: f.give(t, f.debianKey())})
	if err == nil || !strings.Contains(err.Error(), "an LXC container that no cluster Lanvoy reads holds; connect its cluster first") {
		t.Errorf("a container before its cluster: %v", err)
	}
	f.withCluster(t, false)
	f.connected(t)
	f.connectCluster(t, f.lab1.address, nil)
	ct := f.guest(t, 101)
	p, report := f.previewAndRun(t, ConnectKind, ConnectParameters{Address: f.lab2.address, Credentials: f.give(t, f.debianKey())})
	if !strings.HasSuffix(p.Steps[0].Name, ", as the container web of the cluster lab-1: its MAC address matches") || report.State != changes.Succeeded {
		t.Fatalf("connect: %q %s %+v", p.Steps[0].Name, report.State, report.Steps)
	}
	joined := f.machine(t, ct.ID)
	if !joined.OSReached || joined.SystemUUID != "" || joined.Virtualization != "lxc" {
		t.Errorf("the container: %+v", joined)
	}
	// A container whose card no longer has its cluster's MAC address is
	// not that container.
	f.lab2.mu.Lock()
	f.lab2.network.links[1]["address"] = "bc:24:11:00:00:99"
	f.lab2.mu.Unlock()
	f.observeOnce(t)
	if got := f.machine(t, ct.ID); got.ReadError == "" || !strings.Contains(got.ReadError, "is no longer the container web") {
		t.Errorf("a container with another MAC address: %q", got.ReadError)
	}
	f.lab2.mu.Lock()
	f.lab2.facts.Virtualization = "docker"
	f.lab2.mu.Unlock()
	_, err = f.engine.Preview(t.Context(), f.grace, ConnectKind, ConnectParameters{Address: f.lab2.address, Credentials: f.give(t, f.debianKey())})
	if err == nil || !strings.Contains(err.Error(), "runs in a docker container") {
		t.Errorf("a Docker container: %v", err)
	}
}

func TestATokenTheClusterNoLongerKeepsIsMadeAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	pc := f.withCluster(t, false)
	f.connected(t)
	f.connectCluster(t, f.lab1.address, nil)
	pc.RemoveToken(APIToken)
	f.observeOnce(t)
	c, _ := f.machines.Clusters(t.Context())
	if !strings.Contains(c[0].ReadError, "refuses Lanvoy's API token") {
		t.Errorf("a refused token: %q", c[0].ReadError)
	}
	_, report := f.connectCluster(t, f.lab1.address, nil)
	if report.State != changes.Succeeded || report.Steps[1].Result != changes.Done {
		t.Fatalf("connect again: %s %+v", report.State, report.Steps)
	}
	f.clock.Advance(time.Second)
	f.observeOnce(t)
	if c, _ := f.machines.Clusters(t.Context()); c[0].ReadError != "" {
		t.Errorf("after connecting again: %q", c[0].ReadError)
	}
}
