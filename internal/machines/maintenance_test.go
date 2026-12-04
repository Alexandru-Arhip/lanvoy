package machines

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox/proxmoxtest"
)

// withThirdMember adds lab-3 to the guest fixture's cluster, connected, with
// the memory, storage and bridge of lab-2.
func (g *guestFixture) withThirdMember(t *testing.T) *pretendMachine {
	t.Helper()
	signer, err := ssh.ParsePrivateKey(g.givenKey)
	if err != nil {
		t.Fatal(err)
	}
	lab3 := newPretendMachine(t, "192.168.150.13", "lab-3", signer.PublicKey())
	lab3.cluster = g.pc
	lab3.facts.Products = []Product{{Name: "Proxmox VE", Version: "9.3.1"}}
	lab3.setUp = g.setUpContainer(t)
	g.dialer.add(lab3)
	g.pc.Update(func(s *proxmoxtest.State) {
		s.Members = append(s.Members, proxmoxtest.Member{Name: "lab-3", Address: lab3.address, Online: true, CPUs: 2, Memory: 4 << 30, Bridges: []string{"vmbr0"}})
		s.Storage = append(s.Storage,
			proxmox.Storage{Name: "local", Node: "lab-3", Type: "dir", Size: 20 << 30, Used: 6 << 30, Content: []string{"iso", "vztmpl", "backup"}},
			proxmox.Storage{Name: "local-lvm", Node: "lab-3", Type: "lvmthin", Size: 100 << 30, Used: 10 << 30, Content: []string{"images", "rootdir"}})
	})
	if report := g.connectAt(t, lab3.address, g.debianKey()); report.State != changes.Succeeded {
		t.Fatalf("connecting lab-3: %+v", report.Steps)
	}
	g.observeOnce(t)
	return lab3
}

// memberMachine returns the machine of the member called name.
func (g *guestFixture) memberMachine(t *testing.T, name string) int64 {
	t.Helper()
	var id int64
	if err := g.db.Superuser.QueryRow(t.Context(), "SELECT id FROM live.machines WHERE member_name = $1 AND gone_at IS NULL", name).Scan(&id); err != nil {
		t.Fatalf("the member %s: %v", name, err)
	}
	return id
}

// maintain previews and runs a member's maintenance.
func (g *guestFixture) maintain(t *testing.T, member string, shutDown bool) (changes.Preview, changes.Report) {
	t.Helper()
	p, err := g.machines.MaintenanceParametersFor(t.Context(), g.cluster.ID, g.memberMachine(t, member), shutDown)
	if err != nil {
		t.Fatalf("the maintenance of %s: %v", member, err)
	}
	return g.previewAndRun(t, MaintainMemberKind, p)
}

// giveBack previews and runs a member's return from maintenance.
func (g *guestFixture) giveBack(t *testing.T, member string, moveBack bool) (changes.Preview, changes.Report) {
	t.Helper()
	p, err := g.machines.ReturnMemberParametersFor(t.Context(), g.cluster.ID, g.memberMachine(t, member), moveBack)
	if err != nil {
		t.Fatalf("the return of %s: %v", member, err)
	}
	return g.previewAndRun(t, ReturnMemberKind, p)
}

// where says where the pretend cluster holds the guest with id, and its
// state.
func (g *guestFixture) where(id int) string {
	guest, _ := g.pc.Guest(id)
	return guest.State + " on " + guest.Node
}

// inMaintenance reports whether the member called name is marked.
func (g *guestFixture) inMaintenance(t *testing.T, name string) bool {
	t.Helper()
	m, err := g.machines.Machine(t.Context(), g.memberMachine(t, name))
	if err != nil {
		t.Fatal(err)
	}
	return !m.Cluster.Maintenance.IsZero()
}

