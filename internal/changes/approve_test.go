package changes

import (
	"errors"
	"slices"
	"testing"
)

// approve has a person approve a change with the code their app shows.
func (f *fixture) approve(t *testing.T, changeID, approver int64, reason string) error {
	t.Helper()
	return f.engine.Approve(t.Context(), changeID, approver, f.approvers.codeOf(approver), reason)
}

func TestARiskyChangeWaitsForApproval(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.world.set("irreversible", behavior{irreversible: true})
	f.world.set("wipe", behavior{destroys: []string{"the disk's data"}})
	f.world.set("stop-guests", behavior{stops: []string{"vm:7"}})
	f.world.set("power-off", behavior{stops: []string{"machine:1"}})

	for name, c := range map[string]struct {
		step    string
		reasons []string
	}{
		"a step that cannot be undone": {"irreversible", []string{"step 1 cannot be undone"}},
		"data destroyed":               {"wipe", []string{"step 1 destroys the disk's data"}},
		"something else stopping":      {"stop-guests", []string{"step 1 stops vm:7"}},
		"only its target stopping":     {"power-off", nil},
	} {
		t.Run(name, func(t *testing.T) {
			p := f.preview(t, machine1, c.step)
			if !slices.Equal(p.ApprovalReasons, c.reasons) {
				t.Errorf("the preview gives %q as reasons for approval, want %q", p.ApprovalReasons, c.reasons)
			}
			_, err := f.engine.Start(t.Context(), p.ChangeID, f.grace)
			if c.reasons == nil {
				if err != nil {
					t.Errorf("a harmless change returned %v, want it run", err)
				}
				return
			}
			if !errors.Is(err, ErrNeedsApproval) {
				t.Errorf("a risky change returned %v, want ErrNeedsApproval", err)
			}
			if report, _ := f.engine.Report(t.Context(), p.ChangeID); report.State != Previewed {
				t.Errorf("the risky change %s, want it still waiting", report.State)
			}
		})
	}
}

func TestAnotherAdminApprovesARiskyChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.world.set("a", behavior{irreversible: true})
	p := f.preview(t, machine1, "a")

	if err := f.approve(t, p.ChangeID, f.ada, ""); err != nil {
		t.Fatalf("approve: %v", err)
	}
	report := f.start(t, t.Context(), p.ChangeID)
	if report.State != Succeeded {
		t.Errorf("the approved change %s, want it succeeded", report.State)
	}
	if a := report.Approval; a == nil || a.ApprovedBy != f.ada || a.SelfApproval {
		t.Errorf("the approval is %+v, want Ada's, not a self-approval", report.Approval)
	}
}

func TestAnAdminApprovesTheirOwnChangeOnlyWithAReasonAndACode(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.world.set("a", behavior{irreversible: true})
	p := f.preview(t, machine1, "a") // Grace asks for it.

	if err := f.approve(t, p.ChangeID, f.grace, "  "); !errors.Is(err, ErrReasonNeeded) {
		t.Errorf("a self-approval without a reason returned %v, want ErrReasonNeeded", err)
	}
	if f.approvers.confirmations != 0 {
		t.Error("a self-approval without a reason spent a code")
	}
	if err := f.engine.Approve(ctx, p.ChangeID, f.grace, "000000", "the night window is now"); !errors.Is(err, errWrongCode) {
		t.Errorf("a self-approval with a wrong code returned %v, want it refused", err)
	}
	if err := f.approve(t, p.ChangeID, f.grace, "the night window is now"); err != nil {
		t.Fatalf("a self-approval with a reason and a code: %v", err)
	}

	report := f.start(t, ctx, p.ChangeID)
	a := report.Approval
	if a == nil || a.ApprovedBy != f.grace || !a.SelfApproval || a.Reason != "the night window is now" {
		t.Errorf("the approval is %+v, want Grace's self-approval with her reason", a)
	}
	var marked bool
	if err := f.db.Superuser.QueryRow(ctx,
		"SELECT self_approval FROM history.approvals WHERE change_id = $1", p.ChangeID).Scan(&marked); err != nil || !marked {
		t.Errorf("the history marks the self-approval: %t, %v; want it marked", marked, err)
	}
}

func TestOnlyAnActiveAdminApproves(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.world.set("a", behavior{irreversible: true})
	p := f.preview(t, machine1, "a")

	if err := f.approve(t, p.ChangeID, f.eve, "I am sure"); !errors.Is(err, ErrNotAnApprover) {
		t.Errorf("an engineer's approval returned %v, want ErrNotAnApprover", err)
	}
	if err := f.approve(t, p.ChangeID, f.ada, ""); err != nil {
		t.Errorf("an admin's approval: %v", err)
	}

	// An engineer's own change is approved by an admin, not by herself.
	q, err := f.engine.Preview(t.Context(), f.eve, "fake", fakeParameters{Targets: []string{"machine:2"}, Steps: []string{"a"}})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if err := f.approve(t, q.ChangeID, f.grace, ""); err != nil {
		t.Errorf("an admin approving an engineer's change: %v", err)
	}
	if report, _ := f.engine.Report(t.Context(), q.ChangeID); report.Approval == nil || report.Approval.SelfApproval {
		t.Errorf("the approval is %+v, want one that is not a self-approval", report.Approval)
	}
}

