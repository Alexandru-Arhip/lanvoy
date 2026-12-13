// Package updates keeps the Lanvoy machine up to date from Lanvoy's own
// repository, as design/architecture.md and design/concepts/security.md
// describe: fixes install themselves within the window the admins choose,
// never while a change runs, after a backup and a snapshot of the whole
// machine; a failed update is undone by returning to the snapshot; every
// update enters the history. A root helper, which outlives Lanvoy's own
// restart, does what needs root.
package updates

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/backups"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

const (
	// FlagSubject is the subject of the updates' flag.
	FlagSubject = "updates"

	// CheckInterval is how often Lanvoy checks for updates.
	CheckInterval = 15 * time.Minute

	// OutcomeInterval is how often Lanvoy looks for updates the helper
	// finished: the helper finishes after Lanvoy restarts.
	OutcomeInterval = 10 * time.Second
)

// Options are where the service finds the helper and its traces.
type Options struct {
	// Helper is the update helper's socket.
	Helper string
	// Marker exists while an update runs; no change starts meanwhile.
	Marker string
	// Outcomes is the folder where the helper leaves how updates ended.
	Outcomes string
}

// State is what Lanvoy last learned about updates.
type State struct {
	Installed string
	Newest    string
	Kind      string // Fix or Feature, when Newest is newer than Installed.
	CheckedAt time.Time
	Refused   string // Why the repository was refused, if it was.
	// Unreachable says why the repository could not be reached, if it
	// could not.
	Unreachable string
	Updating    bool
}

// BackerUpper backs Lanvoy up before each update.
type BackerUpper interface {
	BackUp(ctx context.Context, person int64) (backups.Entry, error)
}

// Service checks for updates and installs fixes within the window.
type Service struct {
	db      *pgxpool.Pool
	engine  *changes.Engine
	backups BackerUpper
	flags   *flags.Service
	opts    Options
	now     func() time.Time

	mu         sync.Mutex // Guards state, installing and onChange.
	state      State
	installing bool // Lanvoy holds the engine for an update.
	onChange   func()
	recording  sync.Mutex // One reader of the outcomes at a time.
	// refusedIn is when the window last opened in which a refusal entered
	// the history, so each window records it once.
	refusedIn time.Time
}

// New returns a Service on the record in db, connected as the core's role.
// The engine comes after, with UseEngine, since it needs Kinds first.
func New(db *pgxpool.Pool, b BackerUpper, fl *flags.Service, opts Options) *Service {
	return &Service{db: db, backups: b, flags: fl, opts: opts, now: time.Now}
}

// UseEngine gives the service the engine it holds during an update, and
// closes the engine's gate while an update runs.
func (s *Service) UseEngine(engine *changes.Engine) {
	s.engine = engine
	engine.SetGate(s.Gate)
}

// Refusal says why an update cannot be applied now.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// OnChange calls f whenever what Lanvoy knows of updates changes, for live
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

// Gate keeps changes from starting while an update runs, even past the
// restart of the core that began it.
func (s *Service) Gate(context.Context) error {
	if _, err := os.Stat(s.opts.Marker); err == nil {
		return changes.ErrHeld
	}
	return nil
}

// State returns what Lanvoy last learned about updates.
func (s *Service) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state
	st.Updating = s.installing || s.Gate(context.Background()) != nil
	return st
}

// ask sends a request to the helper and calls each reply.
func (s *Service) ask(ctx context.Context, req Request, each func(Reply) error) error {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", s.opts.Helper)
	if err != nil {
		return fmt.Errorf("reach the update helper: %w", err)
	}
	defer func() { _ = conn.Close() }()
	line, _ := json.Marshal(req)
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("reach the update helper: %w", err)
	}
	replies := bufio.NewScanner(conn)
	for replies.Scan() {
		var r Reply
		if err := json.Unmarshal(replies.Bytes(), &r); err != nil {
			return fmt.Errorf("read the update helper: %w", err)
		}
		if r.Error != "" {
			return errors.New(r.Error)
		}
		if err := each(r); err != nil {
			return err
		}
	}
	return replies.Err()
}

// Snapshots reports whether the update helper is there to take snapshots of
// the machine: not on a development machine.
func (s *Service) Snapshots() bool {
	_, err := os.Stat(s.opts.Helper)
	return err == nil
}

// DeleteSnapshots has the helper delete the snapshots of the machine taken
// before a time, except the one the machine runs from, as replacing a name
// does: they hold the record as it was.
func (s *Service) DeleteSnapshots(ctx context.Context, before time.Time) error {
	done := false
	err := s.ask(ctx, Request{Action: "delete-snapshots", Before: before.UTC()}, func(r Reply) error {
		done = done || r.Done
		return nil
	})
	if err == nil && !done {
		err = errors.New("the update helper stopped before it deleted the snapshots")
	}
	return err
}

