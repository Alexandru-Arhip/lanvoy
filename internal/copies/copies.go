// Package copies reaches the copies of a replaced name beyond the record's
// rows, as design/concepts/security.md describes under "Personal data": the
// database's files and write-ahead log, the update snapshots, the backups
// and the export. Each is a step of the replacement.
package copies

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Alexandru-Arhip/lanvoy/internal/backups"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// Tables are the tables that hold people's names and user names, which the
// replacement rewrites whole.
const Tables = "accounts.people, accounts.accounts, accounts.account_requests, accounts.ssh_keys, accounts.key_lines, live.machine_accounts, live.machines"

// Snapshots are the update snapshots of the Lanvoy machine.
type Snapshots interface {
	// Snapshots reports whether the machine takes them.
	Snapshots() bool
	DeleteSnapshots(ctx context.Context, before time.Time) error
}

// Backups are Lanvoy's backups.
type Backups interface {
	Current(ctx context.Context) (backups.DestinationInfo, error)
	Oldest(ctx context.Context, before time.Time) (backups.Entry, bool, error)
	BackUp(ctx context.Context, person int64) (backups.Entry, error)
}

// Export is the daily export of the documentation.
type Export interface {
	Enabled(ctx context.Context) (string, bool, error)
	ExportFresh(ctx context.Context) error
}

// Service gives the replacement its steps for the copies.
type Service struct {
	db        *pgxpool.Pool
	snapshots Snapshots
	backups   Backups
	export    Export
}

// New returns a Service on the record in db, connected as the core's role.
// Any of the others may be nil, which reaches none of that copy.
func New(db *pgxpool.Pool, snapshots Snapshots, b Backups, e Export) *Service {
	return &Service{db: db, snapshots: snapshots, backups: b, export: e}
}

// CopySteps returns the steps that reach the copies, once person's name is
// replaced at the request of by. They are the same however far a run got,
// so a retry finds them again.
func (s *Service) CopySteps(ctx context.Context, person, by int64) ([]changes.Step, error) {
	replaced, err := s.replacedAt(ctx, person)
	if err != nil {
		return nil, err
	}
	// The backups written before the replacement keep the name; the oldest
	// is named, which no later backup changes.
	before := time.Now()
	if !replaced.IsZero() {
		before = replaced
	}
	rewrite := &rewriteStep{s: s}
	if s.backups != nil {
		oldest, ok, err := s.backups.Oldest(ctx, before)
		if err != nil {
			return nil, err
		}
		if ok {
			rewrite.oldest = &oldest
		}
	}
	steps := []changes.Step{rewrite}
	if s.snapshots != nil && s.snapshots.Snapshots() {
		steps = append(steps, &snapshotsStep{s: s, person: person})
	}
	if s.backups != nil {
		switch d, err := s.backups.Current(ctx); {
		case err == nil:
			steps = append(steps, &backupStep{s: s, person: person, by: by, destination: d})
		case !errors.Is(err, backups.ErrNoDestination):
			return nil, err
		}
	}
	if s.export != nil {
		place, enabled, err := s.export.Enabled(ctx)
		if err != nil {
			return nil, err
		}
		if enabled {
			steps = append(steps, &exportStep{s: s, place: place})
		}
	}
	return steps, nil
}

// replacedAt is when person's name was replaced; zero before.
func (s *Service) replacedAt(ctx context.Context, person int64) (time.Time, error) {
	var at *time.Time
	if err := s.db.QueryRow(ctx, "SELECT replaced_at FROM accounts.people WHERE id = $1", person).Scan(&at); err != nil {
		return time.Time{}, err
	}
	if at == nil {
		return time.Time{}, nil
	}
	return *at, nil
}

// rewriteStep rewrites the tables that held the name, so no old version of
// a row stays in their files, then switches the write-ahead log and forces
// a checkpoint, so the files that hold it are recycled.
type rewriteStep struct {
	s      *Service
	oldest *backups.Entry // The oldest backup written before, if any.
}

