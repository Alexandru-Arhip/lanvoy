package machines

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

func TestAMachineReadFromAStickIsRemovedAndComesBackFromIt(t *testing.T) {
	f := interfaceFixture(t)
	inv := f.withAssets(t)
	d := &stickDialer{t: t, uuid: "4c4c4544-0042-3510-8051-b4c04f4e3232", mediumSize: 8e9}
	f.sticksFor(t, d)
	k, settings := f.startStick(t, d)
	m, err := f.machines.Machine(t.Context(), k.Machine)
	if err != nil {
		t.Fatal(err)
	}
	a := assetOf(t, inv, m.ID)
	if a.ID == 0 {
		t.Fatal("no asset")
	}

	p, report := f.previewAndRun(t, RemoveKind, RemoveParameters{Machine: m.ID, RequestedBy: f.grace})
	if !p.Access || len(p.ApprovalReasons) == 0 {
		t.Errorf("removing a machine is no access change: %+v", p)
	}
	want := "Remove MX2041 from Lanvoy, keeping its history: unlink its asset MX2041, which stays in the inventory"
	if len(p.Steps) != 1 || p.Steps[0].Name != want {
		t.Errorf("steps: %+v, want %q", p.Steps, want)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("removing: %+v", report.Steps)
	}
	gone, err := f.machines.Machine(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gone.GoneAt.IsZero() || gone.GoneWhy != fmt.Sprintf("removed from Lanvoy by change %d", p.ChangeID) {
		t.Errorf("the machine removed: gone %v, why %q", gone.GoneAt, gone.GoneWhy)
	}
	if list, _ := f.machines.Machines(t.Context()); len(list) != 0 {
		t.Errorf("%d machines listed", len(list))
	}
	if released := assetOf(t, inv, m.ID); released.ID != 0 {
		t.Errorf("the asset still records the machine: %+v", released)
	}
	if kept, err := inv.Asset(t.Context(), a.ID); err != nil || kept.Name != "MX2041" {
		t.Errorf("the asset did not stay in the inventory: %+v, %v", kept, err)
	}
	if _, err := f.engine.Preview(t.Context(), f.grace, RemoveKind, RemoveParameters{Machine: m.ID, RequestedBy: f.grace}); err == nil ||
		!strings.Contains(err.Error(), "MX2041 left the model already") {
		t.Errorf("removing it again: %v", err)
	}

	// Started from the stick again, it comes back, with its history and
	// its asset.
	reaching := func() bool { _, busy := f.machines.stickReaches.Load(k.ID); return busy }
	waitUntil(t, "Lanvoy reached the stick the first time", func() bool { return !reaching() })
	if refusal, err := f.machines.Announce(t.Context(), settings["token"]); err != nil || refusal != "" {
		t.Fatalf("the stick was refused: %q, %v", refusal, err)
	}
	waitUntil(t, "Lanvoy read the machine again", func() bool { return !reaching() })
	back, err := f.machines.Machine(t.Context(), m.ID)
	if err != nil || !back.GoneAt.IsZero() {
		t.Fatalf("the machine started from the stick again: gone %v, %v", back.GoneAt, err)
	}
	if relinked := assetOf(t, inv, m.ID); relinked.ID != a.ID {
		t.Errorf("the asset: %d, before %d", relinked.ID, a.ID)
	}
}

// waitUntil waits until done reports true, as what says it should.
func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not yet after 5 seconds: %s", what)
		}
	}
}

func TestAMachineKnownThroughItsInterfaceIsRemovedWithItsScopesAndAddresses(t *testing.T) {
	f := interfaceFixture(t)
	inv := f.withAssets(t)
	plan := newFakeAddresses()
	f.machines.UseAddresses(plan)
	m := f.connectInterface(t, newInterface(t, "6e1c3a52-7d2f-4b8e-9a01-5c3d2e1f0a9b", "MX2041"))
	f.observe(t)
	if a := assetOf(t, inv, m.ID); a.ID == 0 {
		t.Fatal("no asset")
	}
	// The plan still gives it an address, as an installation that stopped
	// may leave.
	address := netip.MustParseAddr("10.20.0.7")
	if _, err := f.db.Core.Exec(t.Context(), "INSERT INTO facts.subnets (id, network) OVERRIDING SYSTEM VALUE VALUES (1, '10.20.0.0/24')"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Core.Exec(t.Context(), "INSERT INTO facts.assignments (address, subnet, machine_id, interface) VALUES ($1, 1, $2, 'eno1')", address, m.ID); err != nil {
		t.Fatal(err)
	}
	plan.assigned[address] = fmt.Sprintf("%d/eno1", m.ID)

	p, report := f.previewAndRun(t, RemoveKind, RemoveParameters{Machine: m.ID, RequestedBy: f.grace})
	// The preview names Grace by her name and her user name, whatever it is.
	before := fmt.Sprintf("Remove %s from Lanvoy, keeping its history: stop reading its management interface at %s and forget Lanvoy's credentials there, "+
		"leaving Lanvoy's own account on it; remove the whole scope of Grace Example (", m.HostName, m.Management.Address)
	after := "); give 10.20.0.7 back to the plan; unlink its asset MX2041, which stays in the inventory"
	if len(p.Steps) != 1 || !strings.HasPrefix(p.Steps[0].Name, before) || !strings.HasSuffix(p.Steps[0].Name, after) {
		t.Errorf("steps: %+v, want %q…%q", p.Steps, before, after)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("removing: %+v", report.Steps)
	}
	gone, err := f.machines.Machine(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gone.GoneAt.IsZero() || gone.Management != nil {
		t.Errorf("the machine removed: gone %v, interface %+v", gone.GoneAt, gone.Management)
	}
	for table, n := range map[string]int{
		"live.machine_interfaces": f.count(t, "SELECT count(*) FROM live.machine_interfaces WHERE machine_id = $1", m.ID),
		"accounts.scopes":         f.count(t, "SELECT count(*) FROM accounts.scopes WHERE machine_id = $1", m.ID),
	} {
		if n != 0 {
			t.Errorf("%s keeps %d rows of the machine", table, n)
		}
	}
	if !slices.Contains(plan.log, "take back 10.20.0.7") {
		t.Errorf("the plan: %q", plan.log)
	}
	// Lanvoy no longer reads the interface.
	f.observe(t)
	if again, _ := f.machines.Machine(t.Context(), m.ID); again.Management != nil || again.GoneAt.IsZero() {
		t.Errorf("observed again: %+v", again)
	}
}

func TestOnlyAMachineWithoutASystemIsRemoved(t *testing.T) {
	f := newFixture(t)
	f.connect(t, f.debianKey())
	m := f.machineAt(t, f.lab1.address)
	_, err := f.engine.Preview(t.Context(), f.grace, RemoveKind, RemoveParameters{Machine: m.ID, RequestedBy: f.grace})
	if err == nil || !strings.Contains(err.Error(), "lab-1 has an operating system that Lanvoy reaches, and Lanvoy removes only machines it knows without one") {
		t.Errorf("removing a machine with a system: %v", err)
	}
	if _, err := f.engine.Preview(t.Context(), f.grace, RemoveKind, RemoveParameters{Machine: m.ID + 100, RequestedBy: f.grace}); err == nil {
		t.Error("a machine Lanvoy does not know was removed")
	}
}