func TestAMemberInMaintenanceSendsItsGuestsAwayAndTakesNoNewOnes(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	g.withThirdMember(t)
	// lab-1 holds db, 2 GiB, and web, as the cluster holds them, and app and
	// cache, which Lanvoy built.
	app := g.createGuest(t, proxmox.VirtualMachine, "app", "lab-1")
	g.createGuest(t, proxmox.Container, "cache", "lab-1")
	g.observeOnce(t)
	before, err := g.machines.readNow(t.Context(), app)
	if err != nil {
		t.Fatal(err)
	}
	preview, report := g.maintain(t, "lab-1", false)
	names := stepNames(preview.Steps)
	want := []string{
		"Move the virtual machine db from lab-1 to lab-2, with the most free memory: 4 GiB not given to running guests, tied with lab-3, first by name, while it runs: its memory and its disk on local-lvm go across the cluster's network; if the move fails, db keeps running on lab-1",
		"Move the virtual machine app from lab-1 to lab-3, with the most free memory: 4 GiB not given to running guests, against 2 GiB on lab-2, while it runs: its memory and its disk on local-lvm go across the cluster's network; if the move fails, app keeps running on lab-1",
		"Shut down the container cache through its cluster to move it to lab-3, asking its operating system, and wait up to 2 seconds until it stops; Lanvoy never stops it by force on its own",
		"Move the container cache from lab-1 to lab-3, with the most free memory: 3584 MiB not given to running guests, against 2 GiB on lab-2, while it is stopped: its disk on local-lvm goes across the cluster's network; if the move fails, cache starts again on lab-1",
		"Start the container cache through its cluster on lab-3, and wait until its operating system answers",
		"Shut down the container web through its cluster to move it to lab-3, asking its operating system, and wait up to 2 seconds until it stops; Lanvoy never stops it by force on its own",
		"Move the container web from lab-1 to lab-3, with the most free memory: 3 GiB not given to running guests, against 2 GiB on lab-2, while it is stopped: its disk on local-lvm goes across the cluster's network; if the move fails, web starts again on lab-1",
		"Start the container web through its cluster on lab-3, and wait until its cluster reports it running",
		"Mark lab-1 as in maintenance, so it takes no new guests",
	}
	if !slices.Equal(names, want) {
		t.Errorf("steps:\n%s\nwant:\n%s", strings.Join(names, "\n"), strings.Join(want, "\n"))
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the maintenance: %+v", report.Steps)
	}
	for id, want := range map[int]string{100: "running on lab-2", 102: "running on lab-3", 103: "running on lab-3", 101: "running on lab-3"} {
		if got := g.where(id); got != want {
			t.Errorf("guest %d is %s, want %s", id, got, want)
		}
	}
	if after, err := g.machines.readNow(t.Context(), app); err != nil || after.BootID != before.BootID {
		t.Errorf("app restarted: %v", err)
	}
	if !g.inMaintenance(t, "lab-1") {
		t.Error("lab-1 is not marked")
	}
	// lab-1 takes no new guest, and its maintenance shows on the cluster.
	rooms, suggested, _, err := g.machines.Room(t.Context(), g.cluster.ID, GuestNeeds{Kind: proxmox.VirtualMachine, Memory: 512 << 20, Disk: 4 << 30, Storage: "local-lvm", Bridge: "vmbr0"})
	if err != nil || suggested != "lab-3" || rooms[2].Member != "lab-1" || rooms[2].Why != "it is in maintenance" {
		t.Errorf("the room: %+v %q %v", rooms, suggested, err)
	}
	c, _ := g.machines.Cluster(t.Context(), g.cluster.ID)
	lab1 := c.Status.Members[slices.IndexFunc(c.Status.Members, func(m MemberStatus) bool { return m.Name == "lab-1" })]
	if lab1.Maintenance == nil || len(lab1.Maintenance.Guests) != 4 || lab1.Maintenance.Guests[0].Name != "app" || lab1.Maintenance.Guests[0].MovedTo != "lab-3" {
		t.Errorf("lab-1's maintenance: %+v", lab1.Maintenance)
	}
	if _, err := g.machines.MaintenanceParametersFor(t.Context(), g.cluster.ID, g.memberMachine(t, "lab-1"), false); err == nil || err.Error() != "lab-1 is in maintenance already" {
		t.Errorf("maintenance again: %v", err)
	}
	g.observeOnce(t)
	if got := g.outsideChanges(t, app.ID); len(got) != 0 {
		t.Errorf("app's outside changes: %q", got)
	}
	if list := g.flagged(t); slices.ContainsFunc(list, func(f flags.Flag) bool { return strings.Contains(f.Message, "maintenance") }) {
		t.Errorf("the flags: %+v", list)
	}
}

func TestMaintenanceTheOtherMembersCannotHoldIsRefusedWithWhy(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	// db asks more memory than lab-2 has free: a running guest needs it all.
	g.pc.Update(func(s *proxmoxtest.State) {
		for i := range s.Guests {
			if s.Guests[i].ID == 100 {
				s.Guests[i].Memory = 5 << 30
			}
		}
	})
	g.observeOnce(t)
	lab1 := g.memberMachine(t, "lab-1")
	if _, err := g.machines.MaintenanceParametersFor(t.Context(), g.cluster.ID, lab1, true); err == nil ||
		err.Error() != "the other members cannot hold every guest of lab-1: db (lab-2: it has 4 GiB not given to running guests, less than the 5 GiB db is given)" {
		t.Errorf("maintenance short of memory: %v", err)
	}
	// With lab-2 in maintenance, no other member is left at all.
	if _, report := g.maintain(t, "lab-2", false); report.State != changes.Succeeded {
		t.Fatalf("lab-2's maintenance: %+v", report.Steps)
	}
	if _, err := g.machines.MaintenanceParametersFor(t.Context(), g.cluster.ID, lab1, true); err == nil ||
		err.Error() != "the other members cannot hold every guest of lab-1: db (lab-2: it is in maintenance); web (lab-2: it is in maintenance)" {
		t.Errorf("maintenance with the other member in maintenance: %v", err)
	}
}

