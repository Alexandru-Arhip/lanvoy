package changes

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	// ErrPreviewChanged means the action no longer expands into the steps
	// and effects its preview showed. The engineer needs a new preview.
	ErrPreviewChanged = errors.New("the change no longer matches its preview; preview it again")

	// ErrAlreadyStarted means a change was started before; it can only be
	// retried.
	ErrAlreadyStarted = errors.New("the change has already started")

	// ErrNotRetryable means only a failed or interrupted change can be
	// retried.
	ErrNotRetryable = errors.New("only a failed or interrupted change can be retried")
)

// LockedError means a running change holds one of the targets.
type LockedError struct {
	Target    string
	ChangeID  int64
	StartedBy int64
}

func (e *LockedError) Error() string {
	return fmt.Sprintf("%s is locked by change %d, which person %d started", e.Target, e.ChangeID, e.StartedBy)
}

// Start runs a previewed change, step by step, until it succeeds or a step
// stops it, and returns its report.
func (e *Engine) Start(ctx context.Context, changeID, startedBy int64) (Report, error) {
	run, err := e.Begin(ctx, changeID, startedBy)
	if err != nil {
		return Report{}, err
	}
	return run.Execute(ctx)
}

// Retry runs a failed or interrupted change again from the step it stopped
// at, once the cause is fixed. A step whose work is already done finds it so
// and moves on.
func (e *Engine) Retry(ctx context.Context, changeID, startedBy int64) (Report, error) {
	run, err := e.BeginRetry(ctx, changeID, startedBy)
	if err != nil {
		return Report{}, err
	}
	return run.Execute(ctx)
}

// Execution is a run that has begun: its checks passed, it is recorded, and
// its targets are locked until Execute ends. Splitting the two lets a caller
// answer a refusal at once and run the steps in the background.
type Execution struct {
	e        *Engine
	changeID int64
	attempt  int
	steps    []Step
	from     int
}

// ChangeID returns the change the run belongs to.
func (r *Execution) ChangeID() int64 {
	return r.changeID
}

// Begin makes every check before a previewed change runs, records the run
// and locks its targets.
func (e *Engine) Begin(ctx context.Context, changeID, startedBy int64) (*Execution, error) {
	stored, err := e.load(ctx, e.db, changeID)
	if err != nil {
		return nil, err
	}
	if stored.report.State != Previewed {
		return nil, ErrAlreadyStarted
	}
	return e.begin(ctx, stored, startedBy, 1)
}

// BeginRetry is Begin for a failed or interrupted change, from the step it
// stopped at.
func (e *Engine) BeginRetry(ctx context.Context, changeID, startedBy int64) (*Execution, error) {
	stored, err := e.load(ctx, e.db, changeID)
	if err != nil {
		return nil, err
	}
	if stored.report.State != Failed && stored.report.State != Interrupted {
		return nil, ErrNotRetryable
	}
	return e.begin(ctx, stored, startedBy, stored.report.stoppedAt())
}

// startUnlessHeld locks a change's targets unless Lanvoy is held for an
// update.
func (e *Engine) startUnlessHeld(ctx context.Context, lock func() error) error {
	e.starting.Lock()
	defer e.starting.Unlock()
	if e.held {
		return ErrHeld
	}
	if e.gate != nil {
		if err := e.gate(ctx); err != nil {
			return err
		}
	}
	return lock()
}

