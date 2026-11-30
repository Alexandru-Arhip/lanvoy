package changes

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
)

var machine1 = []string{"machine:1"}

func TestAChangeRunsItsStepsInOrder(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.world.set("b", behavior{alreadyDone: true})
	p := f.preview(t, machine1, "a", "b", "c")

	report := f.start(t, t.Context(), p.ChangeID)
	if report.State != Succeeded {
		t.Errorf("the change %s, want it succeeded", report.State)
	}
	if got, want := stepResults(report), []Result{Done, AlreadyDone, Done}; !slices.Equal(got, want) {
		t.Errorf("the steps' results are %v, want %v", got, want)
	}
	// A step whose work is already done does not act.
	if got, want := f.world.acted(), []string{"a", "c"}; !slices.Equal(got, want) {
		t.Errorf("the steps that acted are %v, want %v", got, want)
	}
	if len(report.Runs) != 1 || report.Runs[0].StartedBy != f.grace {
		t.Errorf("runs are %+v, want one that Grace started", report.Runs)
	}
	if f.locks(t) != 0 {
		t.Error("the lock remains after the change finished")
	}
}

func TestAFailingStepStopsTheChangeWithAReport(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.world.set("b", behavior{doErr: errors.New("the disk is full")})
	p := f.preview(t, machine1, "a", "b", "c")

	report := f.start(t, t.Context(), p.ChangeID)
	if report.State != Failed {
		t.Errorf("the change %s, want it failed", report.State)
	}
	if got, want := stepResults(report), []Result{Done, StepFailed, NotRun}; !slices.Equal(got, want) {
		t.Errorf("the steps' results are %v, want %v", got, want)
	}
	if reason := report.Steps[1].Reason; !strings.Contains(reason, "the disk is full") {
		t.Errorf("the failed step's reason is %q, want why it failed", reason)
	}
	if got, want := f.world.acted(), []string{"a", "b"}; !slices.Equal(got, want) {
		t.Errorf("the steps that acted are %v, want %v", got, want)
	}
	if f.locks(t) != 0 {
		t.Error("the lock remains after the change failed")
	}
}

func TestAFailedCheckStopsTheChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.world.set("a", behavior{checkErr: errors.New("the time zone is still UTC")})
	f.world.set("b", behavior{panics: true})

	report := f.start(t, t.Context(), f.preview(t, machine1, "a").ChangeID)
	if reason := report.Steps[0].Reason; report.State != Failed || !strings.Contains(reason, "check after acting") {
		t.Errorf("the change %s with reason %q, want it failed by the check after acting", report.State, reason)
	}

	report = f.start(t, t.Context(), f.preview(t, []string{"machine:2"}, "b").ChangeID)
	if reason := report.Steps[0].Reason; report.State != Failed || !strings.Contains(reason, "panicked") {
		t.Errorf("the change %s with reason %q, want a panicking step to fail it", report.State, reason)
	}
}

func TestRetryingContinuesFromTheFailedStep(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.world.set("b", behavior{doErr: errors.New("the disk is full")})
	p := f.preview(t, machine1, "a", "b", "c")
	f.start(t, ctx, p.ChangeID)

	// Once the cause is fixed, someone else retries.
	f.world.set("b", behavior{})
	report, err := f.engine.Retry(ctx, p.ChangeID, f.ada)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if report.State != Succeeded {
		t.Errorf("the retried change %s, want it succeeded", report.State)
	}
	if got, want := f.world.acted(), []string{"a", "b", "b", "c"}; !slices.Equal(got, want) {
		t.Errorf("the steps that acted are %v, want the retry to start at b", got)
	}
	if len(report.Runs) != 2 || report.Runs[1].StartedBy != f.ada {
		t.Errorf("runs are %+v, want a second one that Ada started", report.Runs)
	}
}