// Check asks the repository for updates, raises or clears the flag, and
// starts a fix when the window is open, in the background.
func (s *Service) Check(ctx context.Context, background context.Context) (State, error) {
	st, err := s.refresh(ctx)
	if err != nil || st.Updating {
		return st, err
	}
	now := st.CheckedAt
	w, err := s.Window(ctx)
	if err != nil {
		return st, err
	}
	failed, err := s.failed(ctx, st.Newest)
	if err != nil {
		return st, err
	}
	switch {
	case st.Unreachable != "":
		return st, s.flags.Raise(ctx, FlagSubject, flags.Attention,
			"Lanvoy cannot reach its repository, so it cannot check for updates: "+st.Unreachable)
	case st.Refused != "":
		if opened := windowOpened(w, now); w.Contains(now) && !opened.Equal(s.refusedIn) {
			s.refusedIn = opened
			if err := s.record(ctx, Outcome{At: now, From: st.Installed, To: st.Installed, Kind: Fix, Reason: "the repository was refused: " + st.Refused}, "refused"); err != nil {
				return st, err
			}
		}
		return st, s.flags.Raise(ctx, FlagSubject, flags.ActNow,
			"Lanvoy's repository was refused, so no update installs: "+st.Refused)
	case st.Kind == "":
		// Up to date: nothing to act on, even after an update undone.
		return st, s.flags.Clear(ctx, FlagSubject)
	case failed != "":
		return st, s.flags.Raise(ctx, FlagSubject, flags.ActNow,
			fmt.Sprintf("The update to %s failed and was undone: %s. No update installs until a newer one is published.", st.Newest, failed))
	case st.Kind == Feature:
		return st, s.flags.Raise(ctx, FlagSubject, flags.ActNow,
			fmt.Sprintf("A feature update to %s waits for an admin; fixes published after it wait too.", st.Newest))
	}
	// A fix: nothing to act on, since it installs within the window.
	if err := s.flags.Clear(ctx, FlagSubject); err != nil {
		return st, err
	}
	if w.Contains(now) {
		go s.install(background, st)
	}
	return st, nil
}

// refresh records what updates the helper finished, then asks it which
// version is installed and which is the newest, unless an update runs.
func (s *Service) refresh(ctx context.Context) (State, error) {
	if _, err := s.RecordOutcomes(ctx); err != nil {
		return State{}, err
	}
	if st := s.State(); st.Updating {
		// The helper's apt holds the package database; its outcome, once
		// recorded, brings a new check.
		return st, nil
	}
	var reply Reply
	if err := s.ask(ctx, Request{Action: "check"}, func(r Reply) error {
		reply = r
		return nil
	}); err != nil {
		return State{}, err
	}
	s.mu.Lock()
	s.state = State{Installed: reply.Installed, Newest: reply.Candidate, CheckedAt: s.now(), Refused: reply.Refused, Unreachable: reply.Unreachable}
	if reply.Candidate != "" && reply.Candidate != reply.Installed {
		s.state.Kind = KindOf(reply.Installed, reply.Candidate)
	}
	st := s.state
	s.mu.Unlock()
	s.changed()
	return st, nil
}

// Apply installs the newest version at once, at the request of an admin,
// within the window or not: a fix or a feature update. version is the one
// the admin saw; it must still be the newest.
func (s *Service) Apply(ctx, background context.Context, person int64, version string) error {
	st, err := s.refresh(ctx)
	if err != nil {
		return err
	}
	switch {
	case st.Updating:
		return Refusal("an update runs already")
	case st.Unreachable != "":
		return Refusal("the repository cannot be reached: " + st.Unreachable)
	case st.Refused != "":
		return Refusal("the repository was refused: " + st.Refused)
	case st.Kind == "":
		return Refusal(fmt.Sprintf("nothing to apply: %s is installed, the newest", st.Installed))
	case st.Newest != version:
		return Refusal(fmt.Sprintf("the newest version is now %s, not %s", st.Newest, version))
	}
	failed, err := s.failed(ctx, st.Newest)
	if err != nil {
		return err
	}
	if failed != "" {
		return Refusal(fmt.Sprintf("the update to %s failed and was undone: %s; the next version published replaces it", st.Newest, failed))
	}
	release, err := s.engine.Hold(ctx)
	if errors.Is(err, changes.ErrBusy) {
		return Refusal("a change or an update runs; apply the update once it ends")
	}
	if err != nil {
		return err
	}
	go func() {
		defer release()
		s.installHeld(background, st, person)
	}()
	return nil
}

// windowOpened returns when the window holding now opened.
func windowOpened(w Window, now time.Time) time.Time {
	for _, day := range []time.Time{now.UTC(), now.UTC().Add(-24 * time.Hour)} {
		opens := time.Date(day.Year(), day.Month(), day.Day(), w.StartHour, 0, 0, 0, time.UTC)
		if !now.Before(opens) && now.Before(opens.Add(WindowLength)) {
			return opens
		}
	}
	return time.Time{}
}

