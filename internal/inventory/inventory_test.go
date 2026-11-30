package inventory

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/history"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

type fixture struct {
	db      *recordtest.DB
	s       *Service
	flags   *flags.Service
	grace   int64
	today   time.Time
	changes int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := recordtest.New(t)
	f := &fixture{db: db, s: New(db.Core), flags: flags.New(db.Core), today: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)}
	f.s.UseFlags(f.flags)
	f.s.OnChange(func() { f.changes++ })
	f.s.now = func() time.Time { return f.today.Add(15 * time.Hour) }
	if err := db.Superuser.QueryRow(t.Context(), "INSERT INTO accounts.people (name) VALUES ('Grace Example') RETURNING id").Scan(&f.grace); err != nil {
		t.Fatal(err)
	}
	return f
}

// rack defines a site, a room in it and a rack of 42 units in the room.
func (f *fixture) rack(t *testing.T) (site, room, rack int64) {
	t.Helper()
	var err error
	if site, err = f.s.AddPlace(t.Context(), f.grace, PlaceInput{Name: "Bucharest"}); err != nil {
		t.Fatalf("add the site: %v", err)
	}
	if room, err = f.s.AddPlace(t.Context(), f.grace, PlaceInput{Parent: site, Name: "Room 2"}); err != nil {
		t.Fatalf("add the room: %v", err)
	}
	if rack, err = f.s.AddPlace(t.Context(), f.grace, PlaceInput{Parent: room, Name: "Rack A3", Rack: true}); err != nil {
		t.Fatalf("add the rack: %v", err)
	}
	return site, room, rack
}

func (f *fixture) add(t *testing.T, in AssetInput) int64 {
	t.Helper()
	id, err := f.s.AddAsset(t.Context(), f.grace, in)
	if err != nil {
		t.Fatalf("add %s: %v", in.Name, err)
	}
	return id
}

func (f *fixture) flag(t *testing.T, asset int64) *flags.Flag {
	t.Helper()
	list, err := f.flags.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, fl := range list {
		if fl.Subject == warrantySubject(asset) {
			return &fl
		}
	}
	return nil
}

func (f *fixture) summaries(t *testing.T) string {
	t.Helper()
	entries, err := history.List(t.Context(), f.db.Core, history.Filter{})
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	var out []string
	for _, e := range entries {
		if e.Kind == history.InventoryEdit {
			if e.PersonID != f.grace {
				t.Errorf("%q is recorded for person %d", e.Summary, e.PersonID)
			}
			out = append(out, e.Summary)
		}
	}
	return strings.Join(out, "\n")
}

