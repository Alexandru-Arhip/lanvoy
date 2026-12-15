// Package notes keeps engineers' notes, as design/features/documentation.md
// describes: one note per thing in the model, or for the company as a whole,
// which any engineer edits, every version of it entering the history.
package notes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// MaxLength is the most characters a note holds.
const MaxLength = 20000

// Company is the thing the company's own note is on.
const Company = "company"

// Note is a thing's note as it stands. A thing that never had one has
// version 0; one emptied keeps its version, with no text.
type Note struct {
	Thing   string
	Text    string
	Version int
	// EditedBy is who saved it, or zero: Lanvoy, which moved an asset's
	// notes into its note.
	EditedBy     int64
	EditedByName string
	EditedAt     time.Time
}

// Version is one version of a note, as the history keeps it.
type Version struct {
	ID        int64
	Thing     string
	ThingName string
	Text      string
	Version   int
	// Previous is the version before, empty for the first.
	Previous   string
	Person     int64
	PersonName string
	At         time.Time
	Warned     bool
	// Redacted is the change that redacted the version, whose text is then
	// empty; zero when it was not. PreviousRedacted is the same for the
	// version before.
	Redacted         int64
	PreviousRedacted int64
}

// Save is a note to save: Text replaces the note on Thing, whose name is
// Name now, from the version From, which the person saving it read.
type Save struct {
	Thing  string
	Name   string
	Text   string
	From   int
	Person int64
	// Confirmed saves it though it looks like it holds a secret.
	Confirmed bool
}

// InvalidError is a note Lanvoy cannot keep, such as one too long.
type InvalidError struct{ Reason string }

func (e InvalidError) Error() string { return e.Reason }

// StaleError is a save from a version someone else has since replaced; it
// carries the note as it now stands.
type StaleError struct{ Current Note }

func (e StaleError) Error() string {
	who := e.Current.EditedByName
	if who == "" {
		who = "Lanvoy"
	}
	return fmt.Sprintf("%s saved this note since, as version %d", who, e.Current.Version)
}

// SecretError is a note that looks like it holds a secret, saved without
// confirming it.
type SecretError struct{ Findings []Finding }

func (e SecretError) Error() string {
	var what []string
	for _, f := range e.Findings {
		what = append(what, fmt.Sprintf("line %d: %s", f.Line, f.What))
	}
	return "the note looks like it holds a secret: " + strings.Join(what, "; ")
}

// ErrNoVersion means the history holds no such version.
var ErrNoVersion = errors.New("no such version of a note")

// Service keeps the notes.
type Service struct {
	db       *pgxpool.Pool
	onChange []func()
	copies   Copies
}

// New returns the notes kept in db.
func New(db *pgxpool.Pool) *Service {
	return &Service{db: db}
}

// OnChange calls f after each saved note.
func (s *Service) OnChange(f func()) {
	s.onChange = append(s.onChange, f)
}

// Normal writes a note as Lanvoy keeps it: line breaks as \n, no spaces at
// the ends of its lines, no blank lines at its end.
func Normal(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRightFunc(l, unicode.IsSpace)
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}

// Check refuses a note Lanvoy cannot keep: one too long, or holding
// characters other than text, line breaks and tabs.
func Check(text string) error {
	if !utf8.ValidString(text) {
		return InvalidError{"the note is not valid UTF-8"}
	}
	if n := utf8.RuneCountInString(text); n > MaxLength {
		return InvalidError{fmt.Sprintf("the note has %d characters, more than the %d a note holds", n, MaxLength)}
	}
	for _, r := range text {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return InvalidError{fmt.Sprintf("the note holds the control character %U", r)}
		}
	}
	return nil
}

const noteColumns = `n.thing, n.body, n.version, coalesce(n.edited_by, 0), coalesce(p.name, ''), n.edited_at
	FROM facts.notes n LEFT JOIN accounts.people p ON p.id = n.edited_by`

func scanNote(row pgx.Row) (Note, error) {
	var n Note
	err := row.Scan(&n.Thing, &n.Text, &n.Version, &n.EditedBy, &n.EditedByName, &n.EditedAt)
	return n, err
}

// Note returns the note on thing, version 0 when it never had one.
func (s *Service) Note(ctx context.Context, thing string) (Note, error) {
	return note(ctx, s.db, thing, "")
}

func note(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, thing, lock string) (Note, error) {
	n, err := scanNote(q.QueryRow(ctx, "SELECT "+noteColumns+" WHERE n.thing = $1"+lock, thing))
	if errors.Is(err, pgx.ErrNoRows) {
		return Note{Thing: thing}, nil
	}
	return n, err
}