func TestOnlyAStoppedChangeIsRetried(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	p := f.preview(t, machine1, "a")

	if _, err := f.engine.Retry(ctx, p.ChangeID, f.grace); !errors.Is(err, ErrNotRetryable) {
		t.Errorf("retrying a previewed change returned %v, want ErrNotRetryable", err)
	}
	f.start(t, ctx, p.ChangeID)
	if _, err := f.engine.Start(ctx, p.ChangeID, f.grace); !errors.Is(err, ErrAlreadyStarted) {
		t.Errorf("starting a change twice returned %v, want ErrAlreadyStarted", err)
	}
	if _, err := f.engine.Retry(ctx, p.ChangeID, f.grace); !errors.Is(err, ErrNotRetryable) {
		t.Errorf("retrying a finished change returned %v, want ErrNotRetryable", err)
	}
}

func TestAChangeCutOffByStoppingLanvoyIsInterrupted(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.world.set("b", behavior{blocks: true})
	p := f.preview(t, machine1, "a", "b", "c")

	ctx, stop := context.WithCancel(t.Context())
	finished := make(chan Report, 1)
	go func() {
		report, err := f.engine.Start(ctx, p.ChangeID, f.grace)
		if err != nil {
			t.Errorf("start: %v", err)
		}
		finished <- report
	}()
	for name := range f.world.acting {
		if name == "b" {
			break
		}
	}
	stop() // Lanvoy stops while b runs.
	report := <-finished

	if report.State != Interrupted {
		t.Errorf("the change %s, want it interrupted", report.State)
	}
	if got, want := stepResults(report), []Result{Done, Cut, NotRun}; !slices.Equal(got, want) {
		t.Errorf("the steps' results are %v, want %v", got, want)
	}
	if f.locks(t) != 0 {
		t.Error("the lock remains after the change was cut off")
	}

	// Lanvoy starts again: nothing resumes on its own.
	restarted := f.newEngine()
	if err := restarted.Recover(t.Context()); err != nil {
		t.Fatalf("recover: %v", err)
	}
	if report, _ := restarted.Report(t.Context(), p.ChangeID); report.State != Interrupted {
		t.Errorf("after a restart the change %s, want it still interrupted", report.State)
	}
	if got, want := f.world.acted(), []string{"a", "b"}; !slices.Equal(got, want) {
		t.Errorf("the steps that acted are %v, want %v", got, want)
	}
}

func TestARunningStepSaysWhereItStandsUntilItEnds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.world.set("b", behavior{blocks: true, says: "nvme0n1: 40%"})
	p := f.preview(t, machine1, "a", "b")
	ctx, stop := context.WithCancel(t.Context())
	finished := make(chan Report, 1)
	go func() {
		report, _ := f.engine.Start(ctx, p.ChangeID, f.grace)
		finished <- report
	}()
	for name := range f.world.acting {
		if name == "b" {
			break
		}
	}
	running, err := f.engine.Report(t.Context(), p.ChangeID)
	if err != nil {
		t.Fatal(err)
	}
	if running.Steps[1].Progress != "nvme0n1: 40%" || running.Steps[0].Progress != "" {
		t.Errorf("while b runs, the steps say %q and %q", running.Steps[0].Progress, running.Steps[1].Progress)
	}
	stop()
	if report := <-finished; report.Steps[1].Progress != "" {
		t.Errorf("once the run ended, b still says %q", report.Steps[1].Progress)
	}
	Progress(t.Context(), "outside any step") // Does nothing.
}

func TestAStepThatSucceedsKeepsWhatItDidInTheReport(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.world.set("wipe", behavior{did: "nvme0n1: sanitize, crypto erase"})
	f.world.set("fail", behavior{did: "not kept", doErr: errors.New("the disk failed")})
	p := f.preview(t, machine1, "wipe", "fail")
	report, err := f.engine.Start(t.Context(), p.ChangeID, f.grace)
	if err != nil {
		t.Fatal(err)
	}
	if s := report.Steps[0]; s.Result != Done || s.Reason != "nvme0n1: sanitize, crypto erase" {
		t.Errorf("the step that succeeded: %s, %q", s.Result, s.Reason)
	}
	if s := report.Steps[1]; s.Result != StepFailed || s.Reason != "the disk failed" {
		t.Errorf("the step that failed: %s, %q", s.Result, s.Reason)
	}
	Outcome(t.Context(), "outside any step") // Does nothing.
}

