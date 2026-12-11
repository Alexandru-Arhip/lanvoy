package inventory

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Alexandru-Arhip/lanvoy/internal/notes"
)

// Spreadsheets, as design/features/inventory.md says: assets are exported
// and imported in CSV, with a header row naming the columns. An import is
// shown in full before anything is written: each row as new, as an update,
// unchanged or as a conflict, which is never written.

const (
	// MaxImportRows is the most rows a spreadsheet imports, besides its
	// header.
	MaxImportRows = 5000
	// MaxImportBytes is the largest spreadsheet an import takes.
	MaxImportBytes = 5 << 20
)

// What an import does with a row.
const (
	RowNew       = "new"
	RowUpdate    = "update"
	RowUnchanged = "unchanged"
	RowConflict  = "conflict"
)

// ErrChanged means the inventory changed since the preview: what the
// import does now differs from what was shown, so nothing is written.
var ErrChanged = errors.New("the inventory changed since the preview")

// column is one column of the spreadsheet: how an export writes an asset's
// field, and how an import reads it into an asset's input.
type column struct {
	name string
	out  func(a Asset) string
	in   func(in *AssetInput, cell string, byID map[int64]*Place) error
}

func text(f func(a *AssetInput) *string) func(*AssetInput, string, map[int64]*Place) error {
	return func(in *AssetInput, cell string, _ map[int64]*Place) error {
		*f(in) = cell
		return nil
	}
}

func lower(f func(a *AssetInput) *string) func(*AssetInput, string, map[int64]*Place) error {
	return func(in *AssetInput, cell string, _ map[int64]*Place) error {
		*f(in) = strings.ToLower(strings.TrimSpace(cell))
		return nil
	}
}

func number(what string, f func(a *AssetInput) *int) func(*AssetInput, string, map[int64]*Place) error {
	return func(in *AssetInput, cell string, _ map[int64]*Place) error {
		cell = strings.TrimSpace(cell)
		if cell == "" {
			*f(in) = 0
			return nil
		}
		n, err := strconv.Atoi(cell)
		if err != nil || n < 1 {
			return invalid("%s is a whole number, such as 2, not %s", what, cell)
		}
		*f(in) = n
		return nil
	}
}

func day(what string, f func(a *AssetInput) *time.Time) func(*AssetInput, string, map[int64]*Place) error {
	return func(in *AssetInput, cell string, _ map[int64]*Place) error {
		cell = strings.TrimSpace(cell)
		if cell == "" {
			*f(in) = time.Time{}
			return nil
		}
		t, err := time.Parse(time.DateOnly, cell)
		if err != nil {
			return invalid("a %s is a date such as 2026-03-31, not %s", what, cell)
		}
		*f(in) = t
		return nil
	}
}

func unitText(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func dayText(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.DateOnly)
}

// columns are the spreadsheet's columns, in the order an export writes
// them; the asset's id comes first, before them.
var columns = []column{
	{"tag", func(a Asset) string { return a.Tag }, text(func(a *AssetInput) *string { return &a.Tag })},
	{"name", func(a Asset) string { return a.Name }, text(func(a *AssetInput) *string { return &a.Name })},
	{"kind", func(a Asset) string { return a.Kind }, lower(func(a *AssetInput) *string { return &a.Kind })},
	{"maker", func(a Asset) string { return a.Maker }, text(func(a *AssetInput) *string { return &a.Maker })},
	{"model", func(a Asset) string { return a.Model }, text(func(a *AssetInput) *string { return &a.Model })},
	{"serial number", func(a Asset) string { return a.SerialNumber }, text(func(a *AssetInput) *string { return &a.SerialNumber })},
	{"state", func(a Asset) string { return a.State }, lower(func(a *AssetInput) *string { return &a.State })},
	{"place", func(a Asset) string { return a.PlacePath }, func(in *AssetInput, cell string, byID map[int64]*Place) error {
		var err error
		in.Place, err = findPlace(byID, cell)
		return err
	}},
	{"rack unit", func(a Asset) string { return unitText(a.RackUnit) },
		number("a rack unit", func(a *AssetInput) *int { return &a.RackUnit })},
	{"rack units", func(a Asset) string { return unitText(a.RackUnits) },
		number("how many rack units an asset takes", func(a *AssetInput) *int { return &a.RackUnits })},
	{"owner", func(a Asset) string { return a.Owner }, text(func(a *AssetInput) *string { return &a.Owner })},
	{"supplier", func(a Asset) string { return a.Supplier }, text(func(a *AssetInput) *string { return &a.Supplier })},
	{"purchase date", func(a Asset) string { return dayText(a.PurchasedOn) },
		day("purchase date", func(a *AssetInput) *time.Time { return &a.PurchasedOn })},
	{"price", func(a Asset) string { return a.Price }, text(func(a *AssetInput) *string { return &a.Price })},
	{"currency", func(a Asset) string { return a.Currency }, text(func(a *AssetInput) *string { return &a.Currency })},
	{"order reference", func(a Asset) string { return a.OrderReference }, text(func(a *AssetInput) *string { return &a.OrderReference })},
	{"warranty end", func(a Asset) string { return dayText(a.WarrantyEnds) },
		day("warranty end", func(a *AssetInput) *time.Time { return &a.WarrantyEnds })},
	{"warranty provider", func(a Asset) string { return a.WarrantyProvider }, text(func(a *AssetInput) *string { return &a.WarrantyProvider })},
}

