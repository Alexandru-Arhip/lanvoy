package inventory

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// sheetOf writes a spreadsheet: its header row, then its rows.
func sheetOf(header []string, rows ...[]string) string {
	var b strings.Builder
	w := csv.NewWriter(&b)
	_ = w.Write(header)
	_ = w.WriteAll(rows)
	return b.String()
}

// full is a row of every column, holding the cells given by column.
func full(cells map[string]string) []string {
	row := make([]string, len(Columns()))
	for i, name := range Columns() {
		row[i] = cells[name]
	}
	return row
}

func (f *fixture) importSheet(t *testing.T, text, fingerprint string) Import {
	t.Helper()
	got, err := f.s.Import(t.Context(), f.grace, text, fingerprint)
	if err != nil {
		t.Fatalf("the import: %v", err)
	}
	return got
}

// assetCount and editCount say how many assets and inventory edits the
// record holds.
func (f *fixture) assetCount(t *testing.T) int {
	t.Helper()
	list, err := f.s.Assets(t.Context(), Filter{})
	if err != nil {
		t.Fatal(err)
	}
	return len(list)
}

func (f *fixture) editCount(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.db.Superuser.QueryRow(t.Context(), "SELECT count(*) FROM history.inventory_edits").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// shown writes what an import does, one row a line.
func shown(imp Import) string {
	var lines []string
	for _, r := range imp.Rows {
		line := fmt.Sprintf("%d %s %s", r.Line, r.Status, r.Name)
		for _, c := range r.Changes {
			if r.Status == RowNew {
				line += fmt.Sprintf("; %s: %s", c.Field, c.After)
			} else {
				line += fmt.Sprintf("; %s: %s → %s", c.Field, c.Before, c.After)
			}
		}
		if r.Reason != "" {
			line += ": " + r.Reason
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func TestAnImportIsShownInFullAndWritesNothingUntilConfirmed(t *testing.T) {
	f := newFixture(t)
	f.rack(t)
	f.add(t, AssetInput{Name: "Storage", Kind: "server", SerialNumber: "CZ2049"})
	laptop := f.add(t, AssetInput{Name: "Old laptop", Kind: "laptop", Tag: "IT-1"})

	template := string(Template())
	if want := "\ufeffid,tag,name,kind,maker,model,serial number,state,place,rack unit,rack units,owner,supplier,purchase date," +
		"price,currency,order reference,warranty end,warranty provider,notes\r\n"; template != want {
		t.Errorf("the empty spreadsheet: %q", template)
	}
	// The empty spreadsheet filled: three new assets, an update and a
	// serial number another asset holds.
	filled := template + sheetOf(nil,
		full(map[string]string{"tag": "IT-10", "name": "web-2", "kind": "Server", "maker": "Dell Inc.", "model": "PowerEdge R650",
			"serial number": "B51QN13", "place": "bucharest/room 2/rack a3", "rack unit": "10", "rack units": "2",
			"owner": "Infrastructure", "purchase date": "2026-03-31", "price": "4999.5", "currency": "eur", "warranty end": "2026-12-15"}),
		full(map[string]string{"name": "Desk switch", "kind": "switch", "state": "spare", "notes": "Two ports, one \"broken\"\nand loose"}),
		full(map[string]string{"name": "Spare disk", "kind": "disk", "serial number": "WD-1"}),
		full(map[string]string{"id": fmt.Sprint(laptop), "tag": "IT-1", "name": "Old laptop", "kind": "laptop", "state": "retired"}),
		full(map[string]string{"name": "Copy", "kind": "server", "serial number": "cz2049"}),
	)[1:] // Without the header the template has.
	assets, edits, told := f.assetCount(t), f.editCount(t), f.changes

	preview := f.importSheet(t, filled, "")
	want := `2 new web-2 (IT-10); tag: IT-10; name: web-2; kind: server; maker: Dell Inc.; model: PowerEdge R650; serial number: B51QN13; state: in use; place: Bucharest / Room 2 / Rack A3; rack position: units 10 to 11; owner: Infrastructure; purchase date: 2026-03-31; price: 4999.50 EUR; warranty end: 2026-12-15
3 new Desk switch; name: Desk switch; kind: switch; state: spare; notes: Two ports, one "broken"
and loose
5 new Spare disk; name: Spare disk; kind: disk; serial number: WD-1; state: in use
6 update Old laptop (IT-1); state: in use → retired
7 conflict Copy: the serial number cz2049 is Storage's already`
	if got := shown(preview); got != want {
		t.Errorf("the preview:\n%s\nwant:\n%s", got, want)
	}
	if preview.Written || preview.Fingerprint == "" {
		t.Errorf("the preview: written %v, fingerprint %q", preview.Written, preview.Fingerprint)
	}
	for _, r := range preview.Rows {
		if r.Status == RowNew && r.Asset != 0 {
			t.Errorf("line %d shows asset %d before it is written", r.Line, r.Asset)
		}
	}
	if f.assetCount(t) != assets || f.editCount(t) != edits || f.changes != told || f.flag(t, laptop) != nil {
		t.Errorf("the preview wrote: %d assets, %d edits, told %d times", f.assetCount(t), f.editCount(t), f.changes-told)
	}
	if again := f.importSheet(t, filled, ""); again.Fingerprint != preview.Fingerprint {
		t.Errorf("a preview again has another fingerprint")
	}

	// Confirmed, every row but the conflict is written, by the engineer.
	written := f.importSheet(t, filled, preview.Fingerprint)
	if !written.Written || shown(written) != want {
		t.Errorf("the import written (%v):\n%s", written.Written, shown(written))
	}
	if f.assetCount(t) != assets+3 || f.changes != told+1 {
		t.Errorf("after the import: %d assets, told %d times", f.assetCount(t), f.changes-told)
	}
	web, err := f.s.Asset(t.Context(), written.Rows[0].Asset)
	if err != nil || web.PlacePath != "Bucharest / Room 2 / Rack A3" || web.RackUnit != 10 || web.Price != "4999.50" || web.Currency != "EUR" {
		t.Errorf("web-2: %+v, %v", web, err)
	}
	if fl := f.flag(t, web.ID); fl == nil || !strings.Contains(fl.Message, "ends on 2026-12-15") {
		t.Errorf("web-2's warranty is flagged %+v", fl)
	}
	if old, _ := f.s.Asset(t.Context(), laptop); old.State != "retired" {
		t.Errorf("the laptop is %s", old.State)
	}
	for _, c := range []struct {
		asset int64
		part  string
	}{{laptop, "asset Old laptop (IT-1): state"}, {web.ID, "asset web-2 (IT-10)"}} {
		if e, err := f.s.Edits(t.Context(), c.asset); err != nil || len(e) == 0 || e[0].Who != "Grace Example" || e[0].Part != c.part {
			t.Errorf("asset %d's history: %+v, %v", c.asset, e, err)
		}
	}

	// Confirmed twice, it writes once.
	assets, edits = f.assetCount(t), f.editCount(t)
	if got, err := f.s.Import(t.Context(), f.grace, filled, preview.Fingerprint); !errors.Is(err, ErrChanged) ||
		got.Written || got.Rows[1].Status != RowNew || got.Rows[3].Status != RowUnchanged {
		t.Errorf("confirmed twice: %v\n%s", err, shown(got))
	}
	if f.assetCount(t) != assets || f.editCount(t) != edits {
		t.Errorf("confirmed twice, it wrote again")
	}
}

func TestAConfirmationRefusedOnceTheInventoryChangedShowsItAnew(t *testing.T) {
	f := newFixture(t)
	storage := f.add(t, AssetInput{Name: "Storage", Kind: "server"})
	text := sheetOf([]string{"name", "kind", "serial number"}, []string{"web-3", "server", "CZ2050"})
	preview := f.importSheet(t, text, "")

	// Another engineer takes the serial number meanwhile.
	if err := f.s.EditAsset(t.Context(), f.grace, storage, AssetInput{Name: "Storage", Kind: "server", SerialNumber: "cz2050"}); err != nil {
		t.Fatal(err)
	}
	assets := f.assetCount(t)
	now, err := f.s.Import(t.Context(), f.grace, text, preview.Fingerprint)
	if !errors.Is(err, ErrChanged) || now.Written || now.Fingerprint == preview.Fingerprint ||
		shown(now) != "2 conflict web-3: the serial number CZ2050 is Storage's already" {
		t.Errorf("confirmed after a change: %v, %+v", err, now)
	}
	if f.assetCount(t) != assets {
		t.Error("a refused confirmation wrote")
	}
	// What it shows anew is confirmed, writing nothing.
	if got := f.importSheet(t, text, now.Fingerprint); !got.Written || f.assetCount(t) != assets {
		t.Errorf("the new preview confirmed: %+v", got)
	}

	// An edit changing none of its rows refuses a confirmation too, so rows
	// that conflict with nothing are written once, however often they are
	// confirmed.
	desk := sheetOf([]string{"name", "kind"}, []string{"Desk", "other"})
	preview = f.importSheet(t, desk, "")
	if err := f.s.EditAsset(t.Context(), f.grace, storage, AssetInput{Name: "Storage", Kind: "server", Owner: "rack 2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Import(t.Context(), f.grace, desk, preview.Fingerprint); !errors.Is(err, ErrChanged) {
		t.Errorf("confirmed after an edit elsewhere: %v", err)
	}
	preview = f.importSheet(t, desk, "")
	f.importSheet(t, desk, preview.Fingerprint)
	if _, err := f.s.Import(t.Context(), f.grace, desk, preview.Fingerprint); !errors.Is(err, ErrChanged) || f.assetCount(t) != assets+1 {
		t.Errorf("confirmed twice: %v, %d assets added", err, f.assetCount(t)-assets)
	}
}

func TestAConfirmationSentTwiceAtOnceWritesOnce(t *testing.T) {
	f := newFixture(t)
	desk := sheetOf([]string{"name", "kind"}, []string{"Desk", "other"})
	preview := f.importSheet(t, desk, "")
	// The history held until every confirmation waits, so they all reach
	// it together.
	hold, err := f.db.Superuser.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Exec(t.Context(), "LOCK TABLE history.inventory_edits IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 3)
	for range cap(errs) {
		go func() {
			_, err := f.s.Import(context.WithoutCancel(t.Context()), f.grace, desk, preview.Fingerprint)
			errs <- err
		}()
	}
	for waiting := 0; waiting < cap(errs); {
		if err := f.db.Superuser.QueryRow(t.Context(), "SELECT count(*) FROM pg_locks WHERE NOT granted").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := hold.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	var refused int
	for range cap(errs) {
		if err := <-errs; errors.Is(err, ErrChanged) {
			refused++
		} else if err != nil {
			t.Error(err)
		}
	}
	if refused != cap(errs)-1 || f.assetCount(t) != 1 {
		t.Errorf("sent %d times at once: %d refused, %d assets", cap(errs), refused, f.assetCount(t))
	}
}

func TestAnExportOfTheRetiredAssetsImportsBackUnchanged(t *testing.T) {
	f := newFixture(t)
	_, room, rack := f.rack(t)
	retired := []AssetInput{
		{Tag: "IT-7", Name: "=HYPERLINK(\"http://example.com\")", Kind: "server", Maker: "Dell Inc.", Model: "PowerEdge R640",
			SerialNumber: "-B51", State: "retired", Place: rack, RackUnit: 3, RackUnits: 2, Owner: "Ștefan, Infrastructure",
			Supplier: "Example; Supplier", PurchasedOn: time.Date(2019, 5, 2, 0, 0, 0, 0, time.UTC), Price: "12000.00", Currency: "EUR",
			OrderReference: "@PO-1", WarrantyEnds: time.Date(2024, 5, 2, 0, 0, 0, 0, time.UTC), WarrantyProvider: "Dell"},
		{Name: "Old switch", Kind: "switch", State: "retired", Place: room},
	}
	notes := []string{"'quoted' and \"double\"\nsecond line\twith a tab", "+48 ports"}
	for i, in := range retired {
		f.note(t, f.add(t, in), notes[i])
	}
	f.add(t, AssetInput{Name: "In use", Kind: "laptop"})

	export, err := f.s.Export(t.Context(), Filter{State: "retired"})
	if err != nil {
		t.Fatal(err)
	}
	text := string(export)
	lines := strings.Split(strings.TrimSuffix(text, "\r\n"), "\r\n")
	if !strings.HasPrefix(text, "\ufeffid,tag,name,") || len(lines) != 4 || strings.Contains(text, "In use") {
		t.Errorf("the export:\n%s", text)
	}
	// A spreadsheet never runs a cell as a formula.
	for _, cell := range []string{`"'=HYPERLINK(""http://example.com"")"`, ",'-B51,", ",'@PO-1,", ",'+48 ports"} {
		if !strings.Contains(text, cell) {
			t.Errorf("the export lacks %s:\n%s", cell, text)
		}
	}

	assets, edits := f.assetCount(t), f.editCount(t)
	preview := f.importSheet(t, text, "")
	for _, r := range preview.Rows {
		if r.Status != RowUnchanged {
			t.Errorf("line %d imports back as %s: %+v", r.Line, r.Status, r)
		}
	}
	if len(preview.Rows) != 2 {
		t.Errorf("the export imports back %d rows", len(preview.Rows))
	}
	if got := f.importSheet(t, text, preview.Fingerprint); !got.Written || f.assetCount(t) != assets || f.editCount(t) != edits {
		t.Errorf("imported back: written %v, %d assets, %d edits", got.Written, f.assetCount(t)-assets, f.editCount(t)-edits)
	}
	again, err := f.s.Export(t.Context(), Filter{State: "retired"})
	if err != nil || string(again) != text {
		t.Errorf("exported again:\n%s", again)
	}
}

func TestASpreadsheetTakesAnyColumnsInAnyOrder(t *testing.T) {
	f := newFixture(t)
	f.rack(t)
	kept := f.add(t, AssetInput{Name: "Kept", Kind: "server", Owner: "Infrastructure", Maker: "HPE"})
	f.note(t, kept, "old")

	// Semicolons, a byte order mark and a few columns, named in any case.
	got := shown(f.importSheet(t, "\ufeffName; KIND ;Serial number\r\nweb-4;server;S-4\r\n;;\r\n", ""))
	if got != "2 new web-4; name: web-4; kind: server; serial number: S-4; state: in use" {
		t.Errorf("semicolons: %s", got)
	}
	// A column left out keeps its field; an empty cell clears it.
	got = shown(f.importSheet(t, sheetOf([]string{"notes", "id", "owner"}, []string{"new", fmt.Sprint(kept), ""}), ""))
	if got != "2 update Kept; owner: Infrastructure → none; notes: old → new" {
		t.Errorf("columns left out: %s", got)
	}
	// Tabs too, with empty cells past the header's.
	if got := shown(f.importSheet(t, "name\tkind\nweb-5\tserver\t\t\n", "")); got != "2 new web-5; name: web-5; kind: server; state: in use" {
		t.Errorf("tabs: %s", got)
	}

	for _, c := range []struct{ name, text, want string }{
		{"an unknown column", "name,color\nweb,red\n", "Lanvoy knows no column color; the columns are id, tag, name"},
		{"a column twice", "name,Name\nweb,web\n", "the header row names the column name twice"},
		{"a column without a name", "name,,kind\nweb,,server\n", "column 2 of the header row has no name"},
		{"nothing", "", "the spreadsheet is empty"},
		{"another encoding", "name,kind\nM\xfcller,laptop\n", "the spreadsheet is not in UTF-8"},
		{"a quote left open", "name,kind\n\"web,server\n", "the spreadsheet is not CSV"},
		{"too many rows", "name,kind\n" + strings.Repeat("web,server\n", MaxImportRows+1), "a spreadsheet holds at most 5000 rows"},
		{"too many bytes", "name,kind,notes\nweb,server," + strings.Repeat("n", MaxImportBytes) + "\n", "a spreadsheet holds at most 5 MB"},
	} {
		if _, err := f.s.Import(t.Context(), f.grace, c.text, ""); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}

	// Rows apply in order, so the first takes what two rows want.
	header := []string{"id", "name", "kind", "serial number", "place", "rack unit", "rack units", "purchase date"}
	got = shown(f.importSheet(t, sheetOf(header,
		[]string{"", "web-a", "server", "S-1", "Bucharest / Room 2 / Rack A3", "10", "2", ""},
		[]string{"", "web-b", "server", "s-1", "", "", "", ""},
		[]string{"", "web-c", "server", "", "Bucharest / Room 2 / Rack A3", "11", "1", ""},
		[]string{"", "web-d", "server", "", "Mars", "", "", ""},
		[]string{"", "web-e", "server", "", "", "", "", "31.03.2026"},
		[]string{"", "web-f", "server", "", "Bucharest / Room 2 / Rack A3", "two", "1", ""},
		[]string{"999", "web-g", "server", "", "", "", "", ""},
		[]string{"twelve", "web-h", "server", "", "", "", "", ""},
		[]string{fmt.Sprint(kept), "Kept", "server", "", "", "", "", ""},
		[]string{fmt.Sprint(kept), "Kept again", "server", "", "", "", "", ""},
		[]string{"", "web-i", "router", "", "", "", "", ""},
		[]string{"", "", "server", "", "", "", "", ""},
		[]string{"", "web-j", "server"},
	), ""))
	want := `2 new web-a; name: web-a; kind: server; serial number: S-1; state: in use; place: Bucharest / Room 2 / Rack A3; rack position: units 10 to 11
3 conflict web-b: the serial number s-1 is web-a's already
4 conflict web-c: web-a takes units of Rack A3 within 11 to 11 already
5 conflict : the inventory has no place Mars
6 conflict : a purchase date is a date such as 2026-03-31, not 31.03.2026
7 conflict : a rack unit is a whole number, such as 2, not two
8 conflict : the inventory has no asset 999
9 conflict : an id is Lanvoy's number of an asset, such as 12, not twelve
10 unchanged Kept
11 conflict : line 10 updates asset ` + fmt.Sprint(kept) + ` already
12 conflict web-i: an asset's kind is server, switch, disk, laptop, other
13 conflict : a name is needed
14 conflict : the row has 3 cells, and the header row 8`
	if got != want {
		t.Errorf("the rows:\n%s\nwant:\n%s", got, want)
	}
}

func TestAnImportedEditOfAMachinesAssetDoesWhatAnEditByHandDoes(t *testing.T) {
	f := newFixture(t)
	type told struct{ machine, person int64 }
	var heard []told
	f.s.OnOutOfUse(func(_ context.Context, machine, person int64) { heard = append(heard, told{machine, person}) })
	metal := f.machine(t, "lab-metal", "QEMU", "Standard PC", "517CAF")
	a := f.keep(t, metal)

	text := sheetOf([]string{"id", "state", "maker"}, []string{fmt.Sprint(a.ID), "Retired", "Dell Inc."})
	preview := f.importSheet(t, text, "")
	if len(heard) != 0 || f.disagreement(t, a.ID) != "" {
		t.Errorf("a preview told the machines %+v, flagged %q", heard, f.disagreement(t, a.ID))
	}
	f.importSheet(t, text, preview.Fingerprint)
	if len(heard) != 1 || heard[0] != (told{metal, f.grace}) {
		t.Errorf("told %+v", heard)
	}
	if got := f.disagreement(t, a.ID); !strings.Contains(got, "maker QEMU, not Dell Inc.") {
		t.Errorf("the disagreement: %q", got)
	}
	if got := f.machineEdits(t, metal); !strings.HasSuffix(got, "Grace Example: asset lab-metal: state: in use → retired") {
		t.Errorf("the machine's history:\n%s", got)
	}
}

// The notes column saves an asset's note: a changed cell saves its next
// version, as the asset's page does, and leaves the asset's fields alone; a
// cell that looks like it holds a secret is refused, since a spreadsheet
// cannot save it past the warning.
func TestASpreadsheetSavesAnAssetsNote(t *testing.T) {
	f := newFixture(t)
	sw := f.add(t, AssetInput{Name: "Core switch", Kind: "switch"})
	f.note(t, sw, "Uplinks on ports 47 and 48.")
	edits := f.editCount(t)
	text := sheetOf([]string{"id", "notes"}, []string{fmt.Sprint(sw), "Uplinks on ports 47 and 48.\nSpare PSU in the cabinet."})
	preview := f.importSheet(t, text, "")
	if got := shown(preview); got != "2 update Core switch; notes: Uplinks on ports 47 and 48. → Uplinks on ports 47 and 48.\nSpare PSU in the cabinet." {
		t.Errorf("the preview: %s", got)
	}
	if got := f.importSheet(t, text, preview.Fingerprint); !got.Written || f.editCount(t) != edits {
		t.Errorf("written %v, %d inventory edits", got.Written, f.editCount(t)-edits)
	}
	if a, _ := f.s.Asset(t.Context(), sw); a.Note != "Uplinks on ports 47 and 48.\nSpare PSU in the cabinet." || a.NoteVersion != 2 {
		t.Errorf("the note: %q, version %d", a.Note, a.NoteVersion)
	}
	secret := sheetOf([]string{"id", "notes"}, []string{fmt.Sprint(sw), "Console password=Summer2026"})
	if got := shown(f.importSheet(t, secret, "")); !strings.Contains(got, "2 conflict Core switch") ||
		!strings.Contains(got, "line 1: a value given to “password”; a spreadsheet cannot save it past the warning") {
		t.Errorf("a secret: %s", got)
	}
}
