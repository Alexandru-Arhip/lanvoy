package changes

import (
	"context"
	"errors"
	"fmt"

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
	stored, err := e.load(ctx, e.db, changeID)
	if err != nil {
		return Report{}, err
	}
	if stored.report.State != Previewed {
		return Report{}, ErrAlreadyStarted
	}
	return e.run(ctx, stored, startedBy, 1)
}

// Retry runs a failed or interrupted change again from the step it stopped
// at, once the cause is fixed. A step whose work is already done finds it so
// and moves on.
func (e *Engine) Retry(ctx context.Context, changeID, startedBy int64) (Report, error) {
	stored, err := e.load(ctx, e.db, changeID)
	if err != nil {
		return Report{}, err
	}
	if stored.report.State != Failed && stored.report.State != Interrupted {
		return Report{}, ErrNotRetryable
	}
	return e.run(ctx, stored, startedBy, stored.report.stoppedAt())
}

// run checks the preview again, locks the targets, and runs the steps from
// the given position.
func (e *Engine) run(ctx context.Context, stored storedChange, startedBy int64, from int) (Report, error) {
	changeID := stored.preview.ChangeID
	if len(stored.preview.ApprovalReasons) > 0 && stored.report.Approval == nil {
		return Report{}, ErrNeedsApproval
	}
	action, steps, err := e.expand(ctx, stored.kind, stored.parameters)
	if err != nil {
		return Report{}, err
	}
	targets := action.Targets()
	if !samePreview(stored.preview, action, describe(steps)) {
		return Report{}, ErrPreviewChanged
	}

	attempt := len(stored.report.Runs) + 1
	if err := e.begin(ctx, changeID, attempt, startedBy, targets); err != nil {
		return Report{}, err
	}
	// The locks go when the run ends, however it ends.
	defer func() {
		_, _ = e.db.Exec(context.WithoutCancel(ctx),
			"DELETE FROM engine.locks WHERE change_id = $1 AND attempt = $2", changeID, attempt)
	}()

	// Steps learn which change they belong to, to record it.
	ctx = context.WithValue(ctx, changeKey{}, changeID)
	for i := from - 1; i < len(steps); i++ {
		position := i + 1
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
		alreadyDone, stepErr := runStep(ctx, steps[i])
		event, reason := "succeeded", ""
		switch {
		case stepErr != nil && ctx.Err() != nil:
			event, reason = "interrupted", "Lanvoy stopped while the step ran: "+stepErr.Error()
		case stepErr != nil:
			event, reason = "failed", stepErr.Error()
		case alreadyDone:
			event = "already_done"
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

// begin records the run and locks its targets, or records nothing when a
// running change holds one of them.
func (e *Engine) begin(ctx context.Context, changeID int64, attempt int, startedBy int64, targets []string) error {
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