func TestAGuestThatCannotMoveIsListedThenShutDownAndStartedOnReturn(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	g.pc.Update(func(s *proxmoxtest.State) {
		for i := range s.Guests {
			if s.Guests[i].ID == 100 {
				s.Guests[i].Settings = map[string]string{"hostpci0": "0000:01:00.0"}
			}
		}
	})
	g.observeOnce(t)
	lab1 := g.memberMachine(t, "lab-1")
	if _, err := g.machines.MaintenanceParametersFor(t.Context(), g.cluster.ID, lab1, false); err == nil ||
		err.Error() != "lab-1 holds guests that cannot move: db (it uses hostpci0, which lab-1 alone has); choose to shut them down, or cancel" {
		t.Errorf("maintenance with a guest that cannot move: %v", err)
	}
	preview, report := g.maintain(t, "lab-1", true)
	names := stepNames(preview.Steps)
	if len(names) != 5 ||
		names[3] != "Shut down the virtual machine db through its cluster, since it cannot move off lab-1 (it uses hostpci0, which lab-1 alone has), asking its operating system, and wait up to 2 seconds until it stops; Lanvoy never stops it by force on its own" ||
		names[4] != "Mark lab-1 as in maintenance, so it takes no new guests; db stays on it, shut down" {
		t.Errorf("steps: %q", names)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the maintenance: %+v", report.Steps)
	}
	if g.where(100) != "stopped on lab-1" || g.where(101) != "running on lab-2" {
		t.Errorf("db is %s, web %s", g.where(100), g.where(101))
	}
	// Returning starts db again, and moves web back only as chosen.
	preview, report = g.giveBack(t, "lab-1", false)
	if names := stepNames(preview.Steps); len(names) != 2 ||
		names[0] != "Return lab-1 from maintenance, so it takes new guests again; the guests that left stay where they went" ||
		names[1] != "Start the virtual machine db through its cluster, as lab-1's maintenance shut it down, and wait until its cluster reports it running" {
		t.Errorf("steps: %q", names)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the return: %+v", report.Steps)
	}
	if g.where(100) != "running on lab-1" || g.where(101) != "running on lab-2" || g.inMaintenance(t, "lab-1") {
		t.Errorf("db is %s, web %s", g.where(100), g.where(101))
	}
}

func TestReturningMovesTheGuestsBackOnlyWhenChosen(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	g.withThirdMember(t)
	if _, report := g.maintain(t, "lab-1", false); report.State != changes.Succeeded {
		t.Fatalf("the maintenance: %+v", report.Steps)
	}
	// db went to lab-2 and web to lab-3; web moves on to lab-2 by hand.
	if g.where(100) != "running on lab-2" || g.where(101) != "running on lab-3" {
		t.Fatalf("db is %s, web %s", g.where(100), g.where(101))
	}
	g.pc.Update(func(s *proxmoxtest.State) {
		for i := range s.Guests {
			if s.Guests[i].ID == 101 {
				s.Guests[i].Node = "lab-2"
			}
		}
	})
	g.observeOnce(t)
	preview, report := g.giveBack(t, "lab-1", true)
	names := stepNames(preview.Steps)
	if len(names) != 2 ||
		names[0] != "Return lab-1 from maintenance, so it takes new guests again; web stays where it is: it moved to lab-2 since" ||
		names[1] != "Move the virtual machine db from lab-2 to lab-1, back where it was before lab-1's maintenance, while it runs: its memory and its disk on local-lvm go across the cluster's network; if the move fails, db keeps running on lab-2" {
		t.Errorf("steps: %q", names)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the return: %+v", report.Steps)
	}
	if g.where(100) != "running on lab-1" || g.where(101) != "running on lab-2" || g.inMaintenance(t, "lab-1") {
		t.Errorf("db is %s, web %s", g.where(100), g.where(101))
	}
	if n := g.count(t, "SELECT count(*) FROM live.maintenance_guests"); n != 0 {
		t.Errorf("%d guests of a maintenance stay recorded", n)
	}
}

