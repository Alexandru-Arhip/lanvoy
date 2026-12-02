package machines

import (
	"bytes"
	"context"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox/proxmoxtest"
)

// system returns the pretend system a guest called name runs, at one of
// the addresses the plan gives guests; nil for none.
func (g *guestFixture) system(name string) *pretendMachine {
	for _, address := range []string{"10.20.0.5", "10.20.0.6", "10.20.0.7", "10.20.0.8"} {
		if m := g.dialer.at(address); m != nil {
			m.mu.Lock()
			host := m.facts.HostName
			m.mu.Unlock()
			if host == name {
				return m
			}
		}
	}
	return nil
}

// keepSnapshots has each snapshot keep the users and the time zone of the
// system it records, and each rollback give them back, as a guest's disks
// would.
func (g *guestFixture) keepSnapshots() {
	type kept struct {
		users map[string]pretendUser
		zone  string
	}
	var mu sync.Mutex
	saved := map[string]kept{}
	g.pc.OnSnapshot(func(guest proxmoxtest.Guest, name string) {
		m := g.system(guest.Name)
		if m == nil {
			return
		}
		k := kept{users: map[string]pretendUser{}}
		m.mu.Lock()
		for name, u := range m.users {
			k.users[name] = *u
		}
		k.zone = m.facts.TimeZone
		m.mu.Unlock()
		mu.Lock()
		saved[guest.Name+"@"+name] = k
		mu.Unlock()
	})
	g.pc.OnRollback(func(guest proxmoxtest.Guest, name string) {
		m := g.system(guest.Name)
		mu.Lock()
		k, ok := saved[guest.Name+"@"+name]
		mu.Unlock()
		if m == nil || !ok {
			return
		}
		m.mu.Lock()
		m.users = map[string]*pretendUser{}
		for name, u := range k.users {
			m.users[name] = &u
		}
		m.facts.TimeZone = k.zone
		m.mu.Unlock()
	})
}