// failed returns why the update to version failed, if it was tried and
// undone: Lanvoy does not try it again.
func (s *Service) failed(ctx context.Context, version string) (string, error) {
	var reason string
	err := s.db.QueryRow(ctx, `
		SELECT reason FROM history.updates WHERE to_version = $1 AND outcome = 'failed' ORDER BY id DESC LIMIT 1`, version).Scan(&reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return reason, err
}

// install installs a fix within the window: it holds Lanvoy so no change
// starts, unless one runs, which the next check waits for.
func (s *Service) install(ctx context.Context, st State) {
	release, err := s.engine.Hold(ctx)
	if errors.Is(err, changes.ErrBusy) {
		return // A change runs; the next check tries again.
	}
	if err != nil {
		_ = s.flags.Raise(ctx, FlagSubject, flags.ActNow, fmt.Sprintf("The update to %s waits: %v.", st.Newest, err))
		return
	}
	defer release()
	s.installHeld(ctx, st, 0)
}

// installHeld installs an update, at the request of person or of no one,
// while Lanvoy is held: it backs up, and hands the rest to the helper,
// which outlives Lanvoy's restart.
func (s *Service) installHeld(ctx context.Context, st State, person int64) {
	s.setInstalling(true)
	defer s.setInstalling(false)
	if _, err := s.backups.BackUp(ctx, person); err != nil {
		_ = s.flags.Raise(ctx, FlagSubject, flags.ActNow,
			fmt.Sprintf("The update to %s waits: the backup before it failed: %v.", st.Newest, err))
		return
	}
	// The helper restarts Lanvoy, which ends this process, and records the
	// outcome itself; an answer here means the update failed before it
	// changed anything.
	err := s.ask(ctx, Request{Action: "update", From: st.Installed, To: st.Newest, Kind: st.Kind, StartedBy: person}, func(Reply) error { return nil })
	if err != nil {
		_ = s.flags.Raise(ctx, FlagSubject, flags.ActNow, fmt.Sprintf("The update to %s could not start: %v.", st.Newest, err))
	}
}

func (s *Service) setInstalling(on bool) {
	s.mu.Lock()
	s.installing = on
	s.mu.Unlock()
	s.changed()
}

// Run checks for updates every CheckInterval until ctx ends, and checks
// again as soon as the helper finishes an update.
func (s *Service) Run(ctx context.Context) {
	checks := time.NewTicker(CheckInterval)
	defer checks.Stop()
	outcomes := time.NewTicker(OutcomeInterval)
	defer outcomes.Stop()
	_, _ = s.Check(ctx, ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-checks.C:
			_, _ = s.Check(ctx, ctx)
		case <-outcomes.C:
			if n, _ := s.RecordOutcomes(ctx); n > 0 {
				_, _ = s.Check(ctx, ctx)
			}
		}
	}
}

// RecordOutcomes enters in the history the updates the helper finished,
// raises the flag for one undone, and returns how many it entered.
func (s *Service) RecordOutcomes(ctx context.Context) (int, error) {
	s.recording.Lock()
	defer s.recording.Unlock()
	files, err := filepath.Glob(filepath.Join(s.opts.Outcomes, "*.json"))
	if err != nil {
		return 0, err
	}
	sort.Strings(files)
	for n, file := range files {
		data, err := os.ReadFile(file) //nolint:gosec // The helper's own folder.
		if err != nil {
			return n, err
		}
		var o Outcome
		if err := json.Unmarshal(data, &o); err != nil {
			return n, fmt.Errorf("read %s: %w", file, err)
		}
		outcome := "succeeded"
		if !o.Succeeded {
			outcome = "failed"
		}
		if err := s.record(ctx, o, outcome); err != nil {
			return n, err
		}
		if !o.Succeeded {
			if err := s.flags.Raise(ctx, FlagSubject, flags.ActNow,
				fmt.Sprintf("The update to %s failed and was undone: %s. No update installs until a newer one is published.", o.To, o.Reason)); err != nil {
				return n, err
			}
		}
		if err := os.Remove(file); err != nil {
			return n, err
		}
	}
	if len(files) > 0 {
		s.changed()
	}
	return len(files), nil
}

func (s *Service) record(ctx context.Context, o Outcome, outcome string) error {
	var startedBy *int64
	if o.StartedBy != 0 {
		startedBy = &o.StartedBy
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO history.updates (started_by, from_version, to_version, kind, outcome, reason)
		VALUES ($1, $2, $3, $4, $5, $6)`, startedBy, o.From, o.To, o.Kind, outcome, o.Reason)
	if err != nil {
		return fmt.Errorf("record the update: %w", err)
	}
	return nil
}

// Entry is an update, as the history holds it.
type Entry struct {
	At        time.Time
	StartedBy string // Who applied it; empty within the window.
	From      string
	To        string
	Kind      string
	Outcome   string
	Reason    string
}

// Recent lists the latest updates, newest first.
func (s *Service) Recent(ctx context.Context, limit int) ([]Entry, error) {
	rows, err := s.db.Query(ctx, `
		SELECT u.recorded_at, coalesce(p.name, ''), u.from_version, u.to_version, u.kind, u.outcome, u.reason
		FROM history.updates u LEFT JOIN accounts.people p ON p.id = u.started_by
		ORDER BY u.id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Entry, error) {
		var e Entry
		err := row.Scan(&e.At, &e.StartedBy, &e.From, &e.To, &e.Kind, &e.Outcome, &e.Reason)
		return e, err
	})
}
