// Package flags holds what someone should act on, as design/concepts/record.md
// describes: a flag, at one of two levels, which clears itself when its
// condition ends, and which an engineer can acknowledge with a note. Each
// subject has one flag at most.
package flags

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Level is how soon someone should act.
type Level string

// The two levels.
const (
	ActNow    Level = "act now"
	Attention Level = "attention"
)

// MaxNote bounds an acknowledgment's note, in characters.
const MaxNote = 2000

var (
	// ErrNoFlag means the subject has no flag raised: it cleared, or never
	// was.
	ErrNoFlag = errors.New("this flag has cleared")

	// ErrAcknowledged means the flag is already acknowledged.
	ErrAcknowledged = errors.New("this flag is already acknowledged")

	// ErrNotAcknowledged means the flag has no acknowledgment to withdraw.
	ErrNotAcknowledged = errors.New("this flag is not acknowledged")

	// ErrNoNote means an acknowledgment came without a note.
	ErrNoNote = errors.New("say in a note why the flag can wait")

	// ErrLongNote means a note is longer than MaxNote.
	ErrLongNote = errors.New("a note is at most 2000 characters")

	// ErrNotYours means someone other than whoever acknowledged a flag, and
	// not an admin, tried to withdraw the acknowledgment.
	ErrNotYours = errors.New("only whoever acknowledged a flag, or an admin, withdraws the acknowledgment")
)

// Flag is something someone should act on.
type Flag struct {
	Subject  string
	Level    Level
	Message  string
	RaisedAt time.Time

	// ActNowSince is when the flag became act now, for an act-now flag.
	ActNowSince time.Time

	// Thing is what the flag is on, or the zero Thing.
	Thing Thing

	// Acknowledgment says who acknowledged the flag, or is nil for a new
	// flag.
	Acknowledgment *Acknowledgment
}

// Kind is the flag's kind, such as "security updates": its subject up to the
// first colon.
func (f Flag) Kind() string {
	return KindOf(f.Subject)
}

// Acknowledgment is an engineer's word that a flag can wait.
type Acknowledgment struct {
	PersonID   int64
	PersonName string
	At         time.Time
	Note       string
	// Level is the flag's level when it was acknowledged.
	Level Level
}

// Service raises, clears, acknowledges and lists flags.
type Service struct {
	db       *pgxpool.Pool
	now      func() time.Time
	mu       sync.Mutex
	onChange func()
}

// New returns a Service that keeps flags in db, connected as the core's role.
func New(db *pgxpool.Pool) *Service {
	return &Service{db: db, now: time.Now}
}

// SetClock replaces the clock, for tests.
func (s *Service) SetClock(now func() time.Time) {
	s.now = now
}

// OnChange calls f whenever a flag is raised, changes, clears, or is
// acknowledged, for live state.
func (s *Service) OnChange(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onChange = f
}

func (s *Service) changed() {
	s.mu.Lock()
	f := s.onChange
	s.mu.Unlock()
	if f != nil {
		f()
	}
}

// Raise raises the subject's flag, or changes its level and message; it
// keeps the time the flag was first raised. A flag that rises to act now
// loses its acknowledgment, and is emailed again.
func (s *Service) Raise(ctx context.Context, subject string, level Level, message string) error {
	now := s.now()
	var actNowSince *time.Time
	if level == ActNow {
		actNowSince = &now
	}
	tag, err := s.db.Exec(ctx, `
		INSERT INTO live.flags (subject, level, message, raised_at, act_now_since) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (subject) DO UPDATE SET
		    level = EXCLUDED.level,
		    message = EXCLUDED.message,
		    act_now_since = CASE WHEN EXCLUDED.level <> 'act now' THEN NULL
		                         ELSE coalesce(live.flags.act_now_since, EXCLUDED.act_now_since) END,
		    emailed_at = CASE WHEN EXCLUDED.level = 'act now' THEN live.flags.emailed_at END,
		    acknowledgment_id = CASE WHEN live.flags.level = 'attention' AND EXCLUDED.level = 'act now' THEN NULL
		                             ELSE live.flags.acknowledgment_id END
		WHERE (live.flags.level, live.flags.message) IS DISTINCT FROM (EXCLUDED.level, EXCLUDED.message)`,
		subject, level, message, now, actNowSince)
	if err == nil && tag.RowsAffected() > 0 {
		s.changed()
	}
	return err
}

