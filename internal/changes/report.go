package changes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/names"
)

// State is where a change stands.
type State string

// A change's states.
const (
	Previewed   State = "previewed"
	Running     State = "running"
	Succeeded   State = "succeeded"
	Failed      State = "failed"
	Interrupted State = "interrupted"
)

// Result is what became of a step.
type Result string

// A step's results.
const (
	NotRun      Result = "not run"
	InProgress  Result = "running"
	AlreadyDone Result = "already done"
	Done        Result = "succeeded"
	StepFailed  Result = "failed"
	Cut         Result = "interrupted"
)

// ErrNoChange means no change has the given id.
var ErrNoChange = errors.New("no such change")

// Report is the account of a change: each step with its result and, for a
// stopped change, the step that failed, why, and the steps not run.
type Report struct {
	ChangeID    int64
	RequestedBy int64
	State       State

	// Undoes names the change this one undoes, or is zero.
	Undoes int64

	// ApprovalReasons says why the change needs approval, and Approval
	// holds it once given.
	ApprovalReasons []string
	Approval        *Approval

	Runs  []Run
	Steps []StepReport
}

// Run is one run of a change: the first, or a retry.
type Run struct {
	Attempt   int
	StartedBy int64
	StartedAt time.Time
}

// StepReport is a step with what became of it in the latest run that
// reached it.
type StepReport struct {
	PlannedStep
	Result Result
	Reason string
	// Progress is what a running step last said of where it stands.
	Progress string
}

// Report returns the account of a change.
func (e *Engine) Report(ctx context.Context, changeID int64) (Report, error) {
	stored, err := e.load(ctx, e.db, changeID)
	if err != nil {
		return Report{}, err
	}
	r := stored.report
	var texts []*string
	for i := range r.Steps {
		texts = append(texts, stepTexts(&r.Steps[i].PlannedStep)...)
		texts = append(texts, &r.Steps[i].Reason, &r.Steps[i].Progress)
	}
	for i := range r.ApprovalReasons {
		texts = append(texts, &r.ApprovalReasons[i])
	}
	return r, names.Fill(ctx, e.db, texts...)
}

// storedChange is a change as the record holds it.
type storedChange struct {
	kind       string
	parameters json.RawMessage
	preview    Preview
	report     Report
	// scopeReasons are the reasons the scopes gave at the preview.
	scopeReasons []string
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// load reads a change, its steps, runs and events, and works out its report.
func (e *Engine) load(ctx context.Context, db querier, changeID int64) (storedChange, error) {
	c := storedChange{report: Report{ChangeID: changeID}}
	c.preview.ChangeID = changeID
	err := db.QueryRow(ctx,
		"SELECT action, parameters, targets, access, requested_by, coalesce(undoes, 0), scope_reasons FROM history.changes WHERE id = $1", changeID).Scan(
		&c.kind, &c.parameters, &c.preview.Targets, &c.preview.Access, &c.report.RequestedBy, &c.report.Undoes, &c.scopeReasons)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedChange{}, ErrNoChange
	}
	if err != nil {
		return storedChange{}, fmt.Errorf("read change %d: %w", changeID, err)
	}

	rows, err := db.Query(ctx, `
		SELECT position, name, stops, destroys, undoable, reverts
		FROM history.change_steps WHERE change_id = $1 ORDER BY position`, changeID)
	if err != nil {
		return storedChange{}, fmt.Errorf("read the steps of change %d: %w", changeID, err)
	}
	c.preview.Steps, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (PlannedStep, error) {
		var s PlannedStep
		err := row.Scan(&s.Position, &s.Name, &s.Effects.Stops, &s.Effects.Destroys, &s.Effects.Undoable, &s.Effects.Reverts)
		return s, err
	})
	if err != nil {
		return storedChange{}, fmt.Errorf("read the steps of change %d: %w", changeID, err)
	}

	c.preview.Undoes = c.report.Undoes
	c.preview.ApprovalReasons = append(approvalReasons(c.preview.Access, c.preview.Targets, c.preview.Steps), c.scopeReasons...)
	c.report.ApprovalReasons = c.preview.ApprovalReasons
	var approval Approval
	err = db.QueryRow(ctx, `
		SELECT approved_by, recorded_at, self_approval, reason
		FROM history.approvals WHERE change_id = $1`, changeID).Scan(
		&approval.ApprovedBy, &approval.ApprovedAt, &approval.SelfApproval, &approval.Reason)
	switch {
	case err == nil:
		c.report.Approval = &approval
	case !errors.Is(err, pgx.ErrNoRows):
		return storedChange{}, fmt.Errorf("read the approval of change %d: %w", changeID, err)
	}

	rows, err = db.Query(ctx, `
		SELECT attempt, started_by, recorded_at
		FROM history.change_runs WHERE change_id = $1 ORDER BY attempt`, changeID)
	if err != nil {
		return storedChange{}, fmt.Errorf("read the runs of change %d: %w", changeID, err)
	}
	c.report.Runs, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Run, error) {
		var r Run
		err := row.Scan(&r.Attempt, &r.StartedBy, &r.StartedAt)
		return r, err
	})
	if err != nil {
		return storedChange{}, fmt.Errorf("read the runs of change %d: %w", changeID, err)
	}

	c.report.Steps = make([]StepReport, len(c.preview.Steps))
	for i, s := range c.preview.Steps {
		c.report.Steps[i] = StepReport{PlannedStep: s, Result: NotRun}
	}
	rows, err = db.Query(ctx, `
		SELECT position, event, reason
		FROM history.step_events WHERE change_id = $1 ORDER BY id`, changeID)
	if err != nil {
		return storedChange{}, fmt.Errorf("read the progress of change %d: %w", changeID, err)
	}
	var position int
	var event, reason string
	_, err = pgx.ForEachRow(rows, []any{&position, &event, &reason}, func() error {
		step := &c.report.Steps[position-1]
		step.Result, step.Reason = results[event], reason
		return nil
	})
	if err != nil {
		return storedChange{}, fmt.Errorf("read the progress of change %d: %w", changeID, err)
	}
	rows, err = db.Query(ctx, "SELECT position, note FROM engine.step_progress WHERE change_id = $1", changeID)
	if err != nil {
		return storedChange{}, fmt.Errorf("read the progress of change %d: %w", changeID, err)
	}
	var note string
	_, err = pgx.ForEachRow(rows, []any{&position, &note}, func() error {
		if step := &c.report.Steps[position-1]; step.Result == InProgress {
			step.Progress = note
		}
		return nil
	})
	if err != nil {
		return storedChange{}, fmt.Errorf("read the progress of change %d: %w", changeID, err)
	}

	c.report.State = state(c.report)
	return c, nil
}

// results maps each recorded event to the step result it leaves.
var results = map[string]Result{
	"started":      InProgress,
	"already_done": AlreadyDone,
	"succeeded":    Done,
	"failed":       StepFailed,
	"interrupted":  Cut,
}

// state works out where a change stands from its runs and its steps.
func state(r Report) State {
	if len(r.Runs) == 0 {
		return Previewed
	}
	finished := true
	for _, s := range r.Steps {
		switch s.Result {
		case StepFailed:
			return Failed
		case Cut:
			return Interrupted
		case NotRun, InProgress:
			finished = false
		case AlreadyDone, Done:
		}
	}
	if finished {
		return Succeeded
	}
	return Running
}

// stoppedAt returns the position of the step a stopped change stopped at.
func (r Report) stoppedAt() int {
	for _, s := range r.Steps {
		if s.Result == StepFailed || s.Result == Cut {
			return s.Position
		}
	}
	return 0
}
