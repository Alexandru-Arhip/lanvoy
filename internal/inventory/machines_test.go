package inventory

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/history"
)

// machine records a machine as the machines package does, with what its
// hardware identity reads; serial is empty where it is a placeholder.
func (f *fixture) machine(t *testing.T, name, maker, model, serial string) int64 {
	t.Helper()
	var id int64
	if err := f.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO live.machines (system_uuid, serial_number, address, state, connected_at, host_name, distribution, version, kernel, time_zone,
		                           maker, model)
		VALUES (gen_random_uuid(), $1, '', 'observed', now(), $2, '', '', '', '', $3, $4) RETURNING id`,
		serial, name, maker, model).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *fixture) keep(t *testing.T, machine int64) Asset {
	t.Helper()
	if err := f.s.KeepMachine(t.Context(), machine); err != nil {
		t.Fatalf("keep machine %d: %v", machine, err)
	}
	id, err := f.s.AssetOf(t.Context(), machine)
	if err != nil || id == 0 {
		t.Fatalf("machine %d's asset: %d, %v", machine, id, err)
	}
	a, err := f.s.Asset(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (f *fixture) disagreement(t *testing.T, asset int64) string {
	t.Helper()
	list, err := f.flags.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, fl := range list {
		if fl.Subject == disagreementSubject(asset) {
			if fl.Level != flags.Attention {
				t.Errorf("the disagreement is flagged %s", fl.Level)
			}
			return fl.Message
		}
	}
	return ""
}

// machineEdits lists the inventory's edits of a machine's asset, by who.
func (f *fixture) machineEdits(t *testing.T, machine int64) string {
	t.Helper()
	entries, err := history.List(t.Context(), f.db.Core, history.Filter{Thing: history.Thing{Kind: history.MachineThing, ID: machine}})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for i := len(entries) - 1; i >= 0; i-- {
		if e := entries[i]; e.Kind == history.InventoryEdit {
			who := "Lanvoy"
			if e.PersonID != 0 {
				who = e.PersonName
			}
			out = append(out, who+": "+e.Summary)
		}
	}
	return strings.Join(out, "\n")
}

func TestAPhysicalMachineTakesTheAssetEnteredWithItsSerialNumberOrGetsItsOwn(t *testing.T) {
	f := newFixture(t)
	entered := f.add(t, AssetInput{Name: "Metal box", Kind: "server", Tag: "IT-7", Model: "Old model", SerialNumber: " 517caf "})
	metal := f.machine(t, "lab-metal", "QEMU", "Standard PC", "517CAF")

	// The asset entered by hand is linked, flagged where it differs.
	a := f.keep(t, metal)
	if a.ID != entered || a.Machine != metal || a.MachineName != "lab-metal" {
		t.Errorf("the asset: %+v", a)
	}
	if got := f.disagreement(t, entered); got != "The asset Metal box (IT-7) disagrees with lab-metal, which reads maker QEMU, not none, and model Standard PC, not Old model." {
		t.Errorf("the disagreement: %q", got)
	}
	a.Maker, a.Model = " qemu", "standard pc"
	if err := f.s.EditAsset(t.Context(), f.grace, entered, a.AssetInput); err != nil {
		t.Fatal(err)
	}
	if got := f.disagreement(t, entered); got != "" {
		t.Errorf("an asset agreeing, ignoring case and spaces, stays flagged: %q", got)
	}

	// A machine no asset names gets its own, once.
	web := f.machine(t, "web-1", "Dell Inc.", "PowerEdge R650", "B51QN12")
	own := f.keep(t, web)
	if own.Name != "web-1" || own.Kind != "server" || own.State != "in use" || own.Maker != "Dell Inc." || own.Model != "PowerEdge R650" ||
		own.SerialNumber != "B51QN12" || own.Machine != web {
		t.Errorf("the asset created: %+v", own)
	}
	if again := f.keep(t, web); again.ID != own.ID {
		t.Errorf("a second asset: %d, after %d", again.ID, own.ID)
	}
	if got := f.disagreement(t, own.ID); got != "" {
		t.Errorf("a new asset is flagged: %q", got)
	}

	// A machine whose serial number is a placeholder, recorded empty, gets
	// an asset without one; a machine with another's serial number too,
	// flagged.
	if blank := f.keep(t, f.machine(t, "blank", "", "", "")); blank.SerialNumber != "" || blank.Machine == 0 {
		t.Errorf("the asset of a machine without a serial number: %+v", blank)
	}
	// What a machine does not read is no disagreement.
	hpe := f.add(t, AssetInput{Name: "Storage", Kind: "server", Maker: "HPE", Model: "DL380 Gen10", SerialNumber: "CZ2049"})
	if f.keep(t, f.machine(t, "storage", "HPE", "", "CZ2049")).ID != hpe || f.disagreement(t, hpe) != "" {
		t.Errorf("a model not read is flagged: %q", f.disagreement(t, hpe))
	}
	twin := f.keep(t, f.machine(t, "twin", "Dell Inc.", "PowerEdge R650", "B51QN12"))
	if twin.SerialNumber != "" || !strings.Contains(f.disagreement(t, twin.ID), "serial number B51QN12, not none") {
		t.Errorf("the twin's asset: %+v, flagged %q", twin, f.disagreement(t, twin.ID))
	}

	// A machine's asset is never deleted; one entered by hand with its
	// serial number is refused, naming it.
	if err := f.s.DeleteAsset(t.Context(), f.grace, own.ID); !errors.Is(err, ErrInUse) || !strings.Contains(err.Error(), "web-1 is the asset of web-1") {
		t.Errorf("deleting a machine's asset: %v", err)
	}
	if _, err := f.s.AddAsset(t.Context(), f.grace, AssetInput{Name: "Copy", Kind: "server", SerialNumber: "b51qn12"}); err == nil ||
		!strings.Contains(err.Error(), "is web-1's already") {
		t.Errorf("an asset with a machine's serial number: %v", err)
	}

	got := f.machineEdits(t, metal) + "\n--\n" + f.machineEdits(t, web)
	want := `Lanvoy: asset Metal box (IT-7): machine: none → lab-metal
Grace Example: asset Metal box (IT-7): maker: none → qemu
Grace Example: asset Metal box (IT-7): model: Old model → standard pc
--
Lanvoy: asset web-1: none → server, in use
Lanvoy: asset web-1: machine: none → web-1`
	if got != want {
		t.Errorf("the history:\n%s\nwant:\n%s", got, want)
	}
	edits, err := f.s.Edits(t.Context(), own.ID)
	if err != nil || len(edits) != 2 || edits[0].Who != "Lanvoy" {
		t.Errorf("the asset's edits: %+v, %v", edits, err)
	}
}

func TestAMachineGoneGetsNoAssetAndOneLeavingLetsItsAssetGo(t *testing.T) {
	f := newFixture(t)
	gone := f.machine(t, "old", "Dell Inc.", "PowerEdge R640", "OLD1")
	if _, err := f.db.Superuser.Exec(t.Context(), "UPDATE live.machines SET gone_at = now() WHERE id = $1", gone); err != nil {
		t.Fatal(err)
	}
	if err := f.s.KeepMachine(t.Context(), gone); err != nil {
		t.Fatal(err)
	}
	if id, err := f.s.AssetOf(t.Context(), gone); id != 0 || err != nil {
		t.Errorf("a machine gone has asset %d, %v", id, err)
	}

	metal := f.machine(t, "lab-metal", "QEMU", "Standard PC", "517CAF")
	a := f.keep(t, metal)
	a.Model = "Other"
	if err := f.s.EditAsset(t.Context(), f.grace, a.ID, a.AssetInput); err != nil {
		t.Fatal(err)
	}
	if f.disagreement(t, a.ID) == "" {
		t.Fatal("no disagreement")
	}
	err := pgx.BeginFunc(t.Context(), f.db.Core, func(tx pgx.Tx) error {
		if state, err := f.s.AssetState(t.Context(), tx, metal); err != nil || state != "in use" {
			t.Errorf("the asset's state: %q, %v", state, err)
		}
		return f.s.ReleaseMachine(t.Context(), tx, metal, f.grace)
	})
	if err != nil {
		t.Fatal(err)
	}
	released, err := f.s.Asset(t.Context(), a.ID)
	if err != nil || released.Machine != 0 || released.MachineName != "" {
		t.Errorf("the asset released: %+v, %v", released, err)
	}
	if got := f.disagreement(t, a.ID); got != "" {
		t.Errorf("an asset without a machine stays flagged: %q", got)
	}
	if got := f.machineEdits(t, metal); !strings.HasSuffix(got, "Grace Example: asset lab-metal: machine: lab-metal → none") {
		t.Errorf("the history: %s", got)
	}
	// Released, the asset may be deleted.
	if err := f.s.DeleteAsset(t.Context(), f.grace, a.ID); err != nil {
		t.Errorf("deleting the asset released: %v", err)
	}
}

func TestAMachinesAssetSpareOrRetiredIsToldToTheMachines(t *testing.T) {
	f := newFixture(t)
	type told struct{ machine, person int64 }
	var heard []told
	f.s.OnOutOfUse(func(_ context.Context, machine, person int64) { heard = append(heard, told{machine, person}) })
	metal := f.machine(t, "lab-metal", "QEMU", "Standard PC", "517CAF")
	a := f.keep(t, metal)
	hand := f.add(t, AssetInput{Name: "Laptop", Kind: "laptop"})
	for _, state := range []string{"in repair", "retired", "retired", "in use", "spare"} {
		a.State = state
		if err := f.s.EditAsset(t.Context(), f.grace, a.ID, a.AssetInput); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.s.EditAsset(t.Context(), f.grace, hand, AssetInput{Name: "Laptop", Kind: "laptop", State: "retired"}); err != nil {
		t.Fatal(err)
	}
	if want := []told{{metal, f.grace}, {metal, f.grace}}; len(heard) != len(want) || heard[0] != want[0] || heard[1] != want[1] {
		t.Errorf("told %+v, want %+v", heard, want)
	}
}