// idColumn names the column holding Lanvoy's own number of an asset, which
// an import takes to update it; a row without one adds an asset.
const idColumn = "id"

// noteColumn names the column holding the asset's note, which the notes keep
// apart from its fields: a changed cell saves its next version.
const noteColumn = "notes"

// Columns names the spreadsheet's columns, in the order an export writes
// them.
func Columns() []string {
	names := []string{idColumn}
	for _, c := range columns {
		names = append(names, c.name)
	}
	return append(names, noteColumn)
}

var loosePattern = regexp.MustCompile(`\s*/\s*`)

// findPlace finds the place a path names, as the inventory shows it,
// ignoring case and the spaces around its slashes; zero for none.
func findPlace(byID map[int64]*Place, path string) (int64, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return 0, nil
	}
	loose := func(s string) string { return strings.ToLower(loosePattern.ReplaceAllString(s, "/")) }
	var exact, near []int64
	for _, p := range byID {
		if strings.EqualFold(p.Path, path) {
			exact = append(exact, p.ID)
		}
		if loose(p.Path) == loose(path) {
			near = append(near, p.ID)
		}
	}
	switch {
	case len(exact) == 1:
		return exact[0], nil
	case len(exact) == 0 && len(near) == 1:
		return near[0], nil
	case len(near) > 1:
		return 0, invalid("%s names more than one place", path)
	}
	return 0, invalid("the inventory has no place %s", path)
}

// formulaStarts are the characters a spreadsheet may read as starting a
// formula, and the apostrophe that keeps one from it.
const formulaStarts = "=+-@\t\r'"

// guarded keeps a spreadsheet from running a cell as a formula, as a
// machine's host name could make one: a cell starting with any of
// formulaStarts gains a leading apostrophe, which unguarded removes.
func guarded(cell string) string {
	if cell != "" && strings.ContainsRune(formulaStarts, rune(cell[0])) {
		return "'" + cell
	}
	return cell
}

func unguarded(cell string) string {
	if len(cell) > 1 && cell[0] == '\'' && strings.ContainsRune(formulaStarts, rune(cell[1])) {
		return cell[1:]
	}
	return cell
}

// exported is the text an export writes: CSV in UTF-8 with a byte order
// mark, so spreadsheets read it as UTF-8, and a header row.
type exported struct {
	buf bytes.Buffer
	w   *csv.Writer
}

func newSpreadsheet() *exported {
	s := &exported{}
	s.buf.WriteString("\ufeff")
	s.w = csv.NewWriter(&s.buf)
	s.w.UseCRLF = true
	_ = s.w.Write(Columns())
	return s
}

func (s *exported) bytes() []byte {
	s.w.Flush()
	return s.buf.Bytes()
}

// Template returns the empty spreadsheet to fill in: its header row alone.
func Template() []byte {
	return newSpreadsheet().bytes()
}