func TestAnAccessChangeNeedsApproval(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()

	// Its steps are harmless, yet it changes access.
	p, err := f.engine.Preview(ctx, f.grace, "fake", fakeParameters{Targets: machine1, Steps: []string{"connect"}, Access: true})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if want := []string{"it changes access"}; !slices.Equal(p.ApprovalReasons, want) {
		t.Errorf("the preview gives %q, want %q", p.ApprovalReasons, want)
	}
	if _, err := f.engine.Start(ctx, p.ChangeID, f.grace); !errors.Is(err, ErrNeedsApproval) {
		t.Errorf("an unapproved access change returned %v, want ErrNeedsApproval", err)
	}

	// The same rule as for a risky change: the admin's own only with a reason.
	if err := f.approve(t, p.ChangeID, f.grace, ""); !errors.Is(err, ErrReasonNeeded) {
		t.Errorf("a self-approval without a reason returned %v, want ErrReasonNeeded", err)
	}
	if err := f.approve(t, p.ChangeID, f.grace, "connecting the new backup server"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if report := f.start(t, ctx, p.ChangeID); report.State != Succeeded || !report.Approval.SelfApproval {
		t.Errorf("the access change %s with approval %+v, want it run under a marked self-approval", report.State, report.Approval)
	}
}

func TestAnApprovalCoversExactlyTheChangePreviewed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.world.set("a", behavior{irreversible: true})

	approved := f.preview(t, machine1, "a")
	other := f.preview(t, machine1, "a")
	if err := f.approve(t, approved.ChangeID, f.ada, ""); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if _, err := f.engine.Start(ctx, other.ChangeID, f.grace); !errors.Is(err, ErrNeedsApproval) {
		t.Errorf("a change like an approved one returned %v, want ErrNeedsApproval", err)
	}

	// The steps changed after the approval: the change does not start, and
	// its new preview needs a new approval.
	f.world.addStep("b")
	if _, err := f.engine.Start(ctx, approved.ChangeID, f.grace); !errors.Is(err, ErrPreviewChanged) {
		t.Errorf("an approved change whose steps changed returned %v, want ErrPreviewChanged", err)
	}
	renewed := f.preview(t, machine1, "a")
	if _, err := f.engine.Start(ctx, renewed.ChangeID, f.grace); !errors.Is(err, ErrNeedsApproval) {
		t.Errorf("the new preview returned %v, want ErrNeedsApproval", err)
	}
}

func TestAnApprovalIsGivenOnceBeforeTheStart(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.world.set("a", behavior{irreversible: true})

	harmless := f.preview(t, machine1, "b")
	if err := f.approve(t, harmless.ChangeID, f.ada, ""); !errors.Is(err, ErrNoApprovalNeeded) {
		t.Errorf("approving a harmless change returned %v, want ErrNoApprovalNeeded", err)
	}

	p := f.preview(t, []string{"machine:2"}, "a")
	if err := f.approve(t, p.ChangeID, f.ada, ""); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if err := f.approve(t, p.ChangeID, f.grace, "again"); !errors.Is(err, ErrAlreadyApproved) {
		t.Errorf("a second approval returned %v, want ErrAlreadyApproved", err)
	}
	f.start(t, ctx, p.ChangeID)
	if err := f.approve(t, p.ChangeID, f.grace, "late"); !errors.Is(err, ErrAlreadyStarted) {
		t.Errorf("approving a started change returned %v, want ErrAlreadyStarted", err)
	}
}

func TestARetryNeedsNoNewApproval(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.world.set("a", behavior{irreversible: true, doErr: errors.New("the disk is full")})
	p := f.preview(t, machine1, "a")
	if err := f.approve(t, p.ChangeID, f.ada, ""); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if report := f.start(t, ctx, p.ChangeID); report.State != Failed {
		t.Fatalf("the change %s, want it failed", report.State)
	}

	f.world.set("a", behavior{irreversible: true})
	if report, err := f.engine.Retry(ctx, p.ChangeID, f.grace); err != nil || report.State != Succeeded {
		t.Errorf("retry: %s, %v; want it run under the same approval", report.State, err)
	}
}

func TestScopeReasonsAreKeptAndCheckedAgainAtTheStart(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.world.set("a", behavior{})
	f.approvers.setScopeReasons(f.eve, "it reaches outside its requester's scopes: lab-1")
	p := f.preview(t, machine1, "a")
	if p.ApprovalReasons != nil {
		t.Fatalf("Grace's harmless change needs approval: %q", p.ApprovalReasons)
	}

	// Eve's needs approval, for the reason the scopes gave, kept with it.
	eve, err := f.engine.Preview(t.Context(), f.eve, "fake", fakeParameters{Targets: machine1, Steps: []string{"a"}})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	want := []string{"it reaches outside its requester's scopes: lab-1"}
	if !slices.Equal(eve.ApprovalReasons, want) {
		t.Errorf("Eve's change needs approval for %q, want %q", eve.ApprovalReasons, want)
	}
	if report, _ := f.engine.Report(t.Context(), eve.ChangeID); !slices.Equal(report.ApprovalReasons, want) {
		t.Errorf("the report gives %q, want the preview's reasons", report.ApprovalReasons)
	}
	if err := f.approve(t, eve.ChangeID, f.ada, ""); err != nil {
		t.Fatalf("approve: %v", err)
	}

	// A reason the preview did not show stops the run.
	f.approvers.setScopeReasons(f.eve, "it reaches outside its requester's scopes: lab-1", "lab-1 needs approval for every change")
	if _, err := f.engine.Start(t.Context(), eve.ChangeID, f.eve); !errors.Is(err, ErrPreviewChanged) {
		t.Errorf("a new reason at the start: %v, want ErrPreviewChanged", err)
	}
	f.approvers.setScopeReasons(f.eve, "it reaches outside its requester's scopes: lab-1")
	if report := f.start(t, t.Context(), eve.ChangeID); report.State != Succeeded {
		t.Errorf("the change approved for its reasons %s, want it succeeded", report.State)
	}
}
