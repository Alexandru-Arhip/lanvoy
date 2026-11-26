package changes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Approvers says who may approve a change and confirms their second factor.
// access.Service is one.
type Approvers interface {
	// MayApprove reports whether a person may approve a change on targets:
	// an active admin whose scopes cover them.
	MayApprove(ctx context.Context, personID int64, targets []string) (bool, error)
	// ScopeReasons says why a change on targets needs approval beyond its
	// effects: it reaches outside its requester's scopes, or onto a machine
	// that asks approval for every change.
	ScopeReasons(ctx context.Context, requester int64, targets []string) ([]string, error)
	ConfirmSecondFactor(ctx context.Context, personID int64, code string) error
}

var (
	// ErrNeedsApproval means a change cannot start until an admin approves it.
	ErrNeedsApproval = errors.New("the change needs an admin's approval before it starts")

	// ErrNoApprovalNeeded means a change can start without approval.
	ErrNoApprovalNeeded = errors.New("the change needs no approval")

	// ErrAlreadyApproved means the change has its approval.
	ErrAlreadyApproved = errors.New("the change is already approved")

	// ErrNotAnApprover means only an active admin can approve a change.
	ErrNotAnApprover = errors.New("only an active admin whose scopes cover the change can approve it")

	// ErrReasonNeeded means an admin approving their own change must say why.
	ErrReasonNeeded = errors.New("approving one's own change needs a reason")
)

// Approval is an admin's consent to run a change.
type Approval struct {
	ApprovedBy int64
	ApprovedAt time.Time

	// SelfApproval marks an admin approving their own change, which the
	// other admins see.
	SelfApproval bool
	Reason       string
}

// Approve records an admin's approval of a previewed change that needs one.
// The admin confirms it with a code from their authenticator app, and gives a
// reason when the change is their own. The approval covers exactly the steps
// the preview showed.
func (e *Engine) Approve(ctx context.Context, changeID, approver int64, code, reason string) error {
	stored, err := e.load(ctx, e.db, changeID)
	if err != nil {
		return err
	}
	switch {
	case stored.report.State != Previewed:
		return ErrAlreadyStarted
	case len(stored.preview.ApprovalReasons) == 0:
		return ErrNoApprovalNeeded
	case stored.report.Approval != nil:
		return ErrAlreadyApproved
	}

	build, ok := e.kinds[stored.kind]
	if !ok {
		return fmt.Errorf("no action of kind %q", stored.kind)
	}
	action, err := build(stored.parameters)
	if err != nil {
		return fmt.Errorf("build the action: %w", err)
	}
	allowed, err := e.approvers.MayApprove(ctx, approver, scopeTargets(action))
	if err != nil {
		return err
	}
	if !allowed {
		return ErrNotAnApprover
	}
	self := approver == stored.report.RequestedBy
	reason = strings.TrimSpace(reason)
	// Checked before the code, so a missing reason does not spend it.
	if self && reason == "" {
		return ErrReasonNeeded
	}
	if err := e.approvers.ConfirmSecondFactor(ctx, approver, code); err != nil {
		return err
	}

	_, err = e.db.Exec(ctx, `
		INSERT INTO history.approvals (change_id, approved_by, self_approval, reason)
		VALUES ($1, $2, $3, $4)`, changeID, approver, self, reason)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName == "approvals_change_id_key" {
		return ErrAlreadyApproved
	}
	if err != nil {
		return fmt.Errorf("record the approval: %w", err)
	}
	e.notify(changeID)
	return nil
}

// approvalReasons says why a change needs approval: it changes access, or it
// is risky, as its preview shows something other than its targets stopping,
// data being destroyed, or a step that cannot be undone. None means it can
// start on its own.
func approvalReasons(access bool, targets []string, steps []PlannedStep) []string {
	var reasons []string
	if access {
		reasons = append(reasons, "it changes access")
	}
	for _, s := range steps {
		for _, stopped := range s.Effects.Stops {
			if !slices.Contains(targets, stopped) {
				reasons = append(reasons, fmt.Sprintf("step %d stops %s", s.Position, stopped))
			}
		}
		for _, destroyed := range s.Effects.Destroys {
			reasons = append(reasons, fmt.Sprintf("step %d destroys %s", s.Position, destroyed))
		}
		if !s.Effects.Undoable {
			reasons = append(reasons, fmt.Sprintf("step %d cannot be undone", s.Position))
		}
	}
	return reasons
}