func TestAGuestThatFailsToMoveStopsTheMaintenanceAndLeavesTheMemberUnmarked(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	g.pc.Update(func(s *proxmoxtest.State) {
		s.FailTasks = map[string]string{"/nodes/lab-1/lxc/101/migrate": "migration problems"}
	})
	preview, report := g.maintain(t, "lab-1", false)
	if report.State != changes.Failed || report.Steps[0].Result != changes.Done || !strings.HasSuffix(report.Steps[2].Reason, "; it started again on lab-1") {
		t.Errorf("the maintenance: %s %+v", report.State, report.Steps)
	}
	if g.where(100) != "running on lab-2" || g.where(101) != "running on lab-1" || g.inMaintenance(t, "lab-1") {
		t.Errorf("db is %s, web %s, lab-1 marked: %t", g.where(100), g.where(101), g.inMaintenance(t, "lab-1"))
	}
	// The retry resumes at web's move, which shuts it down again first.
	g.pc.Update(func(s *proxmoxtest.State) { s.FailTasks = nil })
	retried, err := g.engine.Retry(t.Context(), preview.ChangeID, g.grace)
	if err != nil || retried.State != changes.Succeeded {
		t.Fatalf("the retry: %s %v %+v", retried.State, err, retried.Steps)
	}
	if g.where(101) != "running on lab-2" || !g.inMaintenance(t, "lab-1") {
		t.Errorf("web is %s, lab-1 marked: %t", g.where(101), g.inMaintenance(t, "lab-1"))
	}
}

// setGuest changes the pretend guest with id, as Proxmox VE's own interface
// would.
func (g *guestFixture) setGuest(id int, change func(*proxmoxtest.Guest)) {
	g.pc.Update(func(s *proxmoxtest.State) {
		for i := range s.Guests {
			if s.Guests[i].ID == id {
				change(&s.Guests[i])
			}
		}
	})
}

func TestARetriedMaintenanceLeavesTheGuestsThatMovedAlone(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	g.withThirdMember(t)
	// web, now the largest, moves first; db's move fails.
	g.setGuest(101, func(guest *proxmoxtest.Guest) { guest.Memory = 3 << 30 })
	g.pc.Update(func(s *proxmoxtest.State) {
		s.FailTasks = map[string]string{"/nodes/lab-1/qemu/100/migrate": "migration problems"}
	})
	g.observeOnce(t)
	preview, report := g.maintain(t, "lab-1", false)
	if report.State != changes.Failed || g.where(101) != "running on lab-2" || g.where(100) != "running on lab-1" {
		t.Fatalf("the maintenance: %s, web %s, db %s", report.State, g.where(101), g.where(100))
	}
	g.pc.Update(func(s *proxmoxtest.State) { s.FailTasks = nil })
	retried, err := g.engine.Retry(t.Context(), preview.ChangeID, g.grace)
	if err != nil || retried.State != changes.Succeeded {
		t.Fatalf("the retry: %s %v %+v", retried.State, err, retried.Steps)
	}
	shutdowns := 0
	for _, s := range g.pc.Sent() {
		if strings.HasSuffix(s.Path, "/lxc/101/status/shutdown") {
			shutdowns++
		}
	}
	if shutdowns != 1 || g.where(101) != "running on lab-2" || g.where(100) != "running on lab-3" || !g.inMaintenance(t, "lab-1") {
		t.Errorf("web shut down %d times, is %s; db %s", shutdowns, g.where(101), g.where(100))
	}
}

func TestAStoppedGuestMovesAsItIsAfterTheRunningOnes(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	// web, stopped, is larger than db, which runs.
	g.setGuest(101, func(guest *proxmoxtest.Guest) { guest.State, guest.Memory = "stopped", 3<<30 })
	g.observeOnce(t)
	preview, report := g.maintain(t, "lab-1", false)
	names := stepNames(preview.Steps)
	if len(names) != 3 || !strings.HasPrefix(names[0], "Move the virtual machine db from lab-1 to lab-2") ||
		names[1] != "Move the container web from lab-1 to lab-2, with the only member that can hold it: 2 GiB not given to running guests, while it is stopped: its disk on local-lvm goes across the cluster's network; if the move fails, web stays on lab-1" {
		t.Errorf("steps: %q", names)
	}
	if report.State != changes.Succeeded || g.where(101) != "stopped on lab-2" {
		t.Errorf("the maintenance: %s, web %s", report.State, g.where(101))
	}
}