func TestAdminsDefinePlacesAtAnyDepthWithRacksLast(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	site, room, rack := f.rack(t)
	building, err := f.s.AddPlace(t.Context(), f.grace, PlaceInput{Parent: site, Name: "  Building B  "})
	if err != nil {
		t.Fatalf("add a building: %v", err)
	}
	floor, err := f.s.AddPlace(t.Context(), f.grace, PlaceInput{Parent: building, Name: "Floor 2"})
	if err != nil {
		t.Fatalf("add a floor: %v", err)
	}
	if _, err := f.s.AddPlace(t.Context(), f.grace, PlaceInput{Parent: floor, Name: "Rack B1", Rack: true, Height: 24}); err != nil {
		t.Fatalf("add a short rack: %v", err)
	}
	list, err := f.s.Places(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, p := range list {
		paths = append(paths, p.Path)
		if p.ID == rack && (!p.Rack || p.Height != RackHeight || p.Parent != room) {
			t.Errorf("the rack is %+v, want %d units in the room", p, RackHeight)
		}
	}
	want := "Bucharest|Bucharest / Building B|Bucharest / Building B / Floor 2|Bucharest / Building B / Floor 2 / Rack B1|Bucharest / Room 2|Bucharest / Room 2 / Rack A3"
	if got := strings.Join(paths, "|"); got != want {
		t.Errorf("the places are\n%s\nwant\n%s", got, want)
	}

	for _, c := range []struct {
		name string
		in   PlaceInput
		want string
	}{
		{"no name", PlaceInput{Parent: site, Name: "  "}, "a place's name is needed"},
		{"a name taken in the same place", PlaceInput{Parent: site, Name: "room 2"}, "Bucharest / Room 2 exists already"},
		{"a place in a rack", PlaceInput{Parent: rack, Name: "Shelf"}, "Rack A3 is a rack, which holds no places"},
		{"a place nowhere", PlaceInput{Parent: 9999, Name: "Shelf"}, "the inventory has no place 9999"},
		{"a rack too tall", PlaceInput{Parent: room, Name: "Rack A4", Rack: true, Height: 101}, "a rack has from 1 to 100 units"},
		{"control characters", PlaceInput{Parent: room, Name: "Rack\x07"}, "cannot hold control characters"},
	} {
		if _, err := f.s.AddPlace(t.Context(), f.grace, c.in); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	// The same name is fine in another place.
	if _, err := f.s.AddPlace(t.Context(), f.grace, PlaceInput{Parent: building, Name: "Room 2"}); err != nil {
		t.Errorf("a room 2 in another building: %v", err)
	}

	// A place cannot move within itself, and a place holding places is no
	// rack.
	if err := f.s.EditPlace(t.Context(), f.grace, site, PlaceInput{Parent: floor, Name: "Bucharest"}); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "within itself") {
		t.Errorf("moving the site into its own floor: %v", err)
	}
	if err := f.s.EditPlace(t.Context(), f.grace, room, PlaceInput{Parent: site, Name: "Room 2", Rack: true}); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "holds places") {
		t.Errorf("making the room a rack: %v", err)
	}
	// Moving the rack carries its path.
	if err := f.s.EditPlace(t.Context(), f.grace, rack, PlaceInput{Parent: floor, Name: "Rack B2", Rack: true, Height: 42}); err != nil {
		t.Fatalf("move the rack: %v", err)
	}
	list, _ = f.s.Places(t.Context())
	for _, p := range list {
		if p.ID == rack && p.Path != "Bucharest / Building B / Floor 2 / Rack B2" {
			t.Errorf("the moved rack's path is %q", p.Path)
		}
	}
	// Saved unchanged, it records nothing.
	if err := f.s.EditPlace(t.Context(), f.grace, rack, PlaceInput{Parent: floor, Name: "Rack B2", Rack: true}); err != nil {
		t.Fatalf("save the rack unchanged: %v", err)
	}
	if err := f.s.EditPlace(t.Context(), f.grace, 9999, PlaceInput{Name: "Gone"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("editing no place: %v", err)
	}

	// A place holding places stays; an empty one goes.
	if err := f.s.DeletePlace(t.Context(), f.grace, site); !errors.Is(err, ErrInUse) {
		t.Errorf("deleting the site: %v", err)
	}
	if err := f.s.DeletePlace(t.Context(), f.grace, room); err != nil {
		t.Errorf("deleting the empty room: %v", err)
	}
	if err := f.s.DeletePlace(t.Context(), f.grace, room); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting the room twice: %v", err)
	}

	got := f.summaries(t)
	for _, want := range []string{
		"place Bucharest: none → a place",
		"place Bucharest / Room 2: none → a place in Bucharest",
		"place Bucharest / Room 2 / Rack A3: none → a rack of 42 units in Bucharest / Room 2",
		"place Bucharest / Room 2 / Rack A3: Rack A3, a rack of 42 units in Bucharest / Room 2 → Rack B2, a rack of 42 units in Bucharest / Building B / Floor 2",
		"place Bucharest / Room 2: a place in Bucharest → none",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the history lacks %q in\n%s", want, got)
		}
	}
	if n := strings.Count(got, "\n") + 1; n != 9 {
		t.Errorf("the history holds %d edits of places, want 9:\n%s", n, got)
	}
	if f.changes != 10 {
		t.Errorf("the inventory told of %d edits, want 10", f.changes)
	}
}

