package machines

import (
	"slices"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/history"
)

// outsideChanges lists the machine's outside changes as "fact: before → after".
func (f *fixture) outsideChanges(t *testing.T, id int64) []string {
	t.Helper()
	rows, err := f.db.Superuser.Query(t.Context(), `
		SELECT fact || ': ' || before || ' → ' || after || CASE WHEN made_by IS NULL THEN '' ELSE ' by someone' END
		FROM history.outside_changes WHERE machine_id = $1 ORDER BY id`, id)
	if err != nil {
		t.Fatalf("read the outside changes: %v", err)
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

func TestATimeZoneChangedByHandIsAnOutsideChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.connected(t)

	f.lab1.mu.Lock()
	f.lab1.facts.TimeZone = "America/New_York"
	f.lab1.mu.Unlock()
	f.observeOnce(t)
	f.observeOnce(t) // Seen once, recorded once.

	if got, want := f.outsideChanges(t, m.ID), []string{"time zone: Etc/UTC → America/New_York"}; !slices.Equal(got, want) {
		t.Errorf("the outside changes are %q, want %q", got, want)
	}
	if got := f.machine(t, m.ID).TimeZone; got != "America/New_York" {
		t.Errorf("the record holds %s, want what the machine shows", got)
	}

	entries, err := history.List(t.Context(), f.db.Core, history.Filter{Thing: history.Thing{Kind: history.MachineThing, ID: m.ID}})
	if err != nil {
		t.Fatalf("list the history: %v", err)
	}
	if e := entries[0]; e.Kind != history.OutsideChange || e.Who() != "outside Lanvoy" {
		t.Errorf("the machine's latest entry is a %s by %s, want an outside change from outside Lanvoy", e.Kind, e.Who())
	}
}

func TestAProductUpdatedByHandIsAnOutsideChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	runs := func(products ...Product) {
		f.lab1.mu.Lock()
		f.lab1.facts.Products = products
		f.lab1.mu.Unlock()
	}
	runs(Product{Name: "Proxmox VE", Version: "9.0.10"})
	m := f.connected(t)
	runs(Product{Name: "Proxmox VE", Version: "9.0.11"})
	f.observeOnce(t)
	runs()
	f.observeOnce(t)

	if got, want := f.outsideChanges(t, m.ID), []string{
		"products: Proxmox VE 9.0.10 → Proxmox VE 9.0.11",
		"products: Proxmox VE 9.0.11 → none",
	}; !slices.Equal(got, want) {
		t.Errorf("the outside changes are %q, want %q", got, want)
	}
	if got := f.machine(t, m.ID).Products; len(got) != 0 {
		t.Errorf("the machine runs %+v, want no products", got)
	}
}

func TestLanvoysOwnChangeIsNoOutsideChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m, _ := f.adopted(t)
	params, err := f.machines.TimeZoneParameters(t.Context(), m.ID, "Europe/Bucharest")
	if err != nil {
		t.Fatalf("parameters: %v", err)
	}
	f.run(t, TimeZoneKind, params)
	f.observeOnce(t)

	if got := f.outsideChanges(t, m.ID); len(got) != 0 {
		t.Errorf("Lanvoy's own change left the outside changes %q, want none", got)
	}
}

func TestARestartIsAnOutsideChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.connected(t)
	started := f.lab1.facts.StartedAt

	f.lab1.mu.Lock()
	f.lab1.facts.BootID = newHandle()
	f.lab1.facts.StartedAt = started.Add(time.Hour)
	f.lab1.mu.Unlock()
	f.observeOnce(t)

	want := []string{"restart: started " + started.Format(time.RFC3339) + " → started " + started.Add(time.Hour).Format(time.RFC3339)}
	if got := f.outsideChanges(t, m.ID); !slices.Equal(got, want) {
		t.Errorf("the outside changes are %q, want %q", got, want)
	}

	// A start time moved by a clock correction, with the same boot ID, is
	// no restart.
	f.lab1.mu.Lock()
	f.lab1.facts.StartedAt = f.lab1.facts.StartedAt.Add(2 * time.Second)
	f.lab1.mu.Unlock()
	f.observeOnce(t)
	if got := f.outsideChanges(t, m.ID); len(got) != 1 {
		t.Errorf("the outside changes are %q, want the clock correction ignored", got)
	}
}