// begin checks the approval and the preview again, then records the run and
// locks the targets.
func (e *Engine) begin(ctx context.Context, stored storedChange, startedBy int64, from int) (*Execution, error) {
	changeID := stored.preview.ChangeID
	if len(stored.preview.ApprovalReasons) > 0 && stored.report.Approval == nil {
		return nil, ErrNeedsApproval
	}
	action, steps, err := e.expand(ctx, stored.kind, stored.parameters)
	if err != nil {
		return nil, err
	}
	if !samePreview(stored.preview, action, describe(steps)) {
		return nil, ErrPreviewChanged
	}
	// The scopes may have changed since the preview: a reason it did not show
	// was not approved.
	scope, err := e.scopeReasons(ctx, stored.report.RequestedBy, scopeTargets(action))
	if err != nil {
		return nil, err
	}
	for _, r := range scope {
		if !slices.Contains(stored.scopeReasons, r) {
			return nil, ErrPreviewChanged
		}
	}
	attempt := len(stored.report.Runs) + 1
	if err := e.startUnlessHeld(ctx, func() error {
		return e.lock(ctx, changeID, attempt, startedBy, action.Targets())
	}); err != nil {
		return nil, err
	}
	e.notify(changeID)
	return &Execution{e: e, changeID: changeID, attempt: attempt, steps: steps, from: from}, nil
}

// Execute runs the steps and returns the change's report. The locks go when
// it ends, however it ends.
func (r *Execution) Execute(ctx context.Context) (Report, error) {
	e, changeID, attempt := r.e, r.changeID, r.attempt
	defer func() {
		_, _ = e.db.Exec(context.WithoutCancel(ctx),
			"DELETE FROM engine.locks WHERE change_id = $1 AND attempt = $2", changeID, attempt)
		_, _ = e.db.Exec(context.WithoutCancel(ctx), "DELETE FROM engine.step_progress WHERE change_id = $1", changeID)
		e.notify(changeID)
	}()

	// Steps learn which change they belong to, to record it.
	ctx = context.WithValue(ctx, changeKey{}, changeID)
	for i := r.from - 1; i < len(r.steps); i++ {
		position := i + 1
		ctx := context.WithValue(ctx, progressKey{}, func(note string) {
			_, _ = e.db.Exec(context.WithoutCancel(ctx), `
				INSERT INTO engine.step_progress (change_id, position, note, noted_at) VALUES ($1, $2, $3, now())
				ON CONFLICT (change_id, position) DO UPDATE SET note = EXCLUDED.note, noted_at = EXCLUDED.noted_at`,
				changeID, position, note)
			e.notify(changeID)
		})
		var outcome string
		ctx = context.WithValue(ctx, outcomeKey{}, func(note string) { outcome = note })
		if ctx.Err() != nil {
			// Lanvoy is stopping between steps: the next one never starts.
			if err := e.record(ctx, changeID, attempt, position, "interrupted", "Lanvoy stopped before the step started"); err != nil {
				return Report{}, err
			}
			break
		}
		if err := e.record(ctx, changeID, attempt, position, "started", ""); err != nil {
			return Report{}, err
		}
		alreadyDone, stepErr := runStep(ctx, r.steps[i])
		event, reason := "succeeded", ""
		switch {
		case stepErr != nil && ctx.Err() != nil:
			event, reason = "interrupted", "Lanvoy stopped while the step ran: "+stepErr.Error()
		case stepErr != nil:
			event, reason = "failed", stepErr.Error()
		case alreadyDone:
			event = "already_done"
		default:
			reason = outcome
		}
		if err := e.record(ctx, changeID, attempt, position, event, reason); err != nil {
			return Report{}, err
		}
		if stepErr != nil {
			break
		}
	}
	return e.Report(context.WithoutCancel(ctx), changeID)
}

// lock records the run and locks its targets, or records nothing when a
// running change holds one of them.
func (e *Engine) lock(ctx context.Context, changeID int64, attempt int, startedBy int64, targets []string) error {
	var locked *LockedError
	err := pgx.BeginFunc(ctx, e.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			"INSERT INTO history.change_runs (change_id, attempt, started_by) VALUES ($1, $2, $3)",
			changeID, attempt, startedBy); err != nil {
			return err
		}
		for _, target := range targets {
			tag, err := tx.Exec(ctx, `
				INSERT INTO engine.locks (target, change_id, attempt) VALUES ($1, $2, $3)
				ON CONFLICT (target) DO NOTHING`, target, changeID, attempt)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 1 {
				continue
			}
			locked = &LockedError{Target: target}
			if err := tx.QueryRow(ctx, `
				SELECT l.change_id, r.started_by
				FROM engine.locks l JOIN history.change_runs r USING (change_id, attempt)
				WHERE l.target = $1`, target).Scan(&locked.ChangeID, &locked.StartedBy); err != nil &&
				!errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			return locked
		}
		return nil
	})

	var pgErr *pgconn.PgError
	switch {
	case locked != nil:
		return locked
	case errors.As(err, &pgErr) && pgErr.ConstraintName == "change_runs_pkey":
		// Another run of the same change began first.
		return ErrAlreadyStarted
	case err != nil:
		return fmt.Errorf("begin the run: %w", err)
	}
	return nil
}

