package machines

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// publicKey returns a new public key as an authorized_keys line.
func publicKey(t *testing.T, comment string) string {
	t.Helper()
	signer, _ := newSSHKey(t)
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " " + comment
}

// run previews a change Grace asks for, approves it when it needs approval,
// and starts it.
func (f *fixture) run(t *testing.T, kind string, parameters any) changes.Report {
	t.Helper()
	ctx := t.Context()
	p, err := f.engine.Preview(ctx, f.grace, kind, parameters)
	if err != nil {
		t.Fatalf("preview %s: %v", kind, err)
	}
	if len(p.ApprovalReasons) > 0 {
		if err := f.engine.Approve(ctx, p.ChangeID, f.grace, "123456", "the lab"); err != nil {
			t.Fatalf("approve %s: %v", kind, err)
		}
	}
	report, err := f.engine.Start(ctx, p.ChangeID, f.grace)
	if err != nil {
		t.Fatalf("start %s: %v", kind, err)
	}
	return report
}

// adopted connects lab-1, registers one emergency key and adopts lab-1.
func (f *fixture) adopted(t *testing.T) (Machine, string) {
	t.Helper()
	m := f.connected(t)
	key := publicKey(t, "it-safe")
	f.run(t, EmergencyKeysKind, EmergencyKeysParameters{Keys: []string{key}})
	if report := f.run(t, AdoptKind, MachineParameters{Machine: m.ID}); report.State != changes.Succeeded {
		t.Fatalf("adopt: %s %+v", report.State, report.Steps)
	}
	return f.machine(t, m.ID), key
}

func TestRegisteringEmergencyKeysIsAnAccessChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	first, second := publicKey(t, "it-safe"), publicKey(t, "it-backup")

	p, err := f.engine.Preview(ctx, f.grace, EmergencyKeysKind, EmergencyKeysParameters{Keys: []string{first, second}})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if !slices.Contains(p.ApprovalReasons, "it changes access") || !strings.Contains(p.Steps[0].Name, "SHA256:") {
		t.Errorf("the preview gives %q and %q, want an access change naming the keys' fingerprints", p.ApprovalReasons, p.Steps[0].Name)
	}
	f.run(t, EmergencyKeysKind, EmergencyKeysParameters{Keys: []string{first, second}})
	if keys, _ := f.machines.EmergencyKeys(ctx); !slices.Equal(keys, []string{first, second}) {
		t.Errorf("the registered keys are %q, want both", keys)
	}

	// Registering again replaces the keys.
	f.run(t, EmergencyKeysKind, EmergencyKeysParameters{Keys: []string{second}})
	if keys, _ := f.machines.EmergencyKeys(ctx); !slices.Equal(keys, []string{second}) {
		t.Errorf("the registered keys are %q, want only the second", keys)
	}

	for name, keys := range map[string][]string{"none": nil, "not a key": {"ssh-ed25519 nonsense"}} {
		if _, err := f.engine.Preview(ctx, f.grace, EmergencyKeysKind, EmergencyKeysParameters{Keys: keys}); err == nil {
			t.Errorf("%s: the preview succeeded", name)
		}
	}
}

func TestAdoptingAddsTheEmergencyKeysAndNothingElse(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, key := f.adopted(t)

	if m.State != Adopted {
		t.Errorf("the machine is %s, want it adopted", m.State)
	}
	e, ok := f.lab1.user(EmergencyAccount)
	if !ok || !e.sudo || len(e.keys) != 1 || !sameKeys([]string{string(ssh.MarshalAuthorizedKey(e.keys[0]))}, []string{key}) {
		t.Errorf("the emergency account is %+v, present %t; want the company's key with sudo", e, ok)
	}
	if d, _ := f.lab1.user("debian"); len(d.keys) != 1 || !d.sudo {
		t.Error("adopting changed the account the machine was connected with")
	}
}

func TestAdoptingNeedsApprovalAndTheRequirement(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	m := f.connected(t)

	if _, err := f.engine.Preview(ctx, f.grace, AdoptKind, MachineParameters{Machine: m.ID}); err == nil ||
		!strings.Contains(err.Error(), "emergency keys must be registered") {
		t.Errorf("adopting without emergency keys returned %v, want it refused", err)
	}
	f.run(t, EmergencyKeysKind, EmergencyKeysParameters{Keys: []string{publicKey(t, "it-safe")}})

	p, err := f.engine.Preview(ctx, f.grace, AdoptKind, MachineParameters{Machine: m.ID})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if len(p.ApprovalReasons) == 0 {
		t.Error("adopting needs no approval, want it approved, since its steps cannot be undone yet")
	}

	f.lab1.mu.Lock()
	f.lab1.facts.Version = "12"
	f.lab1.mu.Unlock()
	if _, err := f.engine.Preview(ctx, f.grace, AdoptKind, MachineParameters{Machine: m.ID}); err == nil ||
		!strings.Contains(err.Error(), "not in the catalog") {
		t.Errorf("adopting Debian 12 returned %v, want it refused as outside the catalog", err)
	}
}