// Notes returns every note that holds text, most recently saved first.
func (s *Service) Notes(ctx context.Context) ([]Note, error) {
	rows, err := s.db.Query(ctx, "SELECT "+noteColumns+" WHERE n.body <> '' ORDER BY n.edited_at DESC, n.thing")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Note, error) { return scanNote(r) })
}

// Version returns one version of a note, by its history entry's number.
func (s *Service) Version(ctx context.Context, id int64) (Version, error) {
	var v Version
	err := s.db.QueryRow(ctx, `
		SELECT e.id, e.thing, e.thing_name, e.body, e.version, coalesce(p.body, ''), coalesce(e.person_id, 0),
		       coalesce(pp.name, ''), e.recorded_at, e.warned, coalesce(e.redacted_by, 0), coalesce(p.redacted_by, 0)
		FROM history.note_edits e
		LEFT JOIN history.note_edits p ON p.thing = e.thing AND p.version = e.version - 1
		LEFT JOIN accounts.people pp ON pp.id = e.person_id
		WHERE e.id = $1`, id).Scan(&v.ID, &v.Thing, &v.ThingName, &v.Text, &v.Version, &v.Previous, &v.Person,
		&v.PersonName, &v.At, &v.Warned, &v.Redacted, &v.PreviousRedacted)
	if errors.Is(err, pgx.ErrNoRows) {
		return Version{}, ErrNoVersion
	}
	return v, err
}

// Save saves a note, refusing it when someone else saved the note since the
// version it starts from, or when it looks like it holds a secret and is not
// confirmed. A note that keeps its text saves nothing.
func (s *Service) Save(ctx context.Context, in Save) (Note, error) {
	var n Note
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var err error
		n, err = SaveIn(ctx, tx, in)
		return err
	})
	var unique *pgconn.PgError
	if errors.As(err, &unique) && unique.Code == "23505" {
		// Someone else wrote the note's first version at the same time.
		current, cerr := s.Note(ctx, in.Thing)
		if cerr != nil {
			return Note{}, cerr
		}
		return Note{}, StaleError{Current: current}
	}
	if err != nil {
		return Note{}, err
	}
	for _, f := range s.onChange {
		f()
	}
	return n, nil
}

// SaveIn saves a note as Save does, in tx, for an edit that saves a note
// along with other facts, such as an asset's import.
func SaveIn(ctx context.Context, tx pgx.Tx, in Save) (Note, error) {
	text := Normal(in.Text)
	if err := Check(text); err != nil {
		return Note{}, err
	}
	current, err := note(ctx, tx, in.Thing, " FOR UPDATE OF n")
	if err != nil {
		return Note{}, err
	}
	if in.From != current.Version {
		return Note{}, StaleError{Current: current}
	}
	if text == current.Text {
		return current, nil
	}
	findings := Findings(text)
	if len(findings) > 0 && !in.Confirmed {
		return Note{}, SecretError{Findings: findings}
	}
	var at time.Time
	if err := tx.QueryRow(ctx, "SELECT now()").Scan(&at); err != nil {
		return Note{}, err
	}
	version := current.Version + 1
	if current.Version == 0 {
		_, err = tx.Exec(ctx, `INSERT INTO facts.notes (thing, body, version, edited_by, edited_at) VALUES ($1, $2, $3, $4, $5)`,
			in.Thing, text, version, person(in.Person), at)
	} else {
		_, err = tx.Exec(ctx, `UPDATE facts.notes SET body = $2, version = $3, edited_by = $4, edited_at = $5 WHERE thing = $1`,
			in.Thing, text, version, person(in.Person), at)
	}
	if err != nil {
		return Note{}, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO history.note_edits (recorded_at, person_id, thing, thing_name, version, body, warned)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, at, person(in.Person), in.Thing, in.Name, version, text, len(findings) > 0); err != nil {
		return Note{}, err
	}
	return note(ctx, tx, in.Thing, "")
}

// person is who saved a note, or none for Lanvoy.
func person(id int64) *int64 {
	if id == 0 {
		return nil
	}
	return &id
}

// Noted returns the things whose notes hold text.
func Noted(ctx context.Context, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) (map[string]bool, error) {
	rows, err := db.Query(ctx, "SELECT thing FROM facts.notes WHERE body <> ''")
	if err != nil {
		return nil, err
	}
	things, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(things))
	for _, t := range things {
		out[t] = true
	}
	return out, nil
}

// Matching returns the notes whose text holds words, whatever its case,
// most recently saved first.
func (s *Service) Matching(ctx context.Context, words string) ([]Note, error) {
	rows, err := s.db.Query(ctx, "SELECT "+noteColumns+`
		WHERE n.body <> '' AND strpos(lower(n.body), lower($1)) > 0 ORDER BY n.edited_at DESC, n.thing`, words)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Note, error) { return scanNote(r) })
}
