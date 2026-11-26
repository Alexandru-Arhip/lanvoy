package changes

import (
	"context"
	"errors"
	"testing"
)

func TestNoChangeStartsWhileLanvoyIsHeldForAnUpdate(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	p := f.preview(t, []string{"lab-1"}, "set the time zone")

	release, err := f.engine.Hold(ctx)
	if err != nil {
		t.Fatalf("hold: %v", err)
	}
	if _, err := f.engine.Begin(ctx, p.ChangeID, f.grace); !errors.Is(err, ErrHeld) {
		t.Errorf("starting while held: %v, want ErrHeld", err)
	}
	if n := f.locks(t); n != 0 {
		t.Errorf("a change held for an update left %d locks", n)
	}
	if _, err := f.engine.Hold(ctx); !errors.Is(err, ErrBusy) {
		t.Errorf("holding twice: %v, want ErrBusy", err)
	}
	release()

	// A change that runs keeps Lanvoy from being held.
	execution, err := f.engine.Begin(ctx, p.ChangeID, f.grace)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := f.engine.Hold(ctx); !errors.Is(err, ErrBusy) {
		t.Errorf("holding while a change runs: %v, want ErrBusy", err)
	}
	if _, err := execution.Execute(ctx); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if _, err := f.engine.Hold(ctx); err != nil {
		t.Errorf("holding once the change ended: %v", err)
	}
}

func TestTheGateKeepsChangesFromStarting(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p := f.preview(t, []string{"lab-1"}, "set the time zone")
	f.engine.SetGate(func(context.Context) error { return ErrHeld })
	if _, err := f.engine.Begin(t.Context(), p.ChangeID, f.grace); !errors.Is(err, ErrHeld) {
		t.Errorf("starting past a closed gate: %v, want ErrHeld", err)
	}
}