func TestProxmoxIsOfferedWithItsDebian(t *testing.T) {
	t.Parallel()
	now := date(2026, 11, 26)
	pve := Facts{Distribution: "debian", Version: "13", Products: []Product{
		{Name: "Proxmox VE", Version: "9.0.11"}, {Name: "Proxmox Backup Server", Version: "4.0.15"},
	}}
	r, err := offered(pve, now)
	if err != nil || r.name != "Debian 13 with Proxmox VE 9 and Proxmox Backup Server 4" {
		t.Errorf("Proxmox VE 9 and Proxmox Backup Server 4 on Debian 13: %q, %v", r.name, err)
	}
	old := Facts{Distribution: "debian", Version: "13", Products: []Product{{Name: "Proxmox VE", Version: "8.4.1"}}}
	if _, err := offered(old, now); err == nil || !strings.Contains(err.Error(), "Proxmox VE 8.4.1 is not in the catalog") {
		t.Errorf("Proxmox VE 8 returned %v, want it outside the catalog", err)
	}
	// Proxmox's support ends with Debian 13's, so the product is checked on
	// its own.
	ve := Product{Name: "Proxmox VE", Version: "9.0.11"}
	if _, err := offeredProduct(ve, date(2028, 8, 8)); err != nil {
		t.Errorf("Proxmox VE 9 the day before its support ends: %v", err)
	}
	if _, err := offeredProduct(ve, date(2028, 8, 9)); err == nil || !strings.Contains(err.Error(), "Proxmox VE 9 left the catalog") {
		t.Errorf("Proxmox VE 9 the day its support ends returned %v, want it out of the catalog", err)
	}
}

func TestAVersionLeavesTheCatalogWhenItsSupportEnds(t *testing.T) {
	t.Parallel()
	ubuntu := Facts{Distribution: "ubuntu", Version: "22.04"}
	if _, err := offered(ubuntu, date(2027, 5, 31)); err != nil {
		t.Errorf("Ubuntu 22.04 the day before its support ends: %v", err)
	}
	if _, err := offered(ubuntu, date(2027, 6, 1)); err == nil || !strings.Contains(err.Error(), "left the catalog") {
		t.Errorf("Ubuntu 22.04 the day its support ends returned %v, want it out of the catalog", err)
	}
}

func TestAdoptingAgainRepairsTheEmergencyAccount(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, _ := f.adopted(t)

	f.lab1.mu.Lock()
	f.lab1.users[EmergencyAccount].keys = nil
	f.lab1.mu.Unlock()
	report := f.run(t, AdoptKind, MachineParameters{Machine: m.ID})
	if report.Steps[0].Result != changes.Done {
		t.Errorf("the emergency step %s, want it to put the keys back", report.Steps[0].Result)
	}
	if e, _ := f.lab1.user(EmergencyAccount); len(e.keys) != 1 {
		t.Errorf("the emergency account holds %d keys, want the company's one", len(e.keys))
	}
}

func TestTheTimeZoneChangesWithoutApprovalOnAnAdoptedMachine(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()

	observed := f.connected(t)
	if _, err := f.machines.TimeZoneParameters(ctx, observed.ID, "Europe/Bucharest"); err == nil ||
		!strings.Contains(err.Error(), "adopt it") {
		t.Errorf("changing an observed machine returned %v, want it to be adopted first", err)
	}

	g := newFixture(t)
	m, _ := g.adopted(t)
	params, err := g.machines.TimeZoneParameters(ctx, m.ID, "Europe/Bucharest")
	if err != nil {
		t.Fatalf("parameters: %v", err)
	}
	p, err := g.engine.Preview(ctx, g.grace, TimeZoneKind, params)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if len(p.ApprovalReasons) != 0 || p.Steps[0].Name != "Set the time zone of lab-1 from Etc/UTC to Europe/Bucharest" {
		t.Errorf("the preview needs approval for %q and shows %q, want no approval and the change named", p.ApprovalReasons, p.Steps[0].Name)
	}
	if report, err := g.engine.Start(ctx, p.ChangeID, g.grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("start: %s, %v", report.State, err)
	}
	if g.lab1.facts.TimeZone != "Europe/Bucharest" || g.machine(t, m.ID).TimeZone != "Europe/Bucharest" {
		t.Errorf("the machine has %s and the record %s, want Europe/Bucharest in both", g.lab1.facts.TimeZone, g.machine(t, m.ID).TimeZone)
	}
}