// Export returns the assets f lists as a spreadsheet, which imports back.
func (s *Service) Export(ctx context.Context, f Filter) ([]byte, error) {
	list, err := s.Assets(ctx, f)
	if err != nil {
		return nil, err
	}
	sheet := newSpreadsheet()
	for _, a := range list {
		row := []string{strconv.FormatInt(a.ID, 10)}
		for _, c := range columns {
			row = append(row, guarded(c.out(a)))
		}
		row = append(row, guarded(a.Note))
		if err := sheet.w.Write(row); err != nil {
			return nil, err
		}
	}
	return sheet.bytes(), nil
}

// ImportRow is what an import does with one row of the spreadsheet.
type ImportRow struct {
	// Line is the row's line in the spreadsheet, the header's being 1.
	Line int
	// Status is RowNew, RowUpdate, RowUnchanged or RowConflict.
	Status string
	// Asset is the asset the row updates or leaves unchanged, or, once
	// written, the one it adds.
	Asset int64
	// Name names the asset, with its tag where it has one.
	Name string
	// Changes are the fields the row sets: each one given, for a new asset.
	Changes []Change
	// Reason says why a conflict is not written.
	Reason string
}

// Import is what importing a spreadsheet does, row by row.
type Import struct {
	Rows []ImportRow
	// Fingerprint identifies what the import does, for its confirmation.
	Fingerprint string
	// Written says whether the rows were written.
	Written bool
}

// sheet is a spreadsheet read: its columns, by the position of their
// cells, and its rows.
type sheet struct {
	id      int       // The position of the id column; -1 for none.
	note    int       // The position of the notes column; -1 for none.
	columns []*column // By position; nil at the id and the notes.
	rows    []sheetRow
}

type sheetRow struct {
	line  int
	cells []string
}

// delimiter is the character separating a spreadsheet's cells, as its
// header row shows: a comma, a semicolon, as spreadsheets save CSV where a
// comma is the decimal separator, or a tab.
func delimiter(header string) rune {
	best, most := ',', 0
	for _, r := range []rune{',', ';', '\t'} {
		if n := strings.Count(header, string(r)); n > most {
			best, most = r, n
		}
	}
	return best
}

// readSheet reads a spreadsheet's header row and its rows, leaving out the
// rows whose cells are all empty.
func readSheet(text string) (sheet, error) {
	if len(text) > MaxImportBytes {
		return sheet{}, invalid("a spreadsheet holds at most %d MB", MaxImportBytes>>20)
	}
	if !utf8.ValidString(text) {
		return sheet{}, invalid("the spreadsheet is not in UTF-8; save it as CSV UTF-8")
	}
	text = strings.TrimPrefix(text, "\ufeff")
	header, _, _ := strings.Cut(text, "\n")
	r := csv.NewReader(strings.NewReader(text))
	r.Comma = delimiter(header)
	r.FieldsPerRecord = -1
	names, err := r.Read()
	if errors.Is(err, io.EOF) {
		return sheet{}, invalid("the spreadsheet is empty; its first row names the columns, such as %s", strings.Join(Columns(), ", "))
	}
	if err != nil {
		return sheet{}, invalid("the spreadsheet is not CSV: %v", err)
	}
	sh := sheet{id: -1, note: -1, columns: make([]*column, len(names))}
	seen := map[string]bool{}
	for i, name := range names {
		name = strings.ToLower(strings.TrimSpace(name))
		switch {
		case name == "":
			return sheet{}, invalid("column %d of the header row has no name", i+1)
		case seen[name]:
			return sheet{}, invalid("the header row names the column %s twice", name)
		}
		seen[name] = true
		switch name {
		case idColumn:
			sh.id = i
			continue
		case noteColumn:
			sh.note = i
			continue
		}
		for j := range columns {
			if columns[j].name == name {
				sh.columns[i] = &columns[j]
			}
		}
		if sh.columns[i] == nil {
			return sheet{}, invalid("Lanvoy knows no column %s; the columns are %s", name, strings.Join(Columns(), ", "))
		}
	}
	for {
		cells, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return sheet{}, invalid("the spreadsheet is not CSV: %v", err)
		}
		line, _ := r.FieldPos(0)
		if strings.TrimSpace(strings.Join(cells, "")) == "" {
			continue
		}
		if len(sh.rows) == MaxImportRows {
			return sheet{}, invalid("a spreadsheet holds at most %d rows", MaxImportRows)
		}
		sh.rows = append(sh.rows, sheetRow{line: line, cells: cells})
	}
	return sh, nil
}