func TestGuestsWhoseStorageOrBridgeIsOnNoOtherMemberCannotMove(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	g.setGuest(100, func(guest *proxmoxtest.Guest) {
		guest.Disks = append(guest.Disks, proxmox.Disk{Name: "scsi1", Storage: "fast", Volume: "vm-100-disk-1", Size: 1 << 30})
	})
	g.setGuest(101, func(guest *proxmoxtest.Guest) {
		guest.Cards = append(guest.Cards, proxmox.Card{Name: "net1", MAC: "bc:24:11:00:00:03", Bridge: "vmbr9"})
	})
	g.pc.Update(func(s *proxmoxtest.State) {
		s.Storage = append(s.Storage, proxmox.Storage{Name: "fast", Node: "lab-1", Type: "lvmthin", Size: 10 << 30, Content: []string{"images"}})
		for i := range s.Members {
			if s.Members[i].Name == "lab-1" {
				s.Members[i].Bridges = append(s.Members[i].Bridges, "vmbr9")
			}
		}
	})
	g.observeOnce(t)
	if _, err := g.machines.MaintenanceParametersFor(t.Context(), g.cluster.ID, g.memberMachine(t, "lab-1"), false); err == nil ||
		err.Error() != "lab-1 holds guests that cannot move: db (its storage fast is on no other member); web (its bridge vmbr9 is on no other member); choose to shut them down, or cancel" {
		t.Errorf("maintenance: %v", err)
	}
}

func TestProxmoxsRefusalKeepsAGuestFromAMember(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	g.withThirdMember(t)
	// db's second disk is on storage lab-2 lacks, so Proxmox VE refuses it
	// lab-2, which Lanvoy's room alone would take, first by name.
	g.setGuest(100, func(guest *proxmoxtest.Guest) {
		guest.Disks = append(guest.Disks, proxmox.Disk{Name: "scsi1", Storage: "fast", Volume: "vm-100-disk-1", Size: 1 << 30})
	})
	g.pc.Update(func(s *proxmoxtest.State) {
		s.Storage = append(s.Storage,
			proxmox.Storage{Name: "fast", Node: "lab-1", Type: "lvmthin", Size: 10 << 30, Content: []string{"images"}},
			proxmox.Storage{Name: "fast", Node: "lab-3", Type: "lvmthin", Size: 10 << 30, Content: []string{"images"}})
	})
	g.observeOnce(t)
	p, err := g.machines.MaintenanceParametersFor(t.Context(), g.cluster.ID, g.memberMachine(t, "lab-1"), false)
	if err != nil || len(p.Guests) != 2 || p.Guests[0].Name != "db" || p.Guests[0].To != "lab-3" ||
		p.Guests[0].Reason != "with the only member that can hold it: 4 GiB not given to running guests" {
		t.Errorf("the plan: %+v %v", p.Guests, err)
	}
}

func TestAMoveWhoseMemberFilledMeanwhileFailsAndTheContainerStartsAgain(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	p, err := g.machines.MaintenanceParametersFor(t.Context(), g.cluster.ID, g.memberMachine(t, "lab-1"), false)
	if err != nil {
		t.Fatal(err)
	}
	// Before it runs, lab-2 loses the memory web needs, which no read of
	// Lanvoy's has seen: the move reads the cluster itself.
	g.pc.Update(func(s *proxmoxtest.State) {
		for i := range s.Members {
			if s.Members[i].Name == "lab-2" {
				s.Members[i].Memory = 2<<30 + 256<<20
			}
		}
	})
	_, report := g.previewAndRun(t, MaintainMemberKind, p)
	if report.State != changes.Failed ||
		report.Steps[2].Reason != "move web to lab-2: lab-2 has 256 MiB not given to running guests now, less than the 512 MiB web is given; it started again on lab-1" {
		t.Errorf("the maintenance: %s %+v", report.State, report.Steps)
	}
	if g.where(101) != "running on lab-1" {
		t.Errorf("web is %s", g.where(101))
	}
}

func TestAMoveReadsTheClusterBeforeItChecksItsMembersRoom(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	p, err := g.machines.MaintenanceParametersFor(t.Context(), g.cluster.ID, g.memberMachine(t, "lab-1"), false)
	if err != nil {
		t.Fatal(err)
	}
	// lab-2 shrinks where no read of Lanvoy's sees it; db's move comes first,
	// with no step before it that reads the cluster.
	g.pc.Update(func(s *proxmoxtest.State) {
		for i := range s.Members {
			if s.Members[i].Name == "lab-2" {
				s.Members[i].Memory = 1536 << 20
			}
		}
	})
	_, report := g.previewAndRun(t, MaintainMemberKind, p)
	if report.State != changes.Failed ||
		report.Steps[0].Reason != "move db to lab-2: lab-2 has 1536 MiB not given to running guests now, less than the 2 GiB db is given; it keeps running on lab-1" {
		t.Errorf("the maintenance: %s %+v", report.State, report.Steps)
	}
	if g.where(100) != "running on lab-1" {
		t.Errorf("db is %s", g.where(100))
	}
}