// createGuest creates a guest of kind called name on member, and returns it
// as recorded.
func (g *guestFixture) createGuest(t *testing.T, kind, name, member string) Machine {
	t.Helper()
	choice := g.choice(kind, name)
	choice.Member = member
	if _, report := g.create(t, choice); report.State != changes.Succeeded {
		t.Fatalf("creating %s: %+v", name, report.Steps)
	}
	id, err := g.machines.guestNamed(t.Context(), g.cluster.ID, name)
	if err != nil || id == 0 {
		t.Fatalf("%s is not recorded: %v", name, err)
	}
	m, err := g.machines.Machine(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// reread returns a machine as recorded now.
func (g *guestFixture) reread(t *testing.T, m Machine) Machine {
	t.Helper()
	m, err := g.machines.Machine(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAVirtualMachineIsCopiedWithANewIdentityBesideTheOriginal(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	app := g.createGuest(t, proxmox.VirtualMachine, "app", "lab-2")
	original, _ := g.pc.Guest(102)
	p, err := g.machines.CloneGuestParametersFor(t.Context(), g.grace, app.ID, "app2", 1)
	if err != nil {
		t.Fatalf("the copy: %v", err)
	}
	if p.Address.String() != "10.20.0.6" {
		t.Errorf("the copy's address: %s", p.Address)
	}
	preview, report := g.previewAndRun(t, CloneGuestKind, p)
	want := []string{
		"Copy the virtual machine app whole as app2 on lab-2, while it runs: its disk onto local-lvm, with its filesystems frozen through its guest agent as the copy completes; " +
			"the copy's card, on vmbr0 in VLAN 20, gets a new MAC address and 10.20.0.6/24",
		"Give app2 a new identity through cloud-init, from a seed Lanvoy makes: its name, 10.20.0.6/24, Lanvoy's own key, a host key Lanvoy makes and a new machine ID; " +
			"start it, holding its console, and wait up to 2 seconds until Lanvoy signs in with that host key and cloud-init has finished",
		"Take app2's seed out of it and delete it from lab-2, since it holds the private half of app2's host key",
		"Add the company's 1 emergency key to the account emergency, with administrator rights, on app2",
		"Read the cluster office again, with its members",
	}
	if got := stepNames(preview.Steps); !slices.Equal(got, want) {
		t.Errorf("steps:\n got %q\nwant %q", got, want)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("copying app: %+v", report.Steps)
	}
	copied, ok := g.pc.Guest(103)
	if !ok || copied.Name != "app2" || copied.Node != "lab-2" || copied.UUID == original.UUID || copied.Cards[0].MAC == original.Cards[0].MAC ||
		copied.Disks[0].Storage != "local-lvm" || copied.Settings["ide2"] != "none,media=cdrom" {
		t.Errorf("the copy: %+v", copied)
	}
	seed, ok := g.seeds.Load(103)
	if !ok || !strings.Contains(string(seed.(map[string][]byte)["network-config"]), `"macaddress":"`+copied.Cards[0].MAC+`"`) {
		t.Errorf("app2's seed does not pick its own card, %s", copied.Cards[0].MAC)
	}
	sent := slices.IndexFunc(g.pc.Sent(), func(s proxmoxtest.Sent) bool { return strings.HasSuffix(s.Path, "/qemu/102/clone") })
	if sent < 0 || g.pc.Sent()[sent].Form.Get("full") != "1" || g.pc.Sent()[sent].Form.Get("newid") != "103" {
		t.Errorf("the clone asked: %+v", g.pc.Sent())
	}
	app2 := g.guest(t, 103)
	app = g.reread(t, app)
	if app2.HostName != "app2" || app2.State != Built || app2.Address != "10.20.0.6" || app2.Cluster.Guest.Node != "lab-2" {
		t.Errorf("app2 is recorded as %+v", app2)
	}
	if app.Address != "10.20.0.5" || app.State != Built {
		t.Errorf("app is recorded as %+v", app)
	}
	if g.system("app") == nil || g.system("app2") == nil ||
		bytes.Equal(g.system("app").hostKey.PublicKey().Marshal(), g.system("app2").hostKey.PublicKey().Marshal()) {
		t.Error("app and app2 do not each answer with their own host key")
	}
	if got := g.plan.entries(); !slices.Contains(got, "hold 10.20.0.6 for guest app2 of cluster office") || !slices.Contains(got, "hand 10.20.0.6 to eth0") {
		t.Errorf("the plan: %q", got)
	}
	g.observeOnce(t)
	if got := g.outsideChanges(t, app2.ID); len(got) != 0 {
		t.Errorf("app2's outside changes: %q", got)
	}

	// The name is the cluster's: a second copy called app2 is refused.
	if _, err := g.machines.CloneGuestParametersFor(t.Context(), g.grace, app.ID, "app2", 1); err == nil ||
		err.Error() != "the cluster office already has a guest called app2" {
		t.Errorf("a copy of a name taken: %v", err)
	}
}

func TestACopysSeedGivesItANewMachineIDAndLanvoysNewKeyAlone(t *testing.T) {
	t.Parallel()
	keys, err := newInstallKeys()
	if err != nil {
		t.Fatal(err)
	}
	plan := &guestPlan{p: CreateGuestParameters{Name: "app2", Address: netip.MustParseAddr("10.20.0.6")}, subnet: SubnetFacts{Network: netip.MustParsePrefix("10.20.0.0/24")}}
	userData := func() map[string]any {
		files, err := plan.seedFiles("bc:24:11:00:00:01", keys, "")
		if err != nil {
			t.Fatal(err)
		}
		var user map[string]any
		if err := json.Unmarshal(bytes.TrimPrefix(files["user-data"], []byte("#cloud-config\n")), &user); err != nil {
			t.Fatal(err)
		}
		return user
	}
	if user := userData(); user["bootcmd"] != nil || len(user["write_files"].([]any)) != 2 {
		t.Errorf("a new guest's seed: %v", user)
	}
	plan.original = &Machine{HostName: "app"}
	user := userData()
	boot, _ := json.Marshal(user["bootcmd"])
	if !strings.Contains(string(boot), `"cloud-init-per","instance","lanvoy-machine-id"`) || !strings.Contains(string(boot), "systemd-machine-id-setup") {
		t.Errorf("a copy's bootcmd: %s", boot)
	}
	files := user["write_files"].([]any)
	last := files[len(files)-1].(map[string]any)
	if last["path"] != "/home/lanvoy/.ssh/authorized_keys" || last["defer"] != true || last["owner"] != "lanvoy:lanvoy" ||
		strings.Count(last["content"].(string), "\n") != 1 {
		t.Errorf("a copy's account of Lanvoy's: %v", last)
	}
	setup, err := containerSetup(keys, "", true)
	if err != nil || !bytes.Contains(setup, []byte("new_identity=1\n")) {
		t.Errorf("a copied container's setup: %v", err)
	}
	if setup, _ := containerSetup(keys, "", false); !bytes.Contains(setup, []byte("new_identity=0\n")) {
		t.Error("a new container's setup makes a new machine ID")
	}
}

func TestARunningContainerIsCopiedThroughASnapshotWithItsOwnAddress(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	cache := g.createGuest(t, proxmox.Container, "cache", "lab-1")
	p, err := g.machines.CloneGuestParametersFor(t.Context(), g.grace, cache.ID, "cache2", 1)
	if err != nil {
		t.Fatalf("the copy: %v", err)
	}
	preview, report := g.previewAndRun(t, CloneGuestKind, p)
	names := stepNames(preview.Steps)
	if names[0] != "Copy the container cache whole as cache2 on lab-1, while it runs: its disk onto local-lvm, from a snapshot Lanvoy takes and deletes; "+
		"the copy's card, on vmbr0 in VLAN 20, gets a new MAC address and 10.20.0.6/24" ||
		!strings.HasPrefix(names[1], "Start cache2, with its name and 10.20.0.6/24 from Proxmox VE, then give it Lanvoy's own key, a host key Lanvoy makes and a new machine ID") {
		t.Errorf("steps: %q", names)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("copying cache: %+v", report.Steps)
	}
	copied, _ := g.pc.Guest(103)
	if copied.Name != "cache2" || copied.Settings["hostname"] != "cache2" || !strings.Contains(copied.Settings["net0"], "ip=10.20.0.6/24") ||
		!strings.Contains(copied.Settings["net0"], "tag=20") || strings.Contains(copied.Settings["net0"], "10.20.0.5") {
		t.Errorf("the copy: %+v", copied)
	}
	if m := g.guest(t, 103); m.State != Built || m.Address != "10.20.0.6" {
		t.Errorf("cache2 is recorded as %+v", m)
	}
	sent := slices.IndexFunc(g.pc.Sent(), func(s proxmoxtest.Sent) bool { return strings.HasSuffix(s.Path, "/lxc/102/clone") })
	if sent < 0 || g.pc.Sent()[sent].Form.Get("snapname") != "lanvoy-copy-103" {
		t.Errorf("the clone asked: %+v", g.pc.Sent())
	}
	if original, _ := g.pc.Guest(102); len(original.Snapshots) != 0 {
		t.Errorf("cache keeps the snapshot it was copied from: %+v", original.Snapshots)
	}
	if setup, ok := g.setups.Load(103); !ok || setup.(map[string]string)["new_identity"] != "1" {
		t.Errorf("cache2's setup: %v", setup)
	}
	if setup, ok := g.setups.Load(102); !ok || setup.(map[string]string)["new_identity"] != "0" {
		t.Errorf("cache's setup: %v", setup)
	}

	// On storage that takes no snapshots, a running container is refused.
	g.pc.Update(func(s *proxmoxtest.State) { s.NoSnapshots = map[string]bool{"local-lvm": true} })
	if _, err := g.machines.CloneGuestParametersFor(t.Context(), g.grace, cache.ID, "cache3", 1); err == nil ||
		err.Error() != "cache runs, and Proxmox VE copies a running container through a snapshot, which local-lvm does not take; shut it down first" {
		t.Errorf("a running container on storage without snapshots: %v", err)
	}
}

func TestOnlyAGuestLanvoyBuiltIsCopied(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	db := g.guest(t, 100)
	if _, err := g.machines.CloneGuestParametersFor(t.Context(), g.grace, db.ID, "db2", 1); err == nil ||
		err.Error() != "Lanvoy copies only the guests it built, whose systems take a new identity from it; db is not one" {
		t.Errorf("a guest Lanvoy did not build: %v", err)
	}
	app := g.createGuest(t, proxmox.VirtualMachine, "app", "lab-2")
	if _, err := g.machines.CloneGuestParametersFor(t.Context(), g.grace, app.ID, "App 2", 1); err == nil || !strings.Contains(err.Error(), "is no host name") {
		t.Errorf("a copy's name: %v", err)
	}
}

func TestASnapshotIsTakenRolledBackWithItsAccountsInLineAndDeleted(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	g.keepSnapshots()
	app := g.createGuest(t, proxmox.VirtualMachine, "app", "lab-2")
	ada, _ := g.adaAccount(t, true)
	if _, err := g.db.Superuser.Exec(t.Context(), "INSERT INTO accounts.accounts (person_id, username, role, created_at) VALUES ($1, 'ada', 'engineer', now())", ada.Person); err != nil {
		t.Fatal(err)
	}
	steps, err := g.machines.AccountSteps(t.Context(), ada, []int64{app.ID})
	if err != nil {
		t.Fatal(err)
	}
	runSteps(t, steps)

	// The snapshot holds Ada's account; Ada is locked out since.
	p, err := g.machines.SnapshotParametersFor(t.Context(), app.ID, "with-ada", " before the upgrade ")
	if err != nil {
		t.Fatalf("the snapshot: %v", err)
	}
	preview, report := g.previewAndRun(t, SnapshotGuestKind, p)
	if got := stepNames(preview.Steps); !slices.Equal(got, []string{
		`Take the snapshot with-ada of the virtual machine app: its disk, without its memory, with its filesystems frozen through its guest agent while it is taken, described as "before the upgrade"`,
	}) {
		t.Errorf("steps: %q", got)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the snapshot: %+v", report.Steps)
	}
	if i := slices.IndexFunc(g.pc.Sent(), func(s proxmoxtest.Sent) bool { return strings.HasSuffix(s.Path, "/qemu/102/snapshot") }); i < 0 ||
		g.pc.Sent()[i].Form.Get("vmstate") != "0" || g.pc.Sent()[i].Form.Get("description") != "before the upgrade" {
		t.Errorf("the snapshot asked: %+v", g.pc.Sent())
	}
	app = g.reread(t, app)
	if len(app.Cluster.Guest.Snapshots) != 1 || app.Cluster.Guest.Snapshots[0].Name != "with-ada" || app.Cluster.Guest.Snapshots[0].Description != "before the upgrade" {
		t.Errorf("app's snapshots: %+v", app.Cluster.Guest.Snapshots)
	}
	locked := ada
	locked.Active = false
	steps, err = g.machines.AccountSteps(t.Context(), locked, []int64{app.ID})
	if err != nil {
		t.Fatal(err)
	}
	runSteps(t, steps)
	if u, _ := g.system("app").user("ada"); !u.expired {
		t.Fatal("Ada is not locked out of app")
	}
	// The company registers a second emergency key since, which the
	// rollback puts on app.
	newKeys := []string{publicKey(t, "it-safe"), publicKey(t, "it-safe-2")}
	if _, report := g.previewAndRun(t, EmergencyKeysKind, EmergencyKeysParameters{Keys: newKeys}); report.State != changes.Succeeded {
		t.Fatalf("the new emergency keys: %+v", report.Steps)
	}
	// A time zone changed by hand since is an outside change; the rollback
	// takes it back as its own doing.
	system := g.system("app")
	system.mu.Lock()
	system.facts.TimeZone = "Europe/Paris"
	system.mu.Unlock()
	g.observeOnce(t)
	outside := len(g.outsideChanges(t, app.ID))
	before, err := g.machines.readNow(t.Context(), app)
	if err != nil {
		t.Fatal(err)
	}

	choice, err := g.machines.SnapshotChoiceFor(t.Context(), app.ID, "with-ada")
	if err != nil {
		t.Fatal(err)
	}
	preview, report = g.previewAndRun(t, RollbackGuestKind, choice)
	names := stepNames(preview.Steps)
	if len(names) != 3 || !strings.HasPrefix(names[0], "Roll the virtual machine app back to its snapshot with-ada, taken ") ||
		!strings.HasSuffix(names[0], ": its disk returns to that moment; Proxmox VE stops it first") ||
		names[1] != "Start the virtual machine app through its cluster from the snapshot with-ada, and wait until its operating system answers" ||
		!strings.HasPrefix(names[2], "Bring the accounts on app in line with access as it stands, since the snapshot with-ada holds them as they were then") {
		t.Errorf("steps: %q", names)
	}
	effects := preview.Steps[0].Effects
	if len(effects.Destroys) != 1 || effects.Destroys[0] != "everything app's disks took since the snapshot with-ada; it cannot be undone" || len(effects.Stops) != 1 {
		t.Errorf("the rollback's effects: %+v", effects)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the rollback: %+v", report.Steps)
	}
	if u, ok := g.system("app").user("ada"); !ok || !u.expired {
		t.Errorf("Ada's account on app after the rollback: %+v", u)
	}
	if u, _ := g.system("app").user(EmergencyAccount); len(u.keys) != 2 {
		t.Errorf("app's emergency account holds %d keys after the rollback", len(u.keys))
	}
	after, err := g.machines.readNow(t.Context(), app)
	if err != nil || after.BootID == before.BootID {
		t.Errorf("app did not start again: %v", err)
	}
	if n := g.count(t, "SELECT count(*) FROM history.account_catch_ups WHERE machine_id = $1 AND username = 'ada' AND NOT active", app.ID); n != 1 {
		t.Errorf("Ada's lock was put back %d times", n)
	}
	g.observeOnce(t)
	if got := g.outsideChanges(t, app.ID); len(got) != outside {
		t.Errorf("app's outside changes: %q", got)
	}
	if app = g.reread(t, app); app.TimeZone == "Europe/Paris" {
		t.Errorf("app is recorded in %s", app.TimeZone)
	}

	// The snapshot is deleted.
	preview, report = g.previewAndRun(t, DeleteSnapshotKind, choice)
	if effects := preview.Steps[0].Effects; len(effects.Destroys) != 1 || effects.Destroys[0] != "the snapshot with-ada of app; it cannot be undone" {
		t.Errorf("deleting the snapshot: %+v", effects)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("deleting the snapshot: %+v", report.Steps)
	}
	if guest, _ := g.pc.Guest(102); len(guest.Snapshots) != 0 {
		t.Errorf("app keeps %+v", guest.Snapshots)
	}
	if app = g.reread(t, app); len(app.Cluster.Guest.Snapshots) != 0 {
		t.Errorf("app is recorded with %+v", app.Cluster.Guest.Snapshots)
	}
}

func TestARollbackOfAStoppedGuestOwesItsAccountsUntilItAnswers(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	app := g.createGuest(t, proxmox.VirtualMachine, "app", "lab-2")
	ada, _ := g.adaAccount(t, true)
	steps, err := g.machines.AccountSteps(t.Context(), ada, []int64{app.ID})
	if err != nil {
		t.Fatal(err)
	}
	runSteps(t, steps)
	p, err := g.machines.SnapshotParametersFor(t.Context(), app.ID, "first", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, report := g.previewAndRun(t, SnapshotGuestKind, p); report.State != changes.Succeeded {
		t.Fatalf("the snapshot: %+v", report.Steps)
	}
	if _, report := g.previewAndRun(t, ShutDownKind, PowerParameters{Machines: []int64{app.ID}}); report.State != changes.Succeeded {
		t.Fatalf("shutting app down: %+v", report.Steps)
	}
	choice, _ := g.machines.SnapshotChoiceFor(t.Context(), app.ID, "first")
	preview, report := g.previewAndRun(t, RollbackGuestKind, choice)
	names := stepNames(preview.Steps)
	if len(names) != 2 || strings.HasSuffix(names[0], "Proxmox VE stops it first") ||
		!strings.HasPrefix(names[1], "Owe app its accounts as access stands, since the snapshot first holds them as they were then: app stays stopped") {
		t.Errorf("steps: %q", names)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the rollback: %+v", report.Steps)
	}
	if guest, _ := g.pc.Guest(102); guest.State != "stopped" {
		t.Errorf("app is %s", guest.State)
	}
	if n := g.count(t, "SELECT count(*) FROM live.machine_accounts WHERE machine_id = $1 AND owed_since IS NOT NULL", app.ID); n != 1 {
		t.Errorf("app owes %d accounts", n)
	}
	if !slices.ContainsFunc(g.flagged(t), func(f flags.Flag) bool { return f.Subject == owedFlag(app.ID) }) {
		t.Errorf("app is not flagged: %+v", g.flagged(t))
	}
}

func TestCopiesAndMovesHoldTheClusterAndTheGuest(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	kinds := g.machines.Kinds()
	for kind, params := range map[string]any{
		CloneGuestKind:   CloneGuestParameters{Machine: 7, Cluster: 3, Name: "app2", Subnet: 1, Address: netip.MustParseAddr("10.20.0.6")},
		MigrateGuestKind: MigrateGuestParameters{Machine: 7, Cluster: 3, Member: "lab-1"},
	} {
		raw, _ := json.Marshal(params)
		action, err := kinds[kind](raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := action.Targets(); !slices.Equal(got, []string{clusterTarget(3), machineTarget(7)}) {
			t.Errorf("%s holds %q", kind, got)
		}
	}
}

func TestASnapshotIsRefusedWhereItsStorageTakesNone(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	app := g.createGuest(t, proxmox.VirtualMachine, "app", "lab-2")
	for name, want := range map[string]string{
		"1st":     `a snapshot's name starts with a letter, then has 1 to 39 letters, digits, hyphens or underscores, and is not "current"`,
		"current": `a snapshot's name starts with a letter, then has 1 to 39 letters, digits, hyphens or underscores, and is not "current"`,
		"a b":     `a snapshot's name starts with a letter, then has 1 to 39 letters, digits, hyphens or underscores, and is not "current"`,
	} {
		if _, err := g.machines.SnapshotParametersFor(t.Context(), app.ID, name, ""); err == nil || err.Error() != want {
			t.Errorf("the name %q: %v", name, err)
		}
	}
	g.pc.Update(func(s *proxmoxtest.State) { s.NoSnapshots = map[string]bool{"local-lvm": true} })
	if _, err := g.machines.SnapshotParametersFor(t.Context(), app.ID, "first", ""); err == nil ||
		err.Error() != "app's disk is on local-lvm, which takes no snapshots, as Proxmox VE reports" {
		t.Errorf("storage without snapshots: %v", err)
	}
}

func TestARunningVirtualMachineMovesWithoutRestarting(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	app := g.createGuest(t, proxmox.VirtualMachine, "app", "lab-2")
	// The cluster's list names lab-2, and lags behind the move.
	g.observeOnce(t)
	before, err := g.machines.readNow(t.Context(), app)
	if err != nil {
		t.Fatal(err)
	}
	rooms, suggested, reason, err := g.machines.MigrationRoom(t.Context(), app.ID)
	if err != nil || suggested != "lab-1" || len(rooms) != 1 || !strings.HasPrefix(reason, "only member that can hold it: ") {
		t.Fatalf("the room: %+v %q %q %v", rooms, suggested, reason, err)
	}
	p, err := g.machines.MigrateGuestParametersFor(t.Context(), app.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	preview, report := g.previewAndRun(t, MigrateGuestKind, p)
	if got := stepNames(preview.Steps); len(got) != 1 ||
		!strings.HasPrefix(got[0], "Move the virtual machine app from lab-2 to lab-1, which Lanvoy suggests, with the only member that can hold it: ") ||
		!strings.HasSuffix(got[0], ", while it runs: its memory and its disk on local-lvm go across the cluster's network; if the move fails, app keeps running on lab-2") {
		t.Errorf("steps: %q", got)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("moving app: %+v", report.Steps)
	}
	moved, _ := g.pc.Guest(102)
	if moved.Node != "lab-1" || moved.State != "running" {
		t.Errorf("app is %s on %s", moved.State, moved.Node)
	}
	sent := slices.IndexFunc(g.pc.Sent(), func(s proxmoxtest.Sent) bool { return strings.HasSuffix(s.Path, "/qemu/102/migrate") })
	if sent < 0 || g.pc.Sent()[sent].Form.Get("online") != "1" || g.pc.Sent()[sent].Form.Get("with-local-disks") != "1" {
		t.Errorf("the move asked: %+v", g.pc.Sent())
	}
	after, err := g.machines.readNow(t.Context(), app)
	if err != nil || after.BootID != before.BootID {
		t.Errorf("app restarted: %v", err)
	}
	// The cluster's list still names lab-2; the record names lab-1, and keeps
	// it once the list catches up.
	if app = g.reread(t, app); app.Cluster.Guest.Node != "lab-1" || app.Cluster.Host != g.lab1Machine(t) {
		t.Errorf("app is recorded on %q, held by %d", app.Cluster.Guest.Node, app.Cluster.Host)
	}
	g.observeOnce(t)
	if app = g.reread(t, app); app.Cluster.Guest.Node != "lab-1" {
		t.Errorf("app is recorded on %q", app.Cluster.Guest.Node)
	}
	if got := g.outsideChanges(t, app.ID); len(got) != 0 {
		t.Errorf("app's outside changes: %q", got)
	}
}

// lab1Machine returns the machine lab-1's member runs on.
func (g *guestFixture) lab1Machine(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := g.db.Superuser.QueryRow(t.Context(), "SELECT id FROM live.machines WHERE member_name = 'lab-1' AND gone_at IS NULL").Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestARunningContainerMovesWithABriefStop(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	cache := g.createGuest(t, proxmox.Container, "cache", "lab-1")
	// The cluster's list names lab-1, and lags behind the move.
	g.observeOnce(t)
	p, err := g.machines.MigrateGuestParametersFor(t.Context(), cache.ID, "lab-2")
	if err != nil {
		t.Fatal(err)
	}
	preview, report := g.previewAndRun(t, MigrateGuestKind, p)
	names := stepNames(preview.Steps)
	if len(names) != 3 ||
		!strings.HasPrefix(names[0], "Shut down the container cache through its cluster to move it to lab-2, asking its operating system") ||
		names[1] != "Move the container cache from lab-1 to lab-2, which the engineer chose, while it is stopped: its disk on local-lvm goes across the cluster's network; if the move fails, cache starts again on lab-1" ||
		names[2] != "Start the container cache through its cluster on lab-2, and wait until its operating system answers" {
		t.Errorf("steps: %q", names)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("moving cache: %+v", report.Steps)
	}
	if moved, _ := g.pc.Guest(102); moved.Node != "lab-2" || moved.State != "running" {
		t.Errorf("cache is %s on %s", moved.State, moved.Node)
	}
	if cache = g.reread(t, cache); cache.Cluster.Guest.Node != "lab-2" {
		t.Errorf("cache is recorded on %q", cache.Cluster.Guest.Node)
	}
}

func TestAFailedMoveLeavesTheGuestRunningWhereItWas(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	app := g.createGuest(t, proxmox.VirtualMachine, "app", "lab-2")
	cache := g.createGuest(t, proxmox.Container, "cache", "lab-1")
	g.observeOnce(t)
	g.pc.Update(func(s *proxmoxtest.State) {
		s.FailTasks = map[string]string{"/nodes/lab-2/qemu/102/migrate": "migration problems", "/nodes/lab-1/lxc/103/migrate": "migration problems"}
	})
	p, err := g.machines.MigrateGuestParametersFor(t.Context(), app.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	_, report := g.previewAndRun(t, MigrateGuestKind, p)
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "migration problems") ||
		!strings.HasSuffix(report.Steps[0].Reason, "; it keeps running on lab-2") {
		t.Errorf("a failed move of app: %s %+v", report.State, report.Steps)
	}
	if guest, _ := g.pc.Guest(102); guest.Node != "lab-2" || guest.State != "running" {
		t.Errorf("app is %s on %s", guest.State, guest.Node)
	}
	p, err = g.machines.MigrateGuestParametersFor(t.Context(), cache.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	_, report = g.previewAndRun(t, MigrateGuestKind, p)
	if report.State != changes.Failed || !strings.HasSuffix(report.Steps[1].Reason, "; it started again on lab-1") {
		t.Errorf("a failed move of cache: %s %+v", report.State, report.Steps)
	}
	if guest, _ := g.pc.Guest(103); guest.Node != "lab-1" || guest.State != "running" {
		t.Errorf("cache is %s on %s", guest.State, guest.Node)
	}
	if cache = g.reread(t, cache); cache.Cluster.Guest.Node != "lab-1" {
		t.Errorf("cache is recorded on %q", cache.Cluster.Guest.Node)
	}
}

func TestAMoveIsRefusedWhereProxmoxRefusesItOrADeviceKeepsTheGuest(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	app := g.createGuest(t, proxmox.VirtualMachine, "app", "lab-2")
	// A second disk on storage lab-1 lacks: the room passes, Proxmox refuses.
	g.pc.Update(func(s *proxmoxtest.State) {
		for i := range s.Guests {
			if s.Guests[i].ID == 102 {
				s.Guests[i].Disks = append(s.Guests[i].Disks, proxmox.Disk{Name: "scsi1", Storage: "fast", Volume: "vm-102-disk-1", Size: 1 << 30})
			}
		}
		s.Storage = append(s.Storage, proxmox.Storage{Name: "fast", Node: "lab-2", Type: "lvmthin", Size: 10 << 30, Content: []string{"images"}})
	})
	g.observeOnce(t)
	rooms, suggested, _, err := g.machines.MigrationRoom(t.Context(), app.ID)
	if err != nil || suggested != "" || len(rooms) != 1 || rooms[0].Why != "it lacks the storage fast" {
		t.Errorf("the room: %+v %q %v", rooms, suggested, err)
	}
	if _, err := g.machines.MigrateGuestParametersFor(t.Context(), app.ID, ""); err == nil || err.Error() != "no other member can hold app: lab-1: it lacks the storage fast" {
		t.Errorf("a move Proxmox refuses: %v", err)
	}
	if _, err := g.machines.MigrateGuestParametersFor(t.Context(), app.ID, "lab-2"); err == nil || err.Error() != "app is on lab-2 already" {
		t.Errorf("a move where it is: %v", err)
	}
	g.pc.Update(func(s *proxmoxtest.State) {
		for i := range s.Guests {
			if s.Guests[i].ID == 102 {
				s.Guests[i].Settings["hostpci0"] = "0000:01:00.0"
			}
		}
	})
	if _, _, _, err := g.machines.MigrationRoom(t.Context(), app.ID); err == nil || err.Error() != "app uses hostpci0, which lab-2 alone has, so it cannot move" {
		t.Errorf("a device of the member's own: %v", err)
	}
}

// TestAGuestsAccountsArePutInPlaceAfterTheRequestThatStartedItEnds runs a
// change as the API does: its steps are planned within the request that
// starts it, and run in the background once that request has ended.
func TestAGuestsAccountsArePutInPlaceAfterTheRequestThatStartedItEnds(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	ada, _ := g.adaAccount(t, true)
	for _, statement := range []string{
		"INSERT INTO accounts.accounts (person_id, username, role, created_at) VALUES ($1, 'ada', 'engineer', now())",
		"INSERT INTO accounts.scopes (person_id, cluster_id, level, given_at) VALUES ($1, $2, 'whole', now())",
	} {
		args := []any{ada.Person}
		if strings.Contains(statement, "cluster_id") {
			args = append(args, g.cluster.ID)
		}
		if _, err := g.db.Superuser.Exec(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	p, err := g.machines.CreateGuestParametersFor(t.Context(), g.grace, g.cluster.ID, g.choice(proxmox.Container, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	preview, err := g.engine.Preview(t.Context(), g.grace, CreateGuestKind, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.ApprovalReasons) > 0 {
		if err := g.engine.Approve(t.Context(), preview.ChangeID, g.grace, "123456", "testing"); err != nil {
			t.Fatal(err)
		}
	}
	request, end := context.WithCancel(t.Context())
	execution, err := g.engine.Begin(request, preview.ChangeID, g.grace)
	if err != nil {
		t.Fatal(err)
	}
	end()
	report, err := execution.Execute(t.Context())
	if err != nil || report.State != changes.Succeeded {
		t.Fatalf("creating cache after its request ended: %v %+v", err, report.Steps)
	}
	if u, ok := g.system("cache").user("ada"); !ok || u.expired {
		t.Errorf("Ada's account on cache: %+v", u)
	}
}