func (st *rewriteStep) Name() string {
	name := "Rewrite the tables that held the name, so it leaves the database's files, then switch the write-ahead log and force a checkpoint, " +
		"so it leaves the log once its files are recycled"
	if st.oldest != nil {
		name += fmt.Sprintf(". The backups written before keep the name until the company's retention removes them; the oldest is %s in %s at %s, from %s",
			st.oldest.Object, st.oldest.Bucket, st.oldest.Endpoint, st.oldest.At.UTC().Format("2 January 2006"))
	}
	return name
}

func (st *rewriteStep) Effects() changes.Effects { return changes.Effects{} }

// Done: a rewrite leaves nothing to tell it by, and doing it again is
// harmless.
func (st *rewriteStep) Done(context.Context) (bool, error) { return false, nil }

// Do runs each statement apart: VACUUM refuses a transaction.
func (st *rewriteStep) Do(ctx context.Context) error {
	for _, statement := range []string{"VACUUM (FULL) " + Tables, "SELECT pg_switch_wal()", "CHECKPOINT"} {
		if _, err := st.s.db.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	return nil
}

func (st *rewriteStep) Check(context.Context) error { return nil }

// snapshotsStep deletes the update snapshots taken before the replacement:
// each holds the record as it was.
type snapshotsStep struct {
	s      *Service
	person int64
}

func (st *snapshotsStep) Name() string {
	return "Delete the update snapshots of the Lanvoy machine taken before the replacement, except the one it runs from"
}

// Effects: an update taken back returns to its own snapshot, which the
// replacement does not reach; the older ones go for good.
func (st *snapshotsStep) Effects() changes.Effects {
	return changes.Effects{Destroys: []string{"the update snapshots taken before the replacement"}}
}

func (st *snapshotsStep) Done(context.Context) (bool, error) { return false, nil }

func (st *snapshotsStep) Do(ctx context.Context) error {
	at, err := st.s.replacedAt(ctx, st.person)
	if err != nil {
		return err
	}
	if at.IsZero() {
		return errors.New("the name is not replaced yet")
	}
	return st.s.snapshots.DeleteSnapshots(ctx, at)
}

func (st *snapshotsStep) Check(context.Context) error { return nil }

// backupStep takes a fresh backup, which holds the label alone.
type backupStep struct {
	s           *Service
	person, by  int64
	destination backups.DestinationInfo
}

func (st *backupStep) Name() string {
	return fmt.Sprintf("Take a fresh backup to %s at %s", st.destination.Bucket, st.destination.Endpoint)
}

func (st *backupStep) Effects() changes.Effects { return changes.Effects{} }

// Done: a backup written since the replacement holds the label already.
func (st *backupStep) Done(ctx context.Context) (bool, error) {
	at, err := st.s.replacedAt(ctx, st.person)
	if err != nil || at.IsZero() {
		return false, err
	}
	var done bool
	err = st.s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM history.backups WHERE outcome = 'succeeded' AND recorded_at > $1)", at).Scan(&done)
	return done, err
}

func (st *backupStep) Do(ctx context.Context) error {
	_, err := st.s.backups.BackUp(ctx, st.by)
	return err
}

func (st *backupStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = errors.New("no backup since the replacement succeeded")
	}
	return err
}

// exportStep writes a fresh export and removes the earlier ones Lanvoy
// wrote, which hold the name.
type exportStep struct {
	s     *Service
	place string
}

func (st *exportStep) Name() string {
	return fmt.Sprintf("Write a fresh export of the documentation to %s, and remove the earlier exports Lanvoy wrote there", st.place)
}

// Effects: the earlier exports go for good.
func (st *exportStep) Effects() changes.Effects {
	return changes.Effects{Destroys: []string{"the earlier exports of the documentation at " + st.place}}
}

func (st *exportStep) Done(context.Context) (bool, error) { return false, nil }

func (st *exportStep) Do(ctx context.Context) error { return st.s.export.ExportFresh(ctx) }

func (st *exportStep) Check(context.Context) error { return nil }