// Clear clears the subject's flag, if it is raised, with its acknowledgment:
// a flag raised again later is new.
func (s *Service) Clear(ctx context.Context, subject string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM live.flags WHERE subject = $1", subject)
	if err == nil && tag.RowsAffected() > 0 {
		s.changed()
	}
	return err
}

const flagColumns = `f.subject, f.level, history.named(f.message), f.raised_at, f.act_now_since,
	a.id IS NOT NULL, coalesce(a.person_id, 0), coalesce(p.name, ''), a.recorded_at,
	coalesce(a.note, ''), coalesce(a.level, '')`

const flagJoins = `live.flags f
	LEFT JOIN history.flag_acknowledgments a ON a.id = f.acknowledgment_id
	LEFT JOIN accounts.people p ON p.id = a.person_id`

func scanFlag(row pgx.CollectableRow) (Flag, error) {
	var f Flag
	var acknowledged bool
	var a Acknowledgment
	var actNowSince, acknowledgedAt *time.Time
	err := row.Scan(&f.Subject, &f.Level, &f.Message, &f.RaisedAt, &actNowSince,
		&acknowledged, &a.PersonID, &a.PersonName, &acknowledgedAt, &a.Note, &a.Level)
	if actNowSince != nil {
		f.ActNowSince = *actNowSince
	}
	if acknowledged && acknowledgedAt != nil {
		a.At = *acknowledgedAt
		f.Acknowledgment = &a
	}
	return f, err
}

// List lists the raised flags, those to act on now first, then the newest,
// each with what it is on and its acknowledgment.
func (s *Service) List(ctx context.Context) ([]Flag, error) {
	rows, err := s.db.Query(ctx, "SELECT "+flagColumns+" FROM "+flagJoins+`
		ORDER BY f.level = 'act now' DESC, f.raised_at DESC, f.subject`)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, scanFlag)
	if err != nil {
		return nil, err
	}
	return list, s.things(ctx, list)
}

// Get returns the subject's flag, or ErrNoFlag.
func (s *Service) Get(ctx context.Context, subject string) (Flag, error) {
	rows, err := s.db.Query(ctx, "SELECT "+flagColumns+" FROM "+flagJoins+" WHERE f.subject = $1", subject)
	if err != nil {
		return Flag{}, err
	}
	f, err := pgx.CollectExactlyOneRow(rows, scanFlag)
	if errors.Is(err, pgx.ErrNoRows) {
		return Flag{}, ErrNoFlag
	}
	if err != nil {
		return Flag{}, err
	}
	list := []Flag{f}
	err = s.things(ctx, list)
	return list[0], err
}

// Acknowledge records that person says the subject's flag can wait, and why,
// in the history; the flag stays listed, but no longer counts as new.
func (s *Service) Acknowledge(ctx context.Context, subject string, person int64, note string) error {
	note = strings.TrimSpace(note)
	switch {
	case note == "":
		return ErrNoNote
	case utf8.RuneCountInString(note) > MaxNote:
		return ErrLongNote
	}
	f, err := s.Get(ctx, subject)
	if err != nil {
		return err
	}
	var machine *int64
	if f.Thing.Kind == MachineThing {
		machine = &f.Thing.ID
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var level Level
		var message string
		var acknowledged bool
		err := tx.QueryRow(ctx, `
			SELECT level, message, acknowledgment_id IS NOT NULL FROM live.flags WHERE subject = $1 FOR UPDATE`,
			subject).Scan(&level, &message, &acknowledged)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrNoFlag
		case err != nil:
			return err
		case acknowledged:
			return ErrAcknowledged
		}
		var id int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO history.flag_acknowledgments (person_id, subject, level, message, note, machine_id)
			VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
			person, subject, level, message, note, machine).Scan(&id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE live.flags SET acknowledgment_id = $2 WHERE subject = $1", subject, id)
		return err
	})
	if err == nil {
		s.changed()
	}
	return err
}