func TestInAClusterOfOneMaintenanceShowsEveryGuestStopping(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.withCluster(t, false)
	f.connected(t)
	if _, report := f.connectCluster(t, f.lab1.address, nil); report.State != changes.Succeeded {
		t.Fatalf("connecting the cluster: %+v", report.Steps)
	}
	clusters, _ := f.machines.Clusters(t.Context())
	lab1 := f.lab1Machine(t)
	if _, err := f.machines.MaintenanceParametersFor(t.Context(), clusters[0].ID, lab1, false); err == nil ||
		err.Error() != "lab-1 holds guests that cannot move: db (the cluster has no other member); web (the cluster has no other member); choose to shut them down, or cancel" {
		t.Errorf("maintenance of a lone member: %v", err)
	}
	p, err := f.machines.MaintenanceParametersFor(t.Context(), clusters[0].ID, lab1, true)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := f.engine.Preview(t.Context(), f.grace, MaintainMemberKind, p)
	if err != nil {
		t.Fatal(err)
	}
	names := stepNames(preview.Steps)
	if len(names) != 3 ||
		!strings.HasPrefix(names[0], "Shut down the virtual machine db through its cluster, since it cannot move off lab-1 (the cluster has no other member)") ||
		!strings.HasPrefix(names[1], "Shut down the container web through its cluster, since it cannot move off lab-1 (the cluster has no other member)") ||
		names[2] != "Mark lab-1 as in maintenance, so it takes no new guests; db stays on it, shut down; web stays on it, shut down" {
		t.Errorf("steps: %q", names)
	}
}

// lab1Machine returns the machine lab-1's member runs on.
func (f *fixture) lab1Machine(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := f.db.Superuser.QueryRow(t.Context(), "SELECT id FROM live.machines WHERE member_name = 'lab-1' AND gone_at IS NULL").Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAGuestPutOnAMemberInMaintenanceIsFlagged(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	if _, report := g.maintain(t, "lab-2", false); report.State != changes.Succeeded {
		t.Fatalf("the maintenance: %+v", report.Steps)
	}
	g.pc.Update(func(s *proxmoxtest.State) {
		for i := range s.Guests {
			if s.Guests[i].ID == 101 {
				s.Guests[i].Node = "lab-2"
			}
		}
	})
	g.observeOnce(t)
	list := g.flagged(t)
	if !slices.ContainsFunc(list, func(f flags.Flag) bool {
		return f.Message == "lab-2 is in maintenance, yet holds web, which its maintenance did not leave there: move it away, or return lab-2 from maintenance."
	}) {
		t.Errorf("the flags: %+v", list)
	}
	if _, report := g.giveBack(t, "lab-2", false); report.State != changes.Succeeded {
		t.Fatalf("the return: %+v", report.Steps)
	}
	if list := g.flagged(t); slices.ContainsFunc(list, func(f flags.Flag) bool { return strings.Contains(f.Message, "maintenance") }) {
		t.Errorf("the flags: %+v", list)
	}
}

// adoptMembers adopts the members called names, as installing them would
// have built them.
func (g *guestFixture) adoptMembers(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if report := g.run(t, AdoptKind, MachineParameters{Machine: g.memberMachine(t, name)}); report.State != changes.Succeeded {
			t.Fatalf("adopting %s: %+v", name, report.Steps)
		}
	}
}

// withMemberUpdates gives a member's system updates waiting: a kernel among
// them when kernel.
func withMemberUpdates(m *pretendMachine, kernel bool) {
	m.setTo(func(p *pretendMachine) {
		p.versions["nginx"] = "1.26.3-3"
		p.pending = []pretendUpdate{{name: "nginx", to: "1.26.3-3+deb13u1"}}
		if kernel {
			p.pending = append(p.pending, pretendUpdate{name: "proxmox-kernel-6.17.9-1-pve-signed", to: "6.17.9-1"})
		}
	})
}

