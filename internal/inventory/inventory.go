// Package inventory keeps the company's inventory, as
// design/features/inventory.md describes: the places the admins define, a
// tree of sites, rooms and racks at any depth, and the assets engineers
// enter. Both are entered facts: they change directly, with no change to
// preview, and every edit enters the history.
package inventory

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

const (
	// MaxText is the longest name, reference or other line an entry takes.
	MaxText = 200
	// MaxNotes is the longest an asset's notes are.
	MaxNotes = 4000
	// MaxRackHeight is the tallest rack, in units.
	MaxRackHeight = 100
	// RackHeight is a rack's height when none is given.
	RackHeight = 42
	// WarrantyNotice is how many days before its end a warranty is flagged.
	WarrantyNotice = 60
)

var (
	// ErrInvalid means the inventory refuses what was asked, as the error
	// says.
	ErrInvalid = errors.New("the inventory refuses it")
	// ErrInUse means the place still holds places or assets, or the asset
	// records a machine.
	ErrInUse = errors.New("it is in use")
	// ErrNotFound means the inventory has no such entry.
	ErrNotFound = errors.New("the inventory has no such entry")
)

// The kinds of assets, and the states they are in.
var (
	Kinds  = []string{"server", "switch", "disk", "laptop", "other"}
	States = []string{"in use", "spare", "in repair", "retired"}
)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func checkText(what, text string, limit int, required bool) error {
	return checkLines(what, text, limit, required, false)
}

// checkLines checks a text an engineer enters; with lines, it may hold
// line breaks and tabs, as notes do.
func checkLines(what, text string, limit int, required, lines bool) error {
	control := func(r rune) bool { return unicode.IsControl(r) && (!lines || r != '\n' && r != '\t') }
	switch {
	case required && strings.TrimSpace(text) == "":
		return invalid("a %s is needed", what)
	case utf8.RuneCountInString(text) > limit:
		return invalid("a %s has at most %d characters", what, limit)
	case strings.ContainsFunc(text, control):
		return invalid("a %s cannot hold control characters", what)
	}
	return nil
}

// Service keeps the inventory in the record.
type Service struct {
	db      *pgxpool.Pool
	flags   *flags.Service
	changed func()
	now     func() time.Time
	// outOfUse is told when a machine's asset becomes spare or retired;
	// nil until set.
	outOfUse func(ctx context.Context, machine, person int64)
}

// New returns a Service that keeps the inventory in db, connected as the
// core's role.
func New(db *pgxpool.Pool) *Service {
	return &Service{db: db, now: time.Now}
}

// UseFlags has the service flag warranties that end. Set it before the
// service is used.
func (s *Service) UseFlags(fl *flags.Service) {
	s.flags = fl
}

// OnChange has the service call f after each edit, for live state. Set it
// before the service is used.
func (s *Service) OnChange(f func()) {
	s.changed = f
}

// edit runs f in a transaction, then tells who follows the inventory.
func (s *Service) edit(ctx context.Context, f func(tx pgx.Tx) error) error {
	if err := pgx.BeginFunc(ctx, s.db, f); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return invalid("the inventory holds it already")
		}
		return err
	}
	if s.changed != nil {
		s.changed()
	}
	return nil
}

func nullID(id int64) *int64 {
	if id == 0 {
		return nil
	}
	return &id
}

// record writes one edit of a place to the history, in tx.
func record(ctx context.Context, tx pgx.Tx, person, place int64, part, before, after string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO history.inventory_edits (person_id, place_id, part, before, after) VALUES ($1, $2, $3, $4, $5)`,
		person, place, part, before, after)
	return err
}

// recordAsset writes one edit of an asset to the history, in tx: by person,
// or by Lanvoy itself for zero, naming the machine the asset records, if
// any.
func recordAsset(ctx context.Context, tx pgx.Tx, person, asset, machine int64, part, before, after string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO history.inventory_edits (person_id, asset_id, machine_id, part, before, after) VALUES ($1, $2, $3, $4, $5, $6)`,
		nullID(person), asset, nullID(machine), part, before, after)
	return err
}

// Place is a site, a room or any other place the admins define, or a rack,
// which holds no places and has a height in units.
type Place struct {
	ID     int64
	Parent int64 // Zero at the top.
	Name   string
	Rack   bool
	Height int // A rack's, in units; zero for other places.
	// Path names the place within the places it is in, outermost first.
	Path string
}