// errPreview ends a preview's transaction, writing nothing.
var errPreview = errors.New("a preview writes nothing")

// Import shows what importing a spreadsheet does, row by row, and writes
// nothing. Given the fingerprint of what was shown, it writes every row but
// the conflicts, as long as the import still does exactly that; otherwise
// it writes nothing and returns ErrChanged, with what it does now.
//
// The rows are written in order, each checked as an edit by hand is, so a
// row takes a tag, a serial number or rack units before the rows below it.
// A preview writes them too, and then undoes them, so it shows exactly
// what its confirmation writes.
func (s *Service) Import(ctx context.Context, person int64, spreadsheet, fingerprint string) (Import, error) {
	sh, err := readSheet(spreadsheet)
	if err != nil {
		return Import{}, err
	}
	var result Import
	var written []func() error
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		result, written = Import{}, nil
		// One import at a time, so each one finds the inventory's last edit
		// as the one before it left it: a confirmation sent twice then
		// writes once.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('lanvoy imports'))"); err != nil {
			return err
		}
		var last int64
		if err := tx.QueryRow(ctx, "SELECT coalesce(max(id), 0) FROM history.inventory_edits").Scan(&last); err != nil {
			return err
		}
		byID, err := places(ctx, tx)
		if err != nil {
			return err
		}
		updated := map[int64]int{}
		for _, r := range sh.rows {
			row, after, err := s.importRow(ctx, tx, person, byID, sh, r, updated)
			if err != nil {
				return err
			}
			result.Rows = append(result.Rows, row)
			if after != nil {
				written = append(written, after)
			}
		}
		result.Fingerprint = fingerprintOf(last, result.Rows)
		switch fingerprint {
		case "":
			return errPreview
		case result.Fingerprint:
			return nil
		}
		return ErrChanged
	})
	if err != nil && !errors.Is(err, errPreview) && !errors.Is(err, ErrChanged) {
		return Import{}, err
	}
	if err != nil {
		// Nothing was written, so new rows have no asset yet.
		for i := range result.Rows {
			if result.Rows[i].Status == RowNew {
				result.Rows[i].Asset = 0
			}
		}
		if errors.Is(err, ErrChanged) {
			return result, ErrChanged
		}
		return result, nil
	}
	result.Written = true
	if s.changed != nil && len(written) > 0 {
		s.changed()
	}
	var errs []error
	for _, after := range written {
		errs = append(errs, after())
	}
	return result, errors.Join(errs...)
}