func TestATimeZoneMustExistAndStayAsPreviewed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	m, _ := f.adopted(t)

	for _, zone := range []string{"Mars/Olympus_Mons", "../../etc/passwd", "Europe/Bucharest; reboot"} {
		params := TimeZoneParameters{Machine: m.ID, From: "Etc/UTC", To: zone}
		if _, err := f.engine.Preview(ctx, f.grace, TimeZoneKind, params); err == nil {
			t.Errorf("the zone %q was accepted", zone)
		}
	}

	params, _ := f.machines.TimeZoneParameters(ctx, m.ID, "Europe/Bucharest")
	p, err := f.engine.Preview(ctx, f.grace, TimeZoneKind, params)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	f.lab1.mu.Lock()
	f.lab1.facts.TimeZone = "America/New_York" // Changed by hand.
	f.lab1.mu.Unlock()
	if _, err := f.engine.Start(ctx, p.ChangeID, f.grace); err == nil || !strings.Contains(err.Error(), "now America/New_York") {
		t.Errorf("starting after a change by hand returned %v, want it refused", err)
	}
}

func TestUndoingTheTimeZoneSetsThePreviousOneBack(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	m, _ := f.adopted(t)
	params, _ := f.machines.TimeZoneParameters(ctx, m.ID, "Europe/Bucharest")
	changed := f.run(t, TimeZoneKind, params)

	undo, err := f.engine.Undo(ctx, changed.ChangeID, f.grace)
	if err != nil {
		t.Fatalf("undo: %v", err)
	}
	if undo.Undoes != changed.ChangeID || undo.Steps[0].Name != "Set the time zone of lab-1 from Europe/Bucharest to Etc/UTC" {
		t.Errorf("the undo preview shows %q undoing %d, want the previous zone set back", undo.Steps[0].Name, undo.Undoes)
	}
	if report, err := f.engine.Start(ctx, undo.ChangeID, f.grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("start the undo: %s, %v", report.State, err)
	}
	if f.lab1.facts.TimeZone != "Etc/UTC" {
		t.Errorf("the machine has %s, want Etc/UTC back", f.lab1.facts.TimeZone)
	}

	// Adopting has no reverse yet.
	var adoptID int64
	if err := f.db.Superuser.QueryRow(ctx, "SELECT id FROM history.changes WHERE action = $1", AdoptKind).Scan(&adoptID); err != nil {
		t.Fatalf("find the adopt change: %v", err)
	}
	if _, err := f.engine.Undo(ctx, adoptID, f.grace); !errors.Is(err, changes.ErrCannotUndo) {
		t.Errorf("undoing the adoption returned %v, want ErrCannotUndo", err)
	}
}

func TestAChangeOnAnUnreachableMachineDoesNotStart(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	m, _ := f.adopted(t)
	params, _ := f.machines.TimeZoneParameters(ctx, m.ID, "Europe/Bucharest")
	p, err := f.engine.Preview(ctx, f.grace, TimeZoneKind, params)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}

	// The machine stops answering before the change starts.
	f.lab1.mu.Lock()
	f.lab1.answers = false
	f.lab1.mu.Unlock()
	for range MissedReadsAllowed {
		f.clock.Advance(ReadInterval)
		_ = f.machines.ObserveOnce(ctx)
	}
	f.lab1.mu.Lock()
	f.lab1.answers = true // Even if it answered now, the record says it is unreachable.
	f.lab1.mu.Unlock()

	if _, err := f.engine.Start(ctx, p.ChangeID, f.grace); err == nil || !strings.Contains(err.Error(), "unreachable since") {
		t.Errorf("starting a change on an unreachable machine returned %v, want it refused", err)
	}
	if _, err := f.engine.Preview(ctx, f.grace, TimeZoneKind, params); err == nil || !strings.Contains(err.Error(), "unreachable since") {
		t.Errorf("previewing a change on an unreachable machine returned %v, want it refused", err)
	}
}