func TestTheClusterUpdatesOneMemberAtATimeAndStopsAtTheFirstFailure(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	lab3 := g.withThirdMember(t)
	g.adoptMembers(t, "lab-1", "lab-2", "lab-3")
	g.machines.restartPoll = 10 * time.Millisecond
	withMemberUpdates(g.lab1, true)
	withMemberUpdates(g.lab2, false)
	withMemberUpdates(lab3, false)
	g.lab2.setTo(func(p *pretendMachine) { p.failApply = "E: Sub-process /usr/bin/dpkg returned an error code (1)" })
	g.observeOnce(t)
	boot := g.lab1.facts.BootID
	p, err := g.machines.UpdateClusterParametersFor(t.Context(), g.cluster.ID, false)
	if err != nil || len(p.Members) != 3 || p.Members[0].Member != "lab-1" || len(p.Members[0].Guests) != 2 || !p.Members[0].Updates.Kernel {
		t.Fatalf("the parameters: %+v, %v", p, err)
	}
	preview, err := g.engine.Preview(t.Context(), g.grace, UpdateClusterKind, p)
	if err != nil || len(preview.ApprovalReasons) == 0 {
		t.Fatalf("the preview: %+v, %v", preview, err)
	}
	names := stepNames(preview.Steps)
	want := []string{
		"Move the virtual machine db from lab-1 to lab-2, with the most free memory: 4 GiB not given to running guests, tied with lab-3, first by name, while it runs: its memory and its disk on local-lvm go across the cluster's network; if the move fails, db keeps running on lab-1",
		"Shut down the container web through its cluster to move it to lab-3, asking its operating system, and wait up to 2 seconds until it stops; Lanvoy never stops it by force on its own",
		"Move the container web from lab-1 to lab-3, with the most free memory: 4 GiB not given to running guests, against 2 GiB on lab-2, while it is stopped: its disk on local-lvm goes across the cluster's network; if the move fails, web starts again on lab-1",
		"Start the container web through its cluster on lab-3, and wait until its cluster reports it running",
		"Mark lab-1 as in maintenance, so it takes no new guests",
		"Apply 2 updates on lab-1: nginx, proxmox-kernel-6.17.9-1-pve-signed",
		"Restart lab-1 if it needs it, as after a new kernel, and wait until it answers",
		"Wait until the cluster office holds its majority, and lab-1 answers through it with its storage",
		"Return lab-1 from maintenance, so it takes new guests again",
		"Move the virtual machine db from lab-2 to lab-1, back where it was before lab-1's maintenance, while it runs: its memory and its disk on local-lvm go across the cluster's network; if the move fails, db keeps running on lab-2",
		"Shut down the container web through its cluster to move it to lab-1, asking its operating system, and wait up to 2 seconds until it stops; Lanvoy never stops it by force on its own",
		"Move the container web from lab-3 to lab-1, back where it was before lab-1's maintenance, while it is stopped: its disk on local-lvm goes across the cluster's network; if the move fails, web starts again on lab-3",
		"Start the container web through its cluster on lab-1, and wait until its cluster reports it running",
		"Mark lab-2 as in maintenance, so it takes no new guests",
		"Apply 1 update on lab-2: nginx",
		"Restart lab-2 if it needs it, as after a new kernel, and wait until it answers",
	}
	if len(names) < len(want) || !slices.Equal(names[:len(want)], want) {
		t.Errorf("steps:\n%s\nwant first:\n%s", strings.Join(names, "\n"), strings.Join(want, "\n"))
	}
	if err := g.engine.Approve(t.Context(), preview.ChangeID, g.grace, "123456", "the lab"); err != nil {
		t.Fatal(err)
	}
	report, err := g.engine.Start(t.Context(), preview.ChangeID, g.grace)
	if err != nil || report.State != changes.Failed {
		t.Fatalf("the update: %s %v %+v", report.State, err, report.Steps)
	}
	failed := slices.IndexFunc(report.Steps, func(s changes.StepReport) bool { return s.Result == changes.StepFailed })
	if failed < 0 || report.Steps[failed].Name != "Apply 1 update on lab-2: nginx" || !strings.Contains(report.Steps[failed].Reason, "dpkg returned an error code") {
		t.Errorf("the failure: %+v", report.Steps)
	}
	// lab-1 updated, restarted and took its guests back; lab-2 stays out;
	// lab-3 was never touched.
	if g.lab1.versions["proxmox-kernel-6.17.9-1-pve-signed"] != "6.17.9-1" || g.lab1.facts.BootID == boot {
		t.Errorf("lab-1 has %v, restarted %t", g.lab1.versions, g.lab1.facts.BootID != boot)
	}
	if g.where(100) != "running on lab-1" || g.where(101) != "running on lab-1" || g.inMaintenance(t, "lab-1") {
		t.Errorf("db is %s, web %s", g.where(100), g.where(101))
	}
	if !g.inMaintenance(t, "lab-2") || g.inMaintenance(t, "lab-3") || lab3.versions["nginx"] != "1.26.3-3" {
		t.Errorf("lab-2 marked %t, lab-3 marked %t with %v", g.inMaintenance(t, "lab-2"), g.inMaintenance(t, "lab-3"), lab3.versions)
	}
	// While lab-2 is out, the cluster does not update again.
	if _, err := g.machines.UpdateClusterParametersFor(t.Context(), g.cluster.ID, false); err == nil ||
		err.Error() != "lab-2 is in maintenance; return it before updating the cluster, so at most one member is out at a time" {
		t.Errorf("an update with lab-2 out: %v", err)
	}
}