func TestAChangeCutOffByACrashIsInterrupted(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	p := f.preview(t, machine1, "a", "b")

	// What a crash leaves behind: a run, its first step started, its lock.
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO history.change_runs (change_id, attempt, started_by) VALUES ($1, 1, $2)", []any{p.ChangeID, f.grace}},
		{"INSERT INTO history.step_events (change_id, attempt, position, event) VALUES ($1, 1, 1, 'started')", []any{p.ChangeID}},
		{"INSERT INTO engine.locks (target, change_id, attempt) VALUES ('machine:1', $1, 1)", []any{p.ChangeID}},
	} {
		if _, err := f.db.Core.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("leave a crashed run: %v", err)
		}
	}
	if report, _ := f.engine.Report(ctx, p.ChangeID); report.State != Running {
		t.Fatalf("before recovery the change %s, want it still shown running", report.State)
	}

	if err := f.engine.Recover(ctx); err != nil {
		t.Fatalf("recover: %v", err)
	}
	report, err := f.engine.Report(ctx, p.ChangeID)
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if got, want := stepResults(report), []Result{Cut, NotRun}; report.State != Interrupted || !slices.Equal(got, want) {
		t.Errorf("after recovery the change %s with steps %v, want it interrupted at the first step", report.State, got)
	}
	if f.locks(t) != 0 {
		t.Error("the crashed run's lock remains after recovery")
	}
	if acted := f.world.acted(); len(acted) != 0 {
		t.Errorf("steps %v acted on their own, want none", acted)
	}

	// Retrying continues from the interrupted step.
	if report, err := f.engine.Retry(ctx, p.ChangeID, f.grace); err != nil || report.State != Succeeded {
		t.Errorf("retry: %s, %v; want it succeeded", report.State, err)
	}
}

func TestASecondChangeOnALockedTargetIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.world.set("slow", behavior{blocks: true})
	first := f.preview(t, machine1, "slow")

	ctx, stop := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		if _, err := f.engine.Start(ctx, first.ChangeID, f.grace); err != nil {
			t.Errorf("start the first change: %v", err)
		}
	}()
	<-f.world.acting

	// What only appears in a preview is not locked.
	second := f.preview(t, []string{"machine:2", "machine:1"}, "a")
	_, err := f.engine.Start(t.Context(), second.ChangeID, f.ada)
	var locked *LockedError
	if !errors.As(err, &locked) {
		t.Fatalf("starting a change on a locked target returned %v, want LockedError", err)
	}
	if *locked != (LockedError{Target: "machine:1", ChangeID: first.ChangeID, StartedBy: f.grace}) {
		t.Errorf("the refusal says %+v, want machine:1 held by change %d that Grace started", *locked, first.ChangeID)
	}
	if report, _ := f.engine.Report(t.Context(), second.ChangeID); report.State != Previewed {
		t.Errorf("the refused change %s, want it still previewed", report.State)
	}
	if n := f.locks(t); n != 1 {
		t.Errorf("%d locks are held, want only the first change's", n)
	}

	// Another target is free.
	if report := f.start(t, t.Context(), f.preview(t, []string{"machine:3"}, "a").ChangeID); report.State != Succeeded {
		t.Errorf("a change on a free target %s, want it succeeded", report.State)
	}

	// Once the first change ends, the second can run.
	stop()
	<-finished
	if report := f.start(t, t.Context(), second.ChangeID); report.State != Succeeded {
		t.Errorf("the second change %s, want it succeeded once the target was free", report.State)
	}
}