// Withdraw takes back the acknowledgment of the subject's flag, which counts
// as new again: person gave it, or is an admin.
func (s *Service) Withdraw(ctx context.Context, subject string, person int64, admin bool) error {
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var id, by *int64
		err := tx.QueryRow(ctx, `
			SELECT f.acknowledgment_id, a.person_id
			FROM live.flags f LEFT JOIN history.flag_acknowledgments a ON a.id = f.acknowledgment_id
			WHERE f.subject = $1 FOR UPDATE OF f`, subject).Scan(&id, &by)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrNoFlag
		case err != nil:
			return err
		case id == nil:
			return ErrNotAcknowledged
		case *by != person && !admin:
			return ErrNotYours
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO history.flag_acknowledgment_withdrawals (acknowledgment_id, person_id) VALUES ($1, $2)`,
			*id, person); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE live.flags SET acknowledgment_id = NULL WHERE subject = $1", subject)
		return err
	})
	if err == nil {
		s.changed()
	}
	return err
}

// Unsent lists the act-now flags that no one acknowledged and that no email
// told of yet, the longest waiting first.
func (s *Service) Unsent(ctx context.Context) ([]Flag, error) {
	rows, err := s.db.Query(ctx, "SELECT "+flagColumns+" FROM "+flagJoins+`
		WHERE f.level = 'act now' AND f.acknowledgment_id IS NULL AND f.emailed_at IS NULL
		ORDER BY f.act_now_since, f.subject`)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, scanFlag)
	if err != nil {
		return nil, err
	}
	return list, s.things(ctx, list)
}

// MarkEmailed records that an email told of the subjects' flags at a time,
// as long as they are still act now.
func (s *Service) MarkEmailed(ctx context.Context, subjects []string, at time.Time) error {
	_, err := s.db.Exec(ctx, `
		UPDATE live.flags SET emailed_at = $2
		WHERE subject = ANY($1) AND level = 'act now' AND emailed_at IS NULL`, subjects, at)
	return err
}

// Thresholds are where a measured flag rises, for attention and to act on
// now, and how far below each it falls back or clears, so a value that
// hovers at a threshold does not raise the flag anew at each read.
type Thresholds struct {
	Attention float64
	ActNow    float64
	Margin    float64
}

// Level returns the level a flag takes at value, given the level it holds
// now, or empty for none: it rises at a threshold, and falls back or clears
// only Margin below it.
func (t Thresholds) Level(value float64, current Level) Level {
	switch {
	case value >= t.ActNow, current == ActNow && value >= t.ActNow-t.Margin:
		return ActNow
	case value >= t.Attention, current != "" && value >= t.Attention-t.Margin:
		return Attention
	}
	return ""
}

// Current returns the level of the subject's flag, or empty when none is
// raised.
func (s *Service) Current(ctx context.Context, subject string) (Level, error) {
	var level Level
	err := s.db.QueryRow(ctx, "SELECT level FROM live.flags WHERE subject = $1", subject).Scan(&level)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return level, err
}

// Measure raises the subject's flag at the level thresholds give value, with
// the message for that level, or clears it.
func (s *Service) Measure(ctx context.Context, subject string, t Thresholds, value float64, message func(Level) string) error {
	current, err := s.Current(ctx, subject)
	if err != nil {
		return err
	}
	level := t.Level(value, current)
	if level == "" {
		return s.Clear(ctx, subject)
	}
	return s.Raise(ctx, subject, level, message(level))
}
