// Package flags holds what someone should act on, as design/concepts/glossary.md
// describes: a flag, at one of two levels, which clears itself when its
// condition ends. Each subject has one flag at most.
package flags

import (
	"context"
	"sync"
	"time"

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

// Flag is something someone should act on.
type Flag struct {
	Subject  string
	Level    Level
	Message  string
	RaisedAt time.Time
}

// Service raises, clears and lists flags.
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

// OnChange calls f whenever a flag is raised, changes or clears, for live
// state.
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
// keeps the time the flag was first raised.
func (s *Service) Raise(ctx context.Context, subject string, level Level, message string) error {
	tag, err := s.db.Exec(ctx, `
		INSERT INTO live.flags (subject, level, message, raised_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (subject) DO UPDATE SET level = EXCLUDED.level, message = EXCLUDED.message
		WHERE (live.flags.level, live.flags.message) IS DISTINCT FROM (EXCLUDED.level, EXCLUDED.message)`,
		subject, level, message, s.now())
	if err == nil && tag.RowsAffected() > 0 {
		s.changed()
	}
	return err
}

// Clear clears the subject's flag, if it is raised.
func (s *Service) Clear(ctx context.Context, subject string) error {
	tag, err := s.db.Exec(ctx, "DELETE FROM live.flags WHERE subject = $1", subject)
	if err == nil && tag.RowsAffected() > 0 {
		s.changed()
	}
	return err
}

// List lists the raised flags, those to act on now first, then the oldest.
func (s *Service) List(ctx context.Context) ([]Flag, error) {
	rows, err := s.db.Query(ctx, `
		SELECT subject, level, message, raised_at FROM live.flags
		ORDER BY level = 'act now' DESC, raised_at, subject`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Flag, error) {
		var f Flag
		err := row.Scan(&f.Subject, &f.Level, &f.Message, &f.RaisedAt)
		return f, err
	})
}