// fingerprintOf identifies what an import does, leaving out the numbers new
// assets would take, and the inventory's last edit before it, so any edit
// since the preview, even one changing none of its rows, refuses its
// confirmation.
func fingerprintOf(last int64, rows []ImportRow) string {
	shown := make([]ImportRow, len(rows))
	for i, r := range rows {
		if r.Status == RowNew {
			r.Asset = 0
		}
		shown[i] = r
	}
	data, _ := json.Marshal(struct {
		Last int64
		Rows []ImportRow
	}{last, shown})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// reason is why the inventory refuses a row, without the words saying it
// refuses.
func reason(err error) string {
	return strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")
}

// importRow writes one row of the spreadsheet, in tx, under a savepoint, so
// a conflict leaves nothing of it; updated holds the line that updated each
// asset so far. It returns what the row does, and what to do once it is
// committed, if anything.
func (s *Service) importRow(ctx context.Context, tx pgx.Tx, person int64, byID map[int64]*Place, sh sheet, r sheetRow,
	updated map[int64]int) (ImportRow, func() error, error) {
	row := ImportRow{Line: r.line, Status: RowConflict, Changes: []Change{}}
	// Empty cells past the header's columns are none.
	for len(r.cells) > len(sh.columns) && strings.TrimSpace(r.cells[len(r.cells)-1]) == "" {
		r.cells = r.cells[:len(r.cells)-1]
	}
	if len(r.cells) != len(sh.columns) {
		row.Reason = fmt.Sprintf("the row has %d cells, and the header row %d", len(r.cells), len(sh.columns))
		return row, nil, nil
	}
	var id int64
	if sh.id >= 0 {
		if cell := strings.TrimSpace(r.cells[sh.id]); cell != "" {
			n, err := strconv.ParseInt(cell, 10, 64)
			if err != nil || n < 1 {
				row.Reason = fmt.Sprintf("an id is Lanvoy's number of an asset, such as 12, not %s", cell)
				return row, nil, nil
			}
			id = n
		}
	}
	if line, ok := updated[id]; ok && id != 0 {
		row.Asset = id
		row.Reason = fmt.Sprintf("line %d updates asset %d already", line, id)
		return row, nil, nil
	}

	sp, err := tx.Begin(ctx)
	if err != nil {
		return row, nil, err
	}
	defer func() { _ = sp.Rollback(ctx) }()
	var old Asset
	if id != 0 {
		row.Asset = id
		if old, err = lockAsset(ctx, sp, id); errors.Is(err, ErrNotFound) {
			row.Reason = fmt.Sprintf("the inventory has no asset %d", id)
			return row, nil, nil
		} else if err != nil {
			return row, nil, err
		}
		row.Name = label(old.AssetInput)
	}
	in := old.AssetInput
	for i, c := range sh.columns {
		if c == nil {
			continue
		}
		if err := c.in(&in, unguarded(r.cells[i]), byID); err != nil {
			row.Reason = reason(err)
			return row, nil, nil
		}
	}
	in = in.normalized()
	if row.Name == "" {
		row.Name = label(in)
	}
	if err := in.check(); err != nil {
		row.Reason = reason(err)
		return row, nil, nil
	}
	note := old.Note
	if sh.note >= 0 {
		note = notes.Normal(unguarded(r.cells[sh.note]))
		if err := notes.Check(note); err != nil {
			row.Reason = err.Error()
			return row, nil, nil
		}
		if found := notes.Findings(note); len(found) > 0 && note != old.Note {
			row.Reason = notes.SecretError{Findings: found}.Error() +
				"; a spreadsheet cannot save it past the warning, which the asset's page can"
			return row, nil, nil
		}
	}
	var noteChange []Change
	if note != old.Note {
		noteChange = []Change{{Field: noteColumn, Before: orNone(old.Note), After: orNone(note)}}
	}

	var after func() error
	var changed []Change
	if id == 0 {
		changed = append(changes(byID, AssetInput{}, in), noteChange...)
		var added int64
		if added, err = insertAsset(ctx, sp, person, in); err == nil {
			row.Asset = added
			after = func() error { return s.flagWarranty(ctx, added, in) }
		}
	} else {
		updated[id] = r.line
		fields := changes(byID, old.AssetInput, in)
		if changed = append(fields, noteChange...); len(changed) == 0 {
			row.Status = RowUnchanged
			return row, nil, sp.Commit(ctx)
		}
		if len(fields) > 0 {
			if err = updateAsset(ctx, sp, person, byID, old, in); err == nil {
				after = func() error { return s.edited(ctx, person, old, in) }
			}
		}
	}
	if err == nil && noteChange != nil {
		_, err = notes.SaveIn(ctx, sp, notes.Save{Thing: fmt.Sprintf("asset:%d", row.Asset), Name: in.Name, Text: note,
			From: old.NoteVersion, Person: person})
	}
	var stale notes.StaleError
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &stale):
		row.Reason = "the asset's note " + stale.Error()
		return row, nil, nil
	case errors.Is(err, ErrInvalid):
		row.Reason = reason(err)
		return row, nil, nil
	case errors.As(err, &pgErr) && pgErr.Code == "23505":
		row.Reason = "the inventory holds it already"
		return row, nil, nil
	case err != nil:
		return row, nil, err
	}
	row.Status, row.Changes = RowUpdate, changed
	if id == 0 {
		row.Status = RowNew
	}
	return row, after, sp.Commit(ctx)
}
