package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// slowKind is a test action whose one step waits until the test releases it.
const slowKind = "test-slow"

func slowAction(release <-chan struct{}) changes.Kind {
	return func(json.RawMessage) (changes.Action, error) {
		return slow{release: release}, nil
	}
}

type slow struct {
	release <-chan struct{}
}

func (a slow) Targets() []string { return []string{"test:slow"} }
func (a slow) Access() bool      { return false }
func (a slow) Steps(context.Context) ([]changes.Step, error) {
	return []changes.Step{slowStep(a)}, nil
}

type slowStep slow

func (s slowStep) Name() string                       { return "Wait until released" }
func (s slowStep) Effects() changes.Effects           { return changes.Effects{Undoable: true} }
func (s slowStep) Done(context.Context) (bool, error) { return false, nil }
func (s slowStep) Check(context.Context) error        { return nil }
func (s slowStep) Do(ctx context.Context) error {
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// previewSlow records the slow test action as a change of the admin's.
func (f *fixture) previewSlow(t *testing.T) int64 {
	t.Helper()
	p, err := f.server.Engine.Preview(t.Context(), f.grace, slowKind, struct{}{})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	return p.ChangeID
}

func TestStartingAnswersBeforeTheStepsEnd(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	change := f.previewSlow(t)
	var once sync.Once
	release := func() { once.Do(func() { close(f.release) }) }
	t.Cleanup(release) // A failed test still lets the step end.

	answered := make(chan int, 1)
	go func() {
		resp, _ := f.do(t, http.MethodPost, fmt.Sprintf("/changes/%d/start", change), "")
		answered <- resp.StatusCode
	}()
	select {
	case status := <-answered:
		if status != http.StatusAccepted {
			t.Fatalf("start: %d, want 202", status)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("start waited for the steps, want it to answer at once")
	}
	// The change runs once its run is recorded, and its step a moment later.
	report := f.waitUntil(t, change, "its step running", func(r Report) bool { return r.Steps[0].Result == StepReportResultRunning })
	if report.State != ReportStateRunning {
		t.Errorf("the change is %s while its step runs, want it running", report.State)
	}

	release()
	f.waitFor(t, change, ReportStateSucceeded)
}

func TestStoppingLanvoyInterruptsARunningChange(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	change := f.previewSlow(t)
	if resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/changes/%d/start", change), ""); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start: %d %s", resp.StatusCode, body)
	}
	f.waitFor(t, change, ReportStateRunning)

	f.stop() // Lanvoy stops: the background ends.
	ended := make(chan struct{})
	go func() {
		f.server.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		close(f.release) // Let the step end, so the test can.
		t.Fatal("the change still runs 5 seconds after Lanvoy stopped")
	}
	report, err := f.server.Engine.Report(t.Context(), change)
	if err != nil || report.State != changes.Interrupted {
		t.Errorf("after Lanvoy stopped the change is %s, %v; want it interrupted", report.State, err)
	}
}