func TestAChangedPreviewDoesNotStart(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()

	gained := f.preview(t, machine1, "a")
	f.world.addStep("b")
	if _, err := f.engine.Start(ctx, gained.ChangeID, f.grace); !errors.Is(err, ErrPreviewChanged) {
		t.Errorf("a change that gained a step returned %v, want ErrPreviewChanged", err)
	}

	effects := f.preview(t, []string{"machine:2"}, "c")
	f.world.set("c", behavior{stops: []string{"the web server"}})
	if _, err := f.engine.Start(ctx, effects.ChangeID, f.grace); !errors.Is(err, ErrPreviewChanged) {
		t.Errorf("a change whose effects changed returned %v, want ErrPreviewChanged", err)
	}

	for _, id := range []int64{gained.ChangeID, effects.ChangeID} {
		if report, _ := f.engine.Report(ctx, id); report.State != Previewed || len(report.Runs) != 0 {
			t.Errorf("change %d %s with %d runs, want it previewed and never run", id, report.State, len(report.Runs))
		}
	}
	if acted := f.world.acted(); len(acted) != 0 {
		t.Errorf("steps %v acted, want none", acted)
	}
}

// stepWithChange records the change it runs in.
type stepWithChange struct {
	fakeStep
	seen *int64
}

func (s *stepWithChange) Do(ctx context.Context) error {
	if id, ok := ChangeID(ctx); ok {
		*s.seen = id
	}
	return nil
}

func TestAStepKnowsItsChange(t *testing.T) {
	t.Parallel()
	var seen int64
	step := &stepWithChange{fakeStep: fakeStep{world: newWorld(), name: "record"}, seen: &seen}
	ctx := context.WithValue(t.Context(), changeKey{}, int64(42))
	if _, err := runStep(ctx, step); err != nil {
		t.Fatalf("run the step: %v", err)
	}
	if seen != 42 {
		t.Errorf("the step saw change %d, want 42", seen)
	}
	if _, ok := ChangeID(t.Context()); ok {
		t.Error("a context outside any change names one")
	}
}

func TestBeginRefusesBeforeAnythingRunsAndLocksUntilExecuteEnds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.world.set("wipe", behavior{irreversible: true})

	risky := f.preview(t, machine1, "wipe")
	if _, err := f.engine.Begin(ctx, risky.ChangeID, f.grace); !errors.Is(err, ErrNeedsApproval) {
		t.Errorf("beginning an unapproved risky change returned %v, want ErrNeedsApproval", err)
	}

	p := f.preview(t, machine1, "a")
	execution, err := f.engine.Begin(ctx, p.ChangeID, f.grace)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if execution.ChangeID() != p.ChangeID || f.locks(t) != 1 || len(f.world.acted()) != 0 {
		t.Errorf("after Begin: change %d, %d locks, steps %v acted; want the target locked and nothing run",
			execution.ChangeID(), f.locks(t), f.world.acted())
	}
	other := f.preview(t, machine1, "b")
	var locked *LockedError
	if _, err := f.engine.Begin(ctx, other.ChangeID, f.ada); !errors.As(err, &locked) {
		t.Errorf("beginning a change on the locked target returned %v, want LockedError", err)
	}

	if report, err := execution.Execute(ctx); err != nil || report.State != Succeeded {
		t.Fatalf("execute: %s, %v", report.State, err)
	}
	if f.locks(t) != 0 {
		t.Error("the lock remains after Execute ended")
	}
}

func TestTheEngineReportsEachMove(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var mu sync.Mutex
	var moves []int64
	f.engine.OnChange(func(id int64) {
		mu.Lock()
		defer mu.Unlock()
		moves = append(moves, id)
	})
	f.world.set("wipe", behavior{irreversible: true})

	p := f.preview(t, machine1, "wipe")
	if err := f.engine.Approve(t.Context(), p.ChangeID, f.ada, f.approvers.codeOf(f.ada), ""); err != nil {
		t.Fatalf("approve: %v", err)
	}
	f.start(t, t.Context(), p.ChangeID)

	mu.Lock()
	defer mu.Unlock()
	// The preview, the approval, the start, two step events and the end.
	if len(moves) != 6 || slices.ContainsFunc(moves, func(id int64) bool { return id != p.ChangeID }) {
		t.Errorf("the engine reported %v, want change %d six times", moves, p.ChangeID)
	}
}