// record writes a step's event as it happens, even while Lanvoy stops.
func (e *Engine) record(ctx context.Context, changeID int64, attempt, position int, event, reason string) error {
	_, err := e.db.Exec(context.WithoutCancel(ctx), `
		INSERT INTO history.step_events (change_id, attempt, position, event, reason)
		VALUES ($1, $2, $3, $4, $5)`, changeID, attempt, position, event, reason)
	if err != nil {
		return fmt.Errorf("record step %d of change %d: %w", position, changeID, err)
	}
	e.notify(changeID)
	return nil
}

// runStep checks the state before acting, acts, and checks the result. A
// step that panics fails rather than taking Lanvoy down.
func runStep(ctx context.Context, step Step) (alreadyDone bool, err error) {
	defer func() {
		if p := recover(); p != nil {
			alreadyDone, err = false, fmt.Errorf("the step panicked: %v", p)
		}
	}()
	done, err := step.Done(ctx)
	if err != nil {
		return false, fmt.Errorf("check before acting: %w", err)
	}
	if done {
		return true, nil
	}
	if err := step.Do(ctx); err != nil {
		return false, err
	}
	if err := step.Check(ctx); err != nil {
		return false, fmt.Errorf("check after acting: %w", err)
	}
	return false, nil
}

// Recover runs when the core starts, before any change. A step that was
// running when Lanvoy stopped without finishing it is marked as interrupted,
// and every lock goes, since no change runs any more. Nothing resumes on its
// own: the infrastructure may have changed while Lanvoy was down.
//
// Only one core may use a database, or Recover would interrupt the other's
// changes.
func (e *Engine) Recover(ctx context.Context) error {
	return pgx.BeginFunc(ctx, e.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO history.step_events (change_id, attempt, position, event, reason)
			SELECT s.change_id, s.attempt, s.position, 'interrupted', 'Lanvoy stopped while the step ran'
			FROM history.step_events s
			WHERE s.event = 'started'
			  AND NOT EXISTS (
			      SELECT FROM history.step_events later
			      WHERE later.change_id = s.change_id AND later.attempt = s.attempt
			        AND later.position = s.position AND later.id > s.id)`); err != nil {
			return fmt.Errorf("mark interrupted steps: %w", err)
		}
		if _, err := tx.Exec(ctx, "DELETE FROM engine.locks"); err != nil {
			return fmt.Errorf("clear the locks: %w", err)
		}
		return nil
	})
}

type changeKey struct{}

// ChangeID returns the change whose step runs with ctx, if any.
func ChangeID(ctx context.Context) (int64, bool) {
	id, ok := ctx.Value(changeKey{}).(int64)
	return id, ok
}

type outcomeKey struct{}

// Outcome has the step that runs with ctx say what it did, which the
// change's report keeps beside its success, as a wipe names the method used
// for each disk. Outside a running step it does nothing.
func Outcome(ctx context.Context, note string) {
	if say, ok := ctx.Value(outcomeKey{}).(func(string)); ok {
		say(note)
	}
}

type progressKey struct{}

// Progress has the step that runs with ctx say where it stands, as a long
// step does; the change's report shows the last note until the step ends.
// Outside a running step it does nothing.
func Progress(ctx context.Context, note string) {
	if say, ok := ctx.Value(progressKey{}).(func(string)); ok {
		say(note)
	}
}