func TestARestartedMemberIsWaitedForUntilItAnswersWithItsStorage(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	g.adoptMembers(t, "lab-1", "lab-2")
	withMemberUpdates(g.lab1, false)
	g.observeOnce(t)
	p, err := g.machines.UpdateClusterParametersFor(t.Context(), g.cluster.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	action, err := (&updateCluster{s: g.machines, p: p}).Steps(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var again *clusterAgainStep
	for _, st := range action {
		if a, ok := st.(*clusterAgainStep); ok && a.member == "lab-1" {
			again = a
		}
	}
	if again == nil || !slices.Equal(again.storage, []string{"local", "local-lvm"}) {
		t.Fatalf("the wait for lab-1: %+v", again)
	}
	// Just started, lab-1 reports its storage empty, as Proxmox VE does.
	sizes := func(size int64) {
		g.pc.Update(func(s *proxmoxtest.State) {
			for i := range s.Storage {
				if s.Storage[i].Node == "lab-1" {
					s.Storage[i].Size = size
				}
			}
		})
	}
	sizes(0)
	if err := again.ready(t.Context()); err == nil || err.Error() != "lab-1 does not report its storage local yet" {
		t.Errorf("lab-1 without its storage: %v", err)
	}
	sizes(100 << 30)
	// Its own API refuses calls a while longer.
	starting := func(on bool) {
		g.pc.Update(func(s *proxmoxtest.State) {
			for i := range s.Members {
				if s.Members[i].Name == "lab-1" {
					s.Members[i].Starting = on
				}
			}
		})
	}
	starting(true)
	if err := again.ready(t.Context()); err == nil || !strings.HasPrefix(err.Error(), "lab-1 does not answer through the cluster yet: ") ||
		!strings.Contains(err.Error(), "Connection refused") {
		t.Errorf("lab-1 whose API refuses calls: %v", err)
	}
	starting(false)
	if err := again.ready(t.Context()); err != nil {
		t.Errorf("lab-1 with its storage: %v", err)
	}
}

func TestInAClusterOfTwoTheUpdateSaysTheOtherMemberHoldsNoMajorityAlone(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	g.adoptMembers(t, "lab-1", "lab-2")
	withMemberUpdates(g.lab2, false)
	g.observeOnce(t)
	p, err := g.machines.UpdateClusterParametersFor(t.Context(), g.cluster.ID, false)
	if err != nil || len(p.Members) != 1 || p.Members[0].Member != "lab-2" {
		t.Fatalf("the parameters: %+v, %v", p, err)
	}
	preview, err := g.engine.Preview(t.Context(), g.grace, UpdateClusterKind, p)
	if err != nil {
		t.Fatal(err)
	}
	names := stepNames(preview.Steps)
	if !slices.Contains(names, "Restart lab-2 if it needs it, as after a new kernel, and wait until it answers; while it restarts, lab-1 alone holds no majority: its guests keep running, but nothing on the cluster changes until lab-2 is back") {
		t.Errorf("steps: %q", names)
	}
}

func TestMaintenanceAndUpdatesHoldTheClusterTheMembersAndTheirGuests(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	kinds := g.machines.Kinds()
	guests := []GuestPlan{{Machine: 7, To: "lab-2"}, {Machine: 8, Stays: "the cluster has no other member"}}
	for kind, c := range map[string]struct {
		params any
		want   []string
	}{
		MaintainMemberKind: {MaintenanceParameters{Cluster: 3, Machine: 5, Member: "lab-1", Guests: guests},
			[]string{clusterTarget(3), machineTarget(5), machineTarget(7), machineTarget(8)}},
		ReturnMemberKind: {ReturnMemberParameters{Cluster: 3, Machine: 5, Member: "lab-1", Guests: []ReturnGuest{{Machine: 7, Back: true, From: "lab-2"}}},
			[]string{clusterTarget(3), machineTarget(5), machineTarget(7)}},
		UpdateClusterKind: {UpdateClusterParameters{Cluster: 3, Members: []MemberUpdatePlan{{Machine: 5, Member: "lab-1", Guests: guests}, {Machine: 6, Member: "lab-2"}}},
			[]string{clusterTarget(3), machineTarget(5), machineTarget(7), machineTarget(8), machineTarget(6)}},
	} {
		raw, _ := json.Marshal(c.params)
		action, err := kinds[kind](raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := action.Targets(); !slices.Equal(got, c.want) {
			t.Errorf("%s holds %q, want %q", kind, got, c.want)
		}
	}
}
