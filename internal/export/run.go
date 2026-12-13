package export

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

const (
	// FlagSubject is the subject of the flag a daily export that cannot be
	// written raises.
	FlagSubject = "documentation export"

	// KeepDays is how many days' exports Lanvoy keeps at the place.
	KeepDays = 14

	// RetryEvery is how long a failed daily export waits for its next try.
	RetryEvery = time.Hour

	// checkFile is what Lanvoy writes, then removes, to check a place.
	checkFile = "lanvoy-check.txt"
)

// ours names the archives Lanvoy writes, with their day, and the temporary
// files it writes them through.
var ours = regexp.MustCompile(`^\.?lanvoy-documentation-(\d{4}-\d{2}-\d{2})(-markdown)?\.zip(\.part)?$`)

// State is how the daily export went.
type State struct {
	AttemptedAt time.Time // Zero before any attempt.
	Error       string    // Why the last attempt failed; empty when it did not.
	WrittenAt   time.Time // Zero before any export is written.
	Written     string    // The archive last written.
}

// State returns how the daily export went.
func (s *Service) State(ctx context.Context) (State, error) {
	var st State
	var attempted, written *time.Time
	err := s.db.QueryRow(ctx, "SELECT attempted_at, error, written_at, written FROM live.export_state").Scan(
		&attempted, &st.Error, &written, &st.Written)
	if errors.Is(err, pgx.ErrNoRows) {
		return State{}, nil
	}
	if attempted != nil {
		st.AttemptedAt = *attempted
	}
	if written != nil {
		st.WrittenAt = *written
	}
	return st, err
}

// Check writes a file to the place settings name, then removes it, so a
// place that cannot take exports is refused before it is set.
func (s *Service) Check(ctx context.Context, set Settings) error {
	p, err := s.open(ctx, set)
	if err != nil {
		return err
	}
	defer func() { _ = p.close() }()
	content := fmt.Appendf(nil, "Lanvoy checks that it can write its documentation here, at %s. It removes this file.\n",
		s.now().UTC().Format(time.RFC3339))
	if err := p.put(ctx, checkFile, content); err != nil {
		return err
	}
	if err := p.remove(ctx, checkFile); err != nil {
		return fmt.Errorf("removing %s failed: %w", checkFile, err)
	}
	return nil
}

// Run exports the documentation every day at the set time, trying again
// every hour after a failure, until ctx ends.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := s.Tick(ctx); err != nil && ctx.Err() == nil {
			slog.Error("the daily documentation export", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick exports the documentation when the daily export is due: once a day,
// from its time on, and an hour after a failed attempt.
func (s *Service) Tick(ctx context.Context) error {
	if err := s.Sweep(ctx); err != nil {
		return err
	}
	info, err := s.Current(ctx)
	if errors.Is(err, ErrNoSettings) || err == nil && !info.Enabled {
		return s.flags.Clear(ctx, FlagSubject)
	}
	if err != nil {
		return err
	}
	st, err := s.State(ctx)
	if err != nil {
		return err
	}
	now := s.now().In(time.Local)
	hour, minute := 0, 0
	_, _ = fmt.Sscanf(info.At, "%d:%d", &hour, &minute)
	due := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, time.Local)
	switch {
	case now.Before(due):
		return nil
	case !st.WrittenAt.IsZero() && !st.WrittenAt.In(time.Local).Before(due):
		return nil
	case st.Error != "" && !st.AttemptedAt.IsZero() && now.Sub(st.AttemptedAt) < RetryEvery:
		return nil
	}
	// A failure is recorded and flagged; the next try comes in an hour.
	return s.ExportNow(ctx)
}

// ExportNow writes today's export to the place the settings name, keeping
// KeepDays days of exports there, and records how it went: a failure raises
// the flag, a success clears it.
func (s *Service) ExportNow(ctx context.Context) error {
	return s.export(ctx, KeepDays)
}

// ExportFresh is ExportNow that removes every earlier export Lanvoy wrote
// at the place, as replacing a name does: they hold the name.
func (s *Service) ExportFresh(ctx context.Context) error {
	return s.export(ctx, 1)
}

// Enabled reports whether the daily export is set, and to where.
func (s *Service) Enabled(ctx context.Context) (string, bool, error) {
	info, err := s.Current(ctx)
	if errors.Is(err, ErrNoSettings) || err == nil && !info.Enabled {
		return "", false, nil
	}
	return info.Place(), err == nil, err
}

// export writes today's export, keeping days days of exports at the place.
func (s *Service) export(ctx context.Context, days int) error {
	set, info, err := s.current(ctx)
	if err != nil {
		return err
	}
	now := s.now().In(time.Local)
	if _, err := s.db.Exec(ctx, `
		INSERT INTO live.export_state (attempted_at) VALUES ($1)
		ON CONFLICT (only_one) DO UPDATE SET attempted_at = EXCLUDED.attempted_at`, now); err != nil {
		return err
	}
	written, err := s.write(ctx, set, now, days)
	if err != nil {
		return s.failed(ctx, info, now, err)
	}
	if _, err := s.db.Exec(ctx, "UPDATE live.export_state SET error = '', written_at = $1, written = $2", now, written); err != nil {
		return err
	}
	s.changed()
	return s.flags.Clear(ctx, FlagSubject)
}

func (s *Service) current(ctx context.Context) (Settings, Info, error) {
	info, err := s.Current(ctx)
	if err != nil {
		return Settings{}, Info{}, err
	}
	set, err := s.settings(ctx, info.ID)
	return set, info, err
}

// write writes both archives, then removes Lanvoy's archives older than
// days days, and nothing else.
func (s *Service) write(ctx context.Context, set Settings, now time.Time, days int) (string, error) {
	bundle, markdown, err := s.Archives(ctx, now)
	if err != nil {
		return "", err
	}
	p, err := s.open(ctx, set)
	if err != nil {
		return "", err
	}
	defer func() { _ = p.close() }()
	for _, a := range []Archive{bundle, markdown} {
		if err := p.put(ctx, a.Name, a.Data); err != nil {
			return "", err
		}
	}
	names, err := p.list(ctx)
	if err != nil {
		return "", fmt.Errorf("listing the old exports failed: %w", err)
	}
	oldest := now.AddDate(0, 0, -days+1).Format(time.DateOnly)
	for _, name := range names {
		m := ours.FindStringSubmatch(name)
		if m == nil || m[1] >= oldest && m[3] == "" {
			continue
		}
		if m[3] != "" && m[1] == now.Format(time.DateOnly) {
			continue
		}
		if err := p.remove(ctx, name); err != nil {
			return "", fmt.Errorf("removing the old export %s failed: %w", name, err)
		}
	}
	return bundle.Name, nil
}

// failed records a failed export and raises its flag, naming the place, the
// reason and the last export written.
func (s *Service) failed(ctx context.Context, info Info, now time.Time, cause error) error {
	if _, err := s.db.Exec(ctx, "UPDATE live.export_state SET error = $1", cause.Error()); err != nil {
		return err
	}
	st, err := s.State(ctx)
	if err != nil {
		return err
	}
	last := "No export has been written yet."
	if !st.WrittenAt.IsZero() {
		last = "The last one written is from " + st.WrittenAt.In(time.Local).Format("2 January 2006") + "."
	}
	message := fmt.Sprintf("The documentation export to %s failed at %s: %s. %s", info.Place(), now.Format("15:04"), cause, last)
	if err := s.flags.Raise(ctx, FlagSubject, flags.Attention, message); err != nil {
		return err
	}
	s.changed()
	return cause
}