func TestAnAssetNeedsANameAndAKindWithItsTagAndSerialNumberUnique(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	laptop := f.add(t, AssetInput{Name: " Grace's laptop ", Kind: "laptop"})
	a, err := f.s.Asset(t.Context(), laptop)
	if err != nil {
		t.Fatal(err)
	}
	if a.Name != "Grace's laptop" || a.State != "in use" || a.Tag != "" || a.SerialNumber != "" || a.Place != 0 || a.Warranty != "" {
		t.Errorf("the laptop is %+v", a)
	}
	f.add(t, AssetInput{Name: "Core switch", Kind: "switch", Tag: "IT-0042", SerialNumber: "FOC1234X0AB", Price: "1299.50", Currency: "eur"})

	for _, c := range []struct {
		name string
		in   AssetInput
		want string
	}{
		{"no name", AssetInput{Kind: "disk"}, "a name is needed"},
		{"no kind", AssetInput{Name: "Spare disk"}, "an asset's kind is server, switch, disk, laptop, other"},
		{"an unknown state", AssetInput{Name: "Spare disk", Kind: "disk", State: "lost"}, "an asset's state is"},
		{"a tag taken, in another case", AssetInput{Name: "Spare disk", Kind: "disk", Tag: "it-0042"}, "the tag it-0042 is Core switch's already"},
		{"a serial number taken, with spaces", AssetInput{Name: "Spare disk", Kind: "disk", SerialNumber: " foc1234x0ab "}, "the serial number foc1234x0ab is Core switch's already"},
		{"a price without a currency", AssetInput{Name: "Spare disk", Kind: "disk", Price: "80"}, "a price goes with its currency"},
		{"a currency without a price", AssetInput{Name: "Spare disk", Kind: "disk", Currency: "EUR"}, "a price goes with its currency"},
		{"a price with three decimals", AssetInput{Name: "Spare disk", Kind: "disk", Price: "80.125", Currency: "EUR"}, "a price is an amount"},
		{"a currency of four letters", AssetInput{Name: "Spare disk", Kind: "disk", Price: "80", Currency: "EURO"}, "three-letter code"},
		{"a name too long", AssetInput{Name: strings.Repeat("x", MaxText+1), Kind: "disk"}, "at most 200 characters"},
		{"notes too long", AssetInput{Name: "Spare disk", Kind: "disk", Notes: strings.Repeat("x", MaxNotes+1)}, "at most 4000 characters"},
		{"notes with a bell", AssetInput{Name: "Spare disk", Kind: "disk", Notes: "Ring\a"}, "a note cannot hold control characters"},
		{"a name of two lines", AssetInput{Name: "Spare\ndisk", Kind: "disk"}, "a name cannot hold control characters"},
	} {
		if _, err := f.s.AddAsset(t.Context(), f.grace, c.in); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	// Notes keep their lines.
	disk := f.add(t, AssetInput{Name: "Spare disk", Kind: "disk", Notes: "Bought with the switch.\n\tKept in the cabinet."})
	if a, _ := f.s.Asset(t.Context(), disk); a.Notes != "Bought with the switch.\n\tKept in the cabinet." {
		t.Errorf("the notes are %q", a.Notes)
	}
	// An asset keeps its own tag and serial number when edited.
	list, _ := f.s.Assets(t.Context(), Filter{Kind: "switch"})
	if len(list) != 1 || list[0].Currency != "EUR" || list[0].Price != "1299.50" {
		t.Fatalf("the switches are %+v", list)
	}
	sw := list[0]
	sw.Notes = "Uplinks on ports 47 and 48."
	if err := f.s.EditAsset(t.Context(), f.grace, sw.ID, sw.AssetInput); err != nil {
		t.Errorf("editing the switch's notes: %v", err)
	}
	if _, err := f.s.Asset(t.Context(), 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("reading no asset: %v", err)
	}
	if err := f.s.EditAsset(t.Context(), f.grace, 9999, AssetInput{Name: "Gone", Kind: "other"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("editing no asset: %v", err)
	}
	if err := f.s.DeleteAsset(t.Context(), f.grace, 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting no asset: %v", err)
	}
}

func TestRackPositionsFitTheirRackAndNeverOverlap(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, room, rack := f.rack(t)
	server := f.add(t, AssetInput{Name: "db-1", Kind: "server", Place: rack, RackUnit: 10, RackUnits: 2})
	// Units 12 and 9 touch db-1's without overlapping.
	f.add(t, AssetInput{Name: "db-2", Kind: "server", Place: rack, RackUnit: 12, RackUnits: 1})
	f.add(t, AssetInput{Name: "patch panel", Kind: "other", Place: rack, RackUnit: 9, RackUnits: 1})
	// Without a position, an asset is anywhere in the rack.
	f.add(t, AssetInput{Name: "PDU", Kind: "other", Place: rack})

	for _, c := range []struct {
		name string
		in   AssetInput
		want string
	}{
		{"overlapping the top", AssetInput{Name: "x", Kind: "server", Place: rack, RackUnit: 11, RackUnits: 1}, "db-1 takes units of Rack A3 within 11 to 11 already"},
		{"covering two", AssetInput{Name: "x", Kind: "server", Place: rack, RackUnit: 8, RackUnits: 6}, "takes units of Rack A3 within 8 to 13 already"},
		{"past the top", AssetInput{Name: "x", Kind: "server", Place: rack, RackUnit: 42, RackUnits: 2}, "units 42 to 43 fall outside"},
		{"past the top by one", AssetInput{Name: "x", Kind: "server", Place: rack, RackUnit: 43, RackUnits: 1}, "units 43 to 43 fall outside Rack A3, of 42 units"},
		{"in a room", AssetInput{Name: "x", Kind: "server", Place: room, RackUnit: 1, RackUnits: 1}, "Room 2 is no rack"},
		{"nowhere", AssetInput{Name: "x", Kind: "server", RackUnit: 1, RackUnits: 1}, "a rack position needs a rack"},
		{"a unit without a height", AssetInput{Name: "x", Kind: "server", Place: rack, RackUnit: 1}, "a rack position is the lowest unit"},
		{"a unit below one", AssetInput{Name: "x", Kind: "server", Place: rack, RackUnit: -1, RackUnits: 1}, "a rack position is the lowest unit"},
		{"in no place", AssetInput{Name: "x", Kind: "server", Place: 9999}, "the inventory has no place 9999"},
	} {
		if _, err := f.s.AddAsset(t.Context(), f.grace, c.in); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	// The top unit fits.
	f.add(t, AssetInput{Name: "top switch", Kind: "switch", Place: rack, RackUnit: 42, RackUnits: 1})
	// An asset moves within its own units.
	a, _ := f.s.Asset(t.Context(), server)
	a.RackUnit = 10
	a.RackUnits = 2
	a.Name = "db-1 renamed"
	if err := f.s.EditAsset(t.Context(), f.grace, server, a.AssetInput); err != nil {
		t.Errorf("editing db-1 in place: %v", err)
	}

	// The rack keeps its height above unit 42, and stays a rack.
	if err := f.s.EditPlace(t.Context(), f.grace, rack, PlaceInput{Parent: room, Name: "Rack A3", Rack: true, Height: 41}); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "up to unit 42, so it keeps at least 42 units") {
		t.Errorf("shrinking the rack: %v", err)
	}
	if err := f.s.EditPlace(t.Context(), f.grace, rack, PlaceInput{Parent: room, Name: "Rack A3"}); !errors.Is(err, ErrInvalid) ||
		!strings.Contains(err.Error(), "so it stays a rack") {
		t.Errorf("making the rack a room: %v", err)
	}
	if err := f.s.EditPlace(t.Context(), f.grace, rack, PlaceInput{Parent: room, Name: "Rack A3", Rack: true, Height: 48}); err != nil {
		t.Errorf("growing the rack: %v", err)
	}
	// It holds assets, so it stays.
	if err := f.s.DeletePlace(t.Context(), f.grace, rack); !errors.Is(err, ErrInUse) || !strings.Contains(err.Error(), "holds 5 assets") {
		t.Errorf("deleting the rack: %v", err)
	}
	shelf, err := f.s.AddPlace(t.Context(), f.grace, PlaceInput{Parent: room, Name: "Shelf"})
	if err != nil {
		t.Fatal(err)
	}
	f.add(t, AssetInput{Name: "spare disk", Kind: "disk", Place: shelf})
	if err := f.s.DeletePlace(t.Context(), f.grace, shelf); !errors.Is(err, ErrInUse) || !strings.Contains(err.Error(), "Bucharest / Room 2 / Shelf holds an asset") {
		t.Errorf("deleting the shelf: %v", err)
	}

	// The list narrows to the room, which holds the rack.
	in, err := f.s.Assets(t.Context(), Filter{Place: room})
	if err != nil || len(in) != 6 || in[0].PlacePath != "Bucharest / Room 2 / Rack A3" {
		t.Errorf("the room's assets: %+v, %v", in, err)
	}
	if out, _ := f.s.Assets(t.Context(), Filter{Place: rack + 1000}); len(out) != 0 {
		t.Errorf("no place's assets: %+v", out)
	}
}

func TestEveryEditOfAnAssetEntersTheHistoryFieldByField(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, _, rack := f.rack(t)
	laptop := f.add(t, AssetInput{Name: "Grace's laptop", Kind: "laptop", Tag: "IT-0100"})
	a, _ := f.s.Asset(t.Context(), laptop)
	in := a.AssetInput
	in.State = "retired"
	in.Owner = "Grace Example"
	in.PurchasedOn = time.Date(2022, 3, 4, 13, 0, 0, 0, time.UTC)
	in.Price, in.Currency = "01450.5", "EUR"
	if err := f.s.EditAsset(t.Context(), f.grace, laptop, in); err != nil {
		t.Fatalf("retire the laptop: %v", err)
	}
	// An edit that changes nothing records nothing.
	if err := f.s.EditAsset(t.Context(), f.grace, laptop, in); err != nil {
		t.Fatalf("save the laptop unchanged: %v", err)
	}
	sw := f.add(t, AssetInput{Name: "Core switch", Kind: "switch"})
	s, _ := f.s.Asset(t.Context(), sw)
	s.Place, s.RackUnit, s.RackUnits = rack, 20, 1
	if err := f.s.EditAsset(t.Context(), f.grace, sw, s.AssetInput); err != nil {
		t.Fatalf("rack the switch: %v", err)
	}
	mistake := f.add(t, AssetInput{Name: "Typo", Kind: "other"})
	if err := f.s.DeleteAsset(t.Context(), f.grace, mistake); err != nil {
		t.Fatalf("delete the mistake: %v", err)
	}

	edits, err := f.s.Edits(t.Context(), laptop)
	if err != nil {
		t.Fatal(err)
	}
	var parts []string
	for _, e := range edits {
		if e.Who != "Grace Example" {
			t.Errorf("an edit by %q", e.Who)
		}
		parts = append(parts, e.Part+": "+e.Before+" → "+e.After)
	}
	want := []string{
		"asset Grace's laptop (IT-0100): price: none → 1450.50 EUR",
		"asset Grace's laptop (IT-0100): purchase date: none → 2022-03-04",
		"asset Grace's laptop (IT-0100): owner: none → Grace Example",
		"asset Grace's laptop (IT-0100): state: in use → retired",
		"asset Grace's laptop (IT-0100): none → laptop, in use",
	}
	if strings.Join(parts, "\n") != strings.Join(want, "\n") {
		t.Errorf("the laptop's edits are\n%s\nwant\n%s", strings.Join(parts, "\n"), strings.Join(want, "\n"))
	}
	got := f.summaries(t)
	for _, w := range []string{
		"asset Core switch: place: none → Bucharest / Room 2 / Rack A3",
		"asset Core switch: rack position: none → units 20 to 20",
		"asset Typo: none → other, in use",
		"asset Typo: other, in use → none",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("the history lacks %q in\n%s", w, got)
		}
	}
	// A deleted asset keeps its edits.
	if edits, _ := f.s.Edits(t.Context(), mistake); len(edits) != 2 {
		t.Errorf("the deleted asset's edits are %+v", edits)
	}
	// Retired assets list on their own.
	if retired, _ := f.s.Assets(t.Context(), Filter{State: "retired"}); len(retired) != 1 || retired[0].ID != laptop {
		t.Errorf("the retired assets are %+v", retired)
	}
}

func TestAWarrantyIsFlaggedSixtyDaysBeforeItEndsAndOnceEnded(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	day := func(n int) time.Time { return f.today.AddDate(0, 0, n) }
	sw := f.add(t, AssetInput{Name: "Core switch", Kind: "switch", Tag: "IT-0042", WarrantyEnds: day(WarrantyNotice)})
	far := f.add(t, AssetInput{Name: "db-1", Kind: "server", WarrantyEnds: day(WarrantyNotice + 1)})
	ended := f.add(t, AssetInput{Name: "old NAS", Kind: "other", WarrantyEnds: day(-1)})
	retired := f.add(t, AssetInput{Name: "old laptop", Kind: "laptop", State: "retired", WarrantyEnds: day(-400)})
	today := f.add(t, AssetInput{Name: "db-2", Kind: "server", WarrantyEnds: day(0)})

	fl := f.flag(t, sw)
	if fl == nil || fl.Level != flags.Attention || fl.Message != "The warranty of Core switch (IT-0042) ends on 2027-01-29." {
		t.Errorf("the switch's flag is %+v", fl)
	}
	if fl := f.flag(t, ended); fl == nil || fl.Message != "The warranty of old NAS ended on 2026-11-29." {
		t.Errorf("the NAS's flag is %+v", fl)
	}
	if fl := f.flag(t, today); fl == nil || !strings.Contains(fl.Message, "ends on 2026-11-30") {
		t.Errorf("db-2's flag, ending today, is %+v", fl)
	}
	for name, id := range map[string]int64{"db-1": far, "the retired laptop": retired} {
		if fl := f.flag(t, id); fl != nil {
			t.Errorf("%s is flagged: %+v", name, fl)
		}
	}
	if a, _ := f.s.Asset(t.Context(), sw); a.Warranty != EndsSoon {
		t.Errorf("the switch's warranty reads %q", a.Warranty)
	}
	if a, _ := f.s.Asset(t.Context(), ended); a.Warranty != Ended {
		t.Errorf("the NAS's warranty reads %q", a.Warranty)
	}

	// The next day, db-1 comes within 60 days, db-2's has ended, and the
	// hourly check flags both.
	f.today = day(1)
	if err := f.s.CheckWarranties(t.Context()); err != nil {
		t.Fatal(err)
	}
	if fl := f.flag(t, far); fl == nil || !strings.Contains(fl.Message, "db-1 ends on") {
		t.Errorf("db-1's flag the next day is %+v", fl)
	}
	if fl := f.flag(t, today); fl == nil || !strings.Contains(fl.Message, "db-2 ended on 2026-11-30") {
		t.Errorf("db-2's flag the next day is %+v", fl)
	}

	// A warranty moved later clears its flag; retiring an asset clears its
	// own; deleting one clears it too.
	a, _ := f.s.Asset(t.Context(), sw)
	a.WarrantyEnds = day(400)
	if err := f.s.EditAsset(t.Context(), f.grace, sw, a.AssetInput); err != nil {
		t.Fatal(err)
	}
	b, _ := f.s.Asset(t.Context(), ended)
	b.State = "retired"
	if err := f.s.EditAsset(t.Context(), f.grace, ended, b.AssetInput); err != nil {
		t.Fatal(err)
	}
	if err := f.s.DeleteAsset(t.Context(), f.grace, today); err != nil {
		t.Fatal(err)
	}
	for name, id := range map[string]int64{"the switch": sw, "the retired NAS": ended, "the deleted db-2": today} {
		if fl := f.flag(t, id); fl != nil {
			t.Errorf("%s is still flagged: %+v", name, fl)
		}
	}
}

func TestARackShrinksOnlyAboveTheAssetsEnteringItMeanwhile(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, room, rack := f.rack(t)
	// An asset enters unit 40, as AddAsset does, and holds its transaction
	// open while the rack is shrunk to 30 units.
	tx, err := f.db.Core.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if err := checkAsset(t.Context(), tx, 0, AssetInput{Name: "db-1", Kind: "server", Place: rack, RackUnit: 40, RackUnits: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "INSERT INTO facts.assets (name, kind, place_id, rack_unit, rack_units) VALUES ('db-1', 'server', $1, 40, 1)", rack); err != nil {
		t.Fatal(err)
	}
	shrunk := make(chan error, 1)
	go func() {
		shrunk <- f.s.EditPlace(t.Context(), f.grace, rack, PlaceInput{Parent: room, Name: "Rack A3", Rack: true, Height: 30})
	}()
	select {
	case err := <-shrunk:
		t.Fatalf("the rack shrank while an asset entered it: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-shrunk; !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "up to unit 40") {
		t.Errorf("shrinking the rack under db-1: %v", err)
	}
}