// PlaceInput is what an admin enters of a place.
type PlaceInput struct {
	Parent int64
	Name   string
	Rack   bool
	Height int // A rack's; RackHeight when zero.
}

func (in PlaceInput) normalized() PlaceInput {
	in.Name = strings.TrimSpace(in.Name)
	if in.Rack && in.Height == 0 {
		in.Height = RackHeight
	}
	if !in.Rack {
		in.Height = 0
	}
	return in
}

func (in PlaceInput) check() error {
	if err := checkText("place's name", in.Name, MaxText, true); err != nil {
		return err
	}
	if in.Rack && (in.Height < 1 || in.Height > MaxRackHeight) {
		return invalid("a rack has from 1 to %d units", MaxRackHeight)
	}
	return nil
}

const pathSeparator = " / "

// places reads every place, with its path.
func places(ctx context.Context, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) (map[int64]*Place, error) {
	rows, err := db.Query(ctx, "SELECT id, coalesce(parent_id, 0), name, rack, coalesce(height, 0) FROM facts.places")
	if err != nil {
		return nil, fmt.Errorf("read the places: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*Place, error) {
		var p Place
		err := row.Scan(&p.ID, &p.Parent, &p.Name, &p.Rack, &p.Height)
		return &p, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the places: %w", err)
	}
	byID := map[int64]*Place{}
	for _, p := range list {
		byID[p.ID] = p
	}
	for _, p := range list {
		names := []string{p.Name}
		for at, seen := byID[p.Parent], 0; at != nil && seen < len(list); at, seen = byID[at.Parent], seen+1 {
			names = append([]string{at.Name}, names...)
		}
		p.Path = strings.Join(names, pathSeparator)
	}
	return byID, nil
}

// Places returns every place, in the order of their paths.
func (s *Service) Places(ctx context.Context) ([]Place, error) {
	byID, err := places(ctx, s.db)
	if err != nil {
		return nil, err
	}
	list := make([]Place, 0, len(byID))
	for _, p := range byID {
		list = append(list, *p)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
	return list, nil
}

func describePlace(in PlaceInput, within string) string {
	text := "a place"
	if in.Rack {
		text = fmt.Sprintf("a rack of %d units", in.Height)
	}
	if within != "" {
		text += " in " + within
	}
	return text
}

// lockPlaces locks the places for an edit, and reads them. With id, it
// also locks that place's row, which an asset entering it locks too, so
// the assets it holds stay as read until the edit ends.
func lockPlaces(ctx context.Context, tx pgx.Tx, id int64) (map[int64]*Place, error) {
	if _, err := tx.Exec(ctx, "LOCK TABLE facts.places IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return nil, err
	}
	if id != 0 {
		if _, err := tx.Exec(ctx, "SELECT FROM facts.places WHERE id = $1 FOR UPDATE", id); err != nil {
			return nil, err
		}
	}
	return places(ctx, tx)
}

// checkParent checks that a place may go in parent: a place the inventory
// has, no rack, and, for a place moving, none of its own.
func checkParent(byID map[int64]*Place, id, parent int64) (string, error) {
	if parent == 0 {
		return "", nil
	}
	p, ok := byID[parent]
	if !ok {
		return "", invalid("the inventory has no place %d", parent)
	}
	if p.Rack {
		return "", invalid("%s is a rack, which holds no places", p.Path)
	}
	if within(byID, parent, id) {
		return "", invalid("a place cannot go within itself")
	}
	return p.Path, nil
}

// AddPlace adds a place, and returns its id.
func (s *Service) AddPlace(ctx context.Context, person int64, in PlaceInput) (int64, error) {
	in = in.normalized()
	if err := in.check(); err != nil {
		return 0, err
	}
	var id int64
	err := s.edit(ctx, func(tx pgx.Tx) error {
		byID, err := lockPlaces(ctx, tx, 0)
		if err != nil {
			return err
		}
		within, err := checkParent(byID, 0, in.Parent)
		if err != nil {
			return err
		}
		if err := uniqueName(byID, 0, in); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO facts.places (parent_id, name, rack, height) VALUES (nullif($1, 0), $2, $3, nullif($4, 0)) RETURNING id`,
			in.Parent, in.Name, in.Rack, in.Height).Scan(&id); err != nil {
			return err
		}
		return record(ctx, tx, person, id, "place "+joinPath(within, in.Name), "none", describePlace(in, within))
	})
	return id, err
}

func joinPath(within, name string) string {
	if within == "" {
		return name
	}
	return within + pathSeparator + name
}

// uniqueName checks that no other place in the same place has the name.
func uniqueName(byID map[int64]*Place, id int64, in PlaceInput) error {
	for _, p := range byID {
		if p.ID != id && p.Parent == in.Parent && strings.EqualFold(p.Name, in.Name) {
			return invalid("%s exists already", p.Path)
		}
	}
	return nil
}

// EditPlace renames a place, moves it, or changes what it is: a rack
// holding no places, whose height covers the units its assets take.
func (s *Service) EditPlace(ctx context.Context, person, id int64, in PlaceInput) error {
	in = in.normalized()
	if err := in.check(); err != nil {
		return err
	}
	return s.edit(ctx, func(tx pgx.Tx) error {
		byID, err := lockPlaces(ctx, tx, id)
		if err != nil {
			return err
		}
		old, ok := byID[id]
		if !ok {
			return ErrNotFound
		}
		within, err := checkParent(byID, id, in.Parent)
		if err != nil {
			return err
		}
		if err := uniqueName(byID, id, in); err != nil {
			return err
		}
		if in.Rack {
			for _, p := range byID {
				if p.Parent == id {
					return invalid("%s holds places, so it cannot be a rack", old.Path)
				}
			}
		}
		var top int
		if err := tx.QueryRow(ctx, "SELECT coalesce(max(rack_unit + rack_units - 1), 0) FROM facts.assets WHERE place_id = $1",
			id).Scan(&top); err != nil {
			return err
		}
		switch {
		case top > 0 && !in.Rack:
			return invalid("assets take units of %s, so it stays a rack", old.Path)
		case top > in.Height && in.Rack:
			return invalid("assets take %s up to unit %d, so it keeps at least %d units", old.Path, top, top)
		}
		if _, err := tx.Exec(ctx, "UPDATE facts.places SET parent_id = nullif($2, 0), name = $3, rack = $4, height = nullif($5, 0) WHERE id = $1",
			id, in.Parent, in.Name, in.Rack, in.Height); err != nil {
			return err
		}
		oldWithin := ""
		if p := byID[old.Parent]; p != nil {
			oldWithin = p.Path
		}
		before := PlaceInput{Parent: old.Parent, Name: old.Name, Rack: old.Rack, Height: old.Height}
		if before == in {
			return nil
		}
		return record(ctx, tx, person, id, "place "+old.Path,
			old.Name+", "+describePlace(before, oldWithin), in.Name+", "+describePlace(in, within))
	})
}

// DeletePlace deletes a place that holds no places and no assets.
func (s *Service) DeletePlace(ctx context.Context, person, id int64) error {
	return s.edit(ctx, func(tx pgx.Tx) error {
		byID, err := lockPlaces(ctx, tx, id)
		if err != nil {
			return err
		}
		old, ok := byID[id]
		if !ok {
			return ErrNotFound
		}
		var held int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM facts.assets WHERE place_id = $1", id).Scan(&held); err != nil {
			return err
		}
		for _, p := range byID {
			if p.Parent == id {
				return fmt.Errorf("%w: %s holds %s", ErrInUse, old.Path, p.Name)
			}
		}
		switch {
		case held == 1:
			return fmt.Errorf("%w: %s holds an asset", ErrInUse, old.Path)
		case held > 1:
			return fmt.Errorf("%w: %s holds %d assets", ErrInUse, old.Path, held)
		}
		if _, err := tx.Exec(ctx, "DELETE FROM facts.places WHERE id = $1", id); err != nil {
			return err
		}
		within := ""
		if p := byID[old.Parent]; p != nil {
			within = p.Path
		}
		return record(ctx, tx, person, id, "place "+old.Path,
			describePlace(PlaceInput{Rack: old.Rack, Height: old.Height}, within), "none")
	})
}

// AssetInput is what an engineer enters of an asset. A name and a kind are
// all it needs.
type AssetInput struct {
	Tag          string
	Name         string
	Kind         string
	Maker        string
	Model        string
	SerialNumber string
	State        string // "in use" when empty.
	// Place is where it is, zero for nowhere entered; in a rack, RackUnit is
	// the lowest unit it takes and RackUnits how many, zero for none.
	Place     int64
	RackUnit  int
	RackUnits int
	Owner     string
	// The purchase: Price is an amount such as 1299.50, in the currency
	// whose code Currency gives, such as EUR.
	Supplier       string
	PurchasedOn    time.Time // Zero for none; a date.
	Price          string
	Currency       string
	OrderReference string
	// The warranty.
	WarrantyEnds     time.Time // Zero for none; a date.
	WarrantyProvider string
	Notes            string
}

// Asset is an asset the inventory holds.
type Asset struct {
	AssetInput
	ID        int64
	PlacePath string
	// Warranty is "ends soon" or "ended" where the warranty is flagged.
	Warranty string
	// Machine is the physical machine the asset records, zero for none,
	// named MachineName.
	Machine     int64
	MachineName string
}

var (
	pricePattern    = regexp.MustCompile(`^\d{1,12}(\.\d{1,2})?$`)
	currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)
)

func date(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func (in AssetInput) normalized() AssetInput {
	for _, f := range []*string{&in.Tag, &in.Name, &in.Kind, &in.Maker, &in.Model, &in.SerialNumber, &in.State, &in.Owner,
		&in.Supplier, &in.Price, &in.OrderReference, &in.WarrantyProvider} {
		*f = strings.TrimSpace(*f)
	}
	in.Notes = strings.TrimRight(in.Notes, " \n\t")
	in.Currency = strings.ToUpper(strings.TrimSpace(in.Currency))
	in.Price = price(in.Price)
	if in.State == "" {
		in.State = "in use"
	}
	in.PurchasedOn, in.WarrantyEnds = date(in.PurchasedOn), date(in.WarrantyEnds)
	return in
}

// price writes an amount as the record keeps it, with two decimals and no
// leading zeros, so an edit that keeps it records nothing. Anything else
// stays for check to refuse.
func price(text string) string {
	if !pricePattern.MatchString(text) {
		return text
	}
	whole, cents, _ := strings.Cut(text, ".")
	whole = strings.TrimLeft(whole, "0")
	if whole == "" {
		whole = "0"
	}
	return whole + "." + (cents + "00")[:2]
}

func (in AssetInput) check() error {
	for _, t := range []struct {
		what, text string
		required   bool
	}{
		{"name", in.Name, true}, {"tag", in.Tag, false}, {"maker", in.Maker, false}, {"model", in.Model, false},
		{"serial number", in.SerialNumber, false}, {"owner", in.Owner, false}, {"supplier", in.Supplier, false},
		{"order reference", in.OrderReference, false}, {"warranty provider", in.WarrantyProvider, false},
	} {
		if err := checkText(t.what, t.text, MaxText, t.required); err != nil {
			return err
		}
	}
	if err := checkLines("note", in.Notes, MaxNotes, false, true); err != nil {
		return err
	}
	switch {
	case !slices.Contains(Kinds, in.Kind):
		return invalid("an asset's kind is %s", strings.Join(Kinds, ", "))
	case !slices.Contains(States, in.State):
		return invalid("an asset's state is %s", strings.Join(States, ", "))
	case in.Price != "" && !pricePattern.MatchString(in.Price):
		return invalid("a price is an amount such as 1299.50")
	case (in.Price == "") != (in.Currency == ""):
		return invalid("a price goes with its currency, such as EUR")
	case in.Currency != "" && !currencyPattern.MatchString(in.Currency):
		return invalid("a currency is its three-letter code, such as EUR")
	case (in.RackUnit == 0) != (in.RackUnits == 0) || in.RackUnit < 0 || in.RackUnits < 0:
		return invalid("a rack position is the lowest unit an asset takes, and how many it takes")
	}
	return nil
}

// assetColumns are an asset's columns, as scanAsset reads them.
const assetColumns = `a.id, coalesce(a.tag, ''), a.name, a.kind, a.maker, a.model, coalesce(a.serial_number, ''), a.state,
	coalesce(a.place_id, 0), coalesce(a.rack_unit, 0), coalesce(a.rack_units, 0), a.owner, a.supplier, a.purchased_on,
	coalesce(a.price::text, ''), coalesce(a.currency, ''), a.order_reference, a.warranty_ends, a.warranty_provider, a.notes,
	coalesce(a.machine_id, 0), coalesce((SELECT m.host_name FROM live.machines m WHERE m.id = a.machine_id), '')`

func scanAsset(row pgx.Row) (Asset, error) {
	var a Asset
	var purchased, ends *time.Time
	err := row.Scan(&a.ID, &a.Tag, &a.Name, &a.Kind, &a.Maker, &a.Model, &a.SerialNumber, &a.State,
		&a.Place, &a.RackUnit, &a.RackUnits, &a.Owner, &a.Supplier, &purchased,
		&a.Price, &a.Currency, &a.OrderReference, &ends, &a.WarrantyProvider, &a.Notes, &a.Machine, &a.MachineName)
	if purchased != nil {
		a.PurchasedOn = *purchased
	}
	if ends != nil {
		a.WarrantyEnds = *ends
	}
	return a, err
}

// Filter narrows the assets listed: by kind, by state, and to those in a
// place, or in any place within it. Its zero value lists every asset.
type Filter struct {
	Kind  string
	State string
	Place int64
}

// Assets lists the assets, by name.
func (s *Service) Assets(ctx context.Context, f Filter) ([]Asset, error) {
	byID, err := places(ctx, s.db)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, "SELECT "+assetColumns+` FROM facts.assets a
		WHERE ($1 = '' OR a.kind = $1) AND ($2 = '' OR a.state = $2) ORDER BY lower(a.name), a.id`, f.Kind, f.State)
	if err != nil {
		return nil, fmt.Errorf("list the assets: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Asset, error) { return scanAsset(row) })
	if err != nil {
		return nil, fmt.Errorf("list the assets: %w", err)
	}
	out := list[:0]
	for _, a := range list {
		if f.Place != 0 && !within(byID, a.Place, f.Place) {
			continue
		}
		out = append(out, s.complete(a, byID))
	}
	return out, nil
}

// within reports whether place is outer or lies within it.
func within(byID map[int64]*Place, place, outer int64) bool {
	for at, seen := byID[place], 0; at != nil && seen <= len(byID); at, seen = byID[at.Parent], seen+1 {
		if at.ID == outer {
			return true
		}
	}
	return false
}

// complete adds what an asset's entered facts imply: its place's path, and
// whether its warranty is flagged.
func (s *Service) complete(a Asset, byID map[int64]*Place) Asset {
	if p := byID[a.Place]; p != nil {
		a.PlacePath = p.Path
	}
	a.Warranty = s.warranty(a.AssetInput)
	return a
}

// Asset returns the asset with the given id.
func (s *Service) Asset(ctx context.Context, id int64) (Asset, error) {
	byID, err := places(ctx, s.db)
	if err != nil {
		return Asset{}, err
	}
	a, err := scanAsset(s.db.QueryRow(ctx, "SELECT "+assetColumns+" FROM facts.assets a WHERE a.id = $1", id))
	if err != nil {
		return Asset{}, notFound(err)
	}
	return s.complete(a, byID), nil
}

// label names an asset in the history and in flags: by its name, with its
// tag where it has one.
func label(in AssetInput) string {
	if in.Tag != "" {
		return fmt.Sprintf("%s (%s)", in.Name, in.Tag)
	}
	return in.Name
}

// checkAsset checks what the inventory itself holds against an asset: its
// tag and serial number unique among the others, and its rack position
// inside its rack and clear of the others'. The rack is locked meanwhile.
func checkAsset(ctx context.Context, tx pgx.Tx, id int64, in AssetInput) error {
	for _, u := range []struct{ what, column, value string }{{"tag", "tag", in.Tag}, {"serial number", "serial_number", in.SerialNumber}} {
		if u.value == "" {
			continue
		}
		var other string
		err := tx.QueryRow(ctx, "SELECT name FROM facts.assets WHERE lower("+u.column+") = lower($1) AND id <> $2", u.value, id).Scan(&other)
		if err == nil {
			return invalid("the %s %s is %s's already", u.what, u.value, other)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	if in.Place == 0 {
		if in.RackUnit != 0 {
			return invalid("a rack position needs a rack")
		}
		return nil
	}
	var name string
	var rack bool
	var height int
	if err := tx.QueryRow(ctx, "SELECT name, rack, coalesce(height, 0) FROM facts.places WHERE id = $1 FOR UPDATE", in.Place).Scan(
		&name, &rack, &height); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return invalid("the inventory has no place %d", in.Place)
		}
		return err
	}
	if in.RackUnit == 0 {
		return nil
	}
	top := in.RackUnit + in.RackUnits - 1
	switch {
	case !rack:
		return invalid("%s is no rack, so it holds no rack positions", name)
	case top > height:
		return invalid("units %d to %d fall outside %s, of %d units", in.RackUnit, top, name, height)
	}
	var other string
	err := tx.QueryRow(ctx, `
		SELECT name FROM facts.assets
		WHERE place_id = $1 AND id <> $2 AND rack_unit IS NOT NULL AND rack_unit <= $4 AND rack_unit + rack_units - 1 >= $3
		ORDER BY rack_unit LIMIT 1`, in.Place, id, in.RackUnit, top).Scan(&other)
	if err == nil {
		return invalid("%s takes units of %s within %d to %d already", other, name, in.RackUnit, top)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return nil
}

func nullText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func nullInt(n int) *int {
	if n == 0 {
		return nil
	}
	return &n
}

func nullDate(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// writeArgs are an asset's values, as the insert and the update take them,
// from $2 on.
func writeArgs(in AssetInput) []any {
	var place *int64
	if in.Place != 0 {
		place = &in.Place
	}
	return []any{nullText(in.Tag), in.Name, in.Kind, in.Maker, in.Model, nullText(in.SerialNumber), in.State, place,
		nullInt(in.RackUnit), nullInt(in.RackUnits), in.Owner, in.Supplier, nullDate(in.PurchasedOn),
		nullText(in.Price), nullText(in.Currency), in.OrderReference, nullDate(in.WarrantyEnds), in.WarrantyProvider, in.Notes}
}

// AddAsset adds an asset, and returns its id.
func (s *Service) AddAsset(ctx context.Context, person int64, in AssetInput) (int64, error) {
	in = in.normalized()
	if err := in.check(); err != nil {
		return 0, err
	}
	var id int64
	err := s.edit(ctx, func(tx pgx.Tx) error {
		var err error
		id, err = insertAsset(ctx, tx, person, in)
		return err
	})
	if err != nil {
		return 0, err
	}
	return id, s.flagWarranty(ctx, id, in)
}

// insertAsset adds an asset in tx, checked against what the inventory
// holds, and returns its id.
func insertAsset(ctx context.Context, tx pgx.Tx, person int64, in AssetInput) (int64, error) {
	if err := checkAsset(ctx, tx, 0, in); err != nil {
		return 0, err
	}
	var id int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO facts.assets (tag, name, kind, maker, model, serial_number, state, place_id, rack_unit, rack_units, owner,
		                          supplier, purchased_on, price, currency, order_reference, warranty_ends, warranty_provider, notes)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14::numeric, $15, $16, $17, $18, $19) RETURNING id`,
		writeArgs(in)...).Scan(&id); err != nil {
		return 0, err
	}
	return id, recordAsset(ctx, tx, person, id, 0, "asset "+label(in), "none", fmt.Sprintf("%s, %s", in.Kind, in.State))
}

// EditAsset changes what an asset holds; each field that changes enters the
// history.
func (s *Service) EditAsset(ctx context.Context, person, id int64, in AssetInput) error {
	in = in.normalized()
	if err := in.check(); err != nil {
		return err
	}
	var old Asset
	err := s.edit(ctx, func(tx pgx.Tx) error {
		var err error
		if old, err = lockAsset(ctx, tx, id); err != nil {
			return err
		}
		byID, err := places(ctx, tx)
		if err != nil {
			return err
		}
		return updateAsset(ctx, tx, person, byID, old, in)
	})
	if err != nil {
		return err
	}
	return s.edited(ctx, person, old, in)
}

// lockAsset reads an asset in tx, locked until tx ends.
func lockAsset(ctx context.Context, tx pgx.Tx, id int64) (Asset, error) {
	a, err := scanAsset(tx.QueryRow(ctx, "SELECT "+assetColumns+" FROM facts.assets a WHERE a.id = $1 FOR UPDATE", id))
	return a, notFound(err)
}

// updateAsset changes the asset old into in, in tx, checked against what
// the inventory holds; each field that changes enters the history, its
// places named as byID holds them.
func updateAsset(ctx context.Context, tx pgx.Tx, person int64, byID map[int64]*Place, old Asset, in AssetInput) error {
	if err := checkAsset(ctx, tx, old.ID, in); err != nil {
		return err
	}
	args := append([]any{old.ID}, writeArgs(in)...)
	if _, err := tx.Exec(ctx, `
		UPDATE facts.assets SET tag = $2, name = $3, kind = $4, maker = $5, model = $6, serial_number = $7, state = $8,
		    place_id = $9, rack_unit = $10, rack_units = $11, owner = $12, supplier = $13, purchased_on = $14, price = $15::numeric,
		    currency = $16, order_reference = $17, warranty_ends = $18, warranty_provider = $19, notes = $20
		WHERE id = $1`, args...); err != nil {
		return err
	}
	for _, c := range changes(byID, old.AssetInput, in) {
		if err := recordAsset(ctx, tx, person, old.ID, old.Machine, "asset "+label(old.AssetInput)+": "+c.Field, c.Before, c.After); err != nil {
			return err
		}
	}
	return nil
}

// edited does what follows an edit of the asset old into in, once written:
// it flags the asset where it disagrees with its machine or its warranty
// ends, and tells the machines once a machine's asset goes out of use.
func (s *Service) edited(ctx context.Context, person int64, old Asset, in AssetInput) error {
	if old.Machine != 0 {
		if err := s.flagDisagreement(ctx, old.ID); err != nil {
			return err
		}
		if in.State != old.State && outOfUse(in.State) && s.outOfUse != nil {
			s.outOfUse(ctx, old.Machine, person)
		}
	}
	return s.flagWarranty(ctx, old.ID, in)
}

// Change is one field of an asset that changes, as the history writes it.
type Change struct {
	Field, Before, After string
}

// changes lists the fields that differ between before and after, with
// their places named as byID holds them.
func changes(byID map[int64]*Place, before, after AssetInput) []Change {
	var list []Change
	for _, f := range fields(byID) {
		if b, a := f.text(before), f.text(after); b != a {
			list = append(list, Change{Field: f.name, Before: b, After: a})
		}
	}
	return list
}

// field is one part of an asset, as the history writes it.
type field struct {
	name string
	text func(AssetInput) string
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func dateText(t time.Time) string {
	if t.IsZero() {
		return "none"
	}
	return t.Format(time.DateOnly)
}

func fields(byID map[int64]*Place) []field {
	return []field{
		{"tag", func(a AssetInput) string { return orNone(a.Tag) }},
		{"name", func(a AssetInput) string { return a.Name }},
		{"kind", func(a AssetInput) string { return a.Kind }},
		{"maker", func(a AssetInput) string { return orNone(a.Maker) }},
		{"model", func(a AssetInput) string { return orNone(a.Model) }},
		{"serial number", func(a AssetInput) string { return orNone(a.SerialNumber) }},
		{"state", func(a AssetInput) string { return a.State }},
		{"place", func(a AssetInput) string {
			if p := byID[a.Place]; p != nil {
				return p.Path
			}
			return "none"
		}},
		{"rack position", func(a AssetInput) string {
			if a.RackUnit == 0 {
				return "none"
			}
			return fmt.Sprintf("units %d to %d", a.RackUnit, a.RackUnit+a.RackUnits-1)
		}},
		{"owner", func(a AssetInput) string { return orNone(a.Owner) }},
		{"supplier", func(a AssetInput) string { return orNone(a.Supplier) }},
		{"purchase date", func(a AssetInput) string { return dateText(a.PurchasedOn) }},
		{"price", func(a AssetInput) string { return orNone(strings.TrimSpace(a.Price + " " + a.Currency)) }},
		{"order reference", func(a AssetInput) string { return orNone(a.OrderReference) }},
		{"warranty end", func(a AssetInput) string { return dateText(a.WarrantyEnds) }},
		{"warranty provider", func(a AssetInput) string { return orNone(a.WarrantyProvider) }},
		{"notes", func(a AssetInput) string { return orNone(a.Notes) }},
	}
}

// DeleteAsset deletes an asset entered by mistake; the history keeps that it
// existed.
func (s *Service) DeleteAsset(ctx context.Context, person, id int64) error {
	err := s.edit(ctx, func(tx pgx.Tx) error {
		old, err := scanAsset(tx.QueryRow(ctx, "SELECT "+assetColumns+" FROM facts.assets a WHERE a.id = $1 FOR UPDATE", id))
		if err != nil {
			return notFound(err)
		}
		if old.Machine != 0 {
			return fmt.Errorf("%w: %s is the asset of %s, and every physical machine keeps its asset", ErrInUse, label(old.AssetInput), old.MachineName)
		}
		if _, err := tx.Exec(ctx, "DELETE FROM facts.assets WHERE id = $1", id); err != nil {
			return err
		}
		return recordAsset(ctx, tx, person, id, 0, "asset "+label(old.AssetInput), fmt.Sprintf("%s, %s", old.Kind, old.State), "none")
	})
	if err != nil || s.flags == nil {
		return err
	}
	return s.flags.Clear(ctx, warrantySubject(id))
}

func warrantySubject(id int64) string { return fmt.Sprintf("warranty:%d", id) }

// The warranties flagged.
const (
	EndsSoon = "ends soon"
	Ended    = "ended"
)

// warranty says whether an asset's warranty is flagged: within
// WarrantyNotice days of its end, or past it. A retired asset's is not.
func (s *Service) warranty(in AssetInput) string {
	if in.WarrantyEnds.IsZero() || in.State == "retired" {
		return ""
	}
	today := date(s.now().UTC())
	switch {
	case in.WarrantyEnds.Before(today):
		return Ended
	case !in.WarrantyEnds.After(today.AddDate(0, 0, WarrantyNotice)):
		return EndsSoon
	}
	return ""
}

// flagWarranty raises or clears an asset's warranty flag, for attention.
func (s *Service) flagWarranty(ctx context.Context, id int64, in AssetInput) error {
	if s.flags == nil {
		return nil
	}
	switch s.warranty(in) {
	case EndsSoon:
		return s.flags.Raise(ctx, warrantySubject(id), flags.Attention,
			fmt.Sprintf("The warranty of %s ends on %s.", label(in), dateText(in.WarrantyEnds)))
	case Ended:
		return s.flags.Raise(ctx, warrantySubject(id), flags.Attention,
			fmt.Sprintf("The warranty of %s ended on %s.", label(in), dateText(in.WarrantyEnds)))
	}
	return s.flags.Clear(ctx, warrantySubject(id))
}

// CheckWarranties flags each asset's warranty as the day stands, as Lanvoy
// does every hour.
func (s *Service) CheckWarranties(ctx context.Context) error {
	list, err := s.Assets(ctx, Filter{})
	if err != nil {
		return err
	}
	var errs []error
	for _, a := range list {
		errs = append(errs, s.flagWarranty(ctx, a.ID, a.AssetInput))
	}
	return errors.Join(errs...)
}

// Edit is one edit of an asset, as the history keeps it.
type Edit struct {
	At     time.Time
	Who    string
	Part   string
	Before string
	After  string
}

// Edits returns an asset's edits, newest first.
func (s *Service) Edits(ctx context.Context, asset int64) ([]Edit, error) {
	rows, err := s.db.Query(ctx, `
		SELECT e.recorded_at, coalesce(p.name, 'Lanvoy'), e.part, e.before, e.after
		FROM history.inventory_edits e LEFT JOIN accounts.people p ON p.id = e.person_id
		WHERE e.asset_id = $1 ORDER BY e.recorded_at DESC, e.id DESC`, asset)
	if err != nil {
		return nil, fmt.Errorf("read the asset's edits: %w", err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Edit])
	if err != nil {
		return nil, fmt.Errorf("read the asset's edits: %w", err)
	}
	return list, nil
}

// Run flags the warranties that end, now and every hour, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		_ = s.CheckWarranties(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