func TestWhatDiffersDuringALanvoyChangeIsItsDoing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	m := f.connected(t)

	// A change holds the machine, as while it runs.
	var changeID int64
	if err := f.db.Core.QueryRow(ctx, `
		INSERT INTO history.changes (requested_by, action, parameters, targets, access)
		VALUES ($1, 'set-time-zone', '{}', $2, false) RETURNING id`, f.grace, []string{machineTarget(m.ID)}).Scan(&changeID); err != nil {
		t.Fatalf("record a change: %v", err)
	}
	if _, err := f.db.Core.Exec(ctx,
		"INSERT INTO history.change_runs (change_id, attempt, started_by) VALUES ($1, 1, $2)", changeID, f.grace); err != nil {
		t.Fatalf("record a run: %v", err)
	}
	if _, err := f.db.Core.Exec(ctx,
		"INSERT INTO engine.locks (target, change_id, attempt) VALUES ($1, $2, 1)", machineTarget(m.ID), changeID); err != nil {
		t.Fatalf("hold the machine: %v", err)
	}
	f.lab1.mu.Lock()
	f.lab1.facts.TimeZone = "Europe/Bucharest"
	f.lab1.mu.Unlock()
	f.observeOnce(t)
	if got := f.outsideChanges(t, m.ID); len(got) != 0 {
		t.Errorf("a difference while a change held the machine became %q, want none", got)
	}
	if got := f.machine(t, m.ID).TimeZone; got != "Europe/Bucharest" {
		t.Errorf("the record holds %s, want the reading kept", got)
	}

	// Once the change lets go, a change by hand is outside again.
	if _, err := f.db.Core.Exec(ctx, "DELETE FROM engine.locks"); err != nil {
		t.Fatalf("release the machine: %v", err)
	}
	f.lab1.mu.Lock()
	f.lab1.facts.TimeZone = "America/New_York"
	f.lab1.mu.Unlock()
	f.observeOnce(t)
	if got := f.outsideChanges(t, m.ID); len(got) != 1 {
		t.Errorf("the outside changes are %q, want the change by hand", got)
	}
}

func TestTheConnectChangeBelongsToItsMachine(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	report := f.connect(t, f.debianKey())
	m, err := f.machines.machineAt(t.Context(), f.lab1.address)
	if err != nil {
		t.Fatalf("find the machine: %v", err)
	}

	entries, err := history.List(t.Context(), f.db.Core, history.Filter{Thing: history.Thing{Kind: history.MachineThing, ID: m.ID}})
	if err != nil {
		t.Fatalf("list the history: %v", err)
	}
	var found bool
	for _, e := range entries {
		if e.Kind == history.AccessChange && e.ChangeID == report.ChangeID {
			found = true
		}
	}
	if !found {
		t.Errorf("the machine's history lists %d entries without the change that connected it", len(entries))
	}
}

func TestAnOutsideChangeDuringATerminalSessionNamesIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.connected(t)
	var session int64
	if err := f.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO history.terminal_sessions (person_id, machine_id) VALUES ($1, $2) RETURNING id`, f.grace, m.ID).Scan(&session); err != nil {
		t.Fatalf("open a session: %v", err)
	}
	f.lab1.mu.Lock()
	f.lab1.facts.TimeZone = "America/New_York"
	f.lab1.mu.Unlock()
	f.observeOnce(t)
	var during *int64
	if err := f.db.Superuser.QueryRow(t.Context(), "SELECT during_session FROM history.outside_changes WHERE machine_id = $1", m.ID).Scan(&during); err != nil {
		t.Fatalf("read the outside change: %v", err)
	}
	if during == nil || *during != session {
		t.Errorf("the outside change was made during session %v, want %d", during, session)
	}
}
