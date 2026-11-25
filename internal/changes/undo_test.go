package changes

import (
	"errors"
	"slices"
	"testing"
)

// previewReversible records a change of steps whose reverse is undo.
func (f *fixture) previewReversible(t *testing.T, steps, undo []string) Preview {
	t.Helper()
	p, err := f.engine.Preview(t.Context(), f.grace, "fake", fakeParameters{Targets: machine1, Steps: steps, Reverse: undo})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	return p
}

func TestUndoPreviewsTheReverseAsANewChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	original := f.previewReversible(t, []string{"set"}, []string{"set back"})
	f.start(t, ctx, original.ChangeID)

	undo, err := f.engine.Undo(ctx, original.ChangeID, f.ada)
	if err != nil {
		t.Fatalf("undo: %v", err)
	}
	if undo.Undoes != original.ChangeID || len(undo.Steps) != 1 || undo.Steps[0].Name != "set back" {
		t.Errorf("the undo preview is %+v, want the reverse, naming change %d", undo, original.ChangeID)
	}
	report := f.start(t, ctx, undo.ChangeID)
	if report.Undoes != original.ChangeID || report.RequestedBy != f.ada || report.State != Succeeded {
		t.Errorf("the undo change: undoes %d, asked by %d, %s; want change %d undone at Ada's request",
			report.Undoes, report.RequestedBy, report.State, original.ChangeID)
	}
	if got, want := f.world.acted(), []string{"set", "set back"}; !slices.Equal(got, want) {
		t.Errorf("the steps that acted are %v, want %v", got, want)
	}
}

func TestAFailedChangeIsUndoneForTheStepsItCompleted(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.world.set("b", behavior{doErr: errors.New("the disk is full")})
	p := f.previewReversible(t, []string{"a", "b"}, []string{"undo a"})
	if report := f.start(t, t.Context(), p.ChangeID); report.State != Failed {
		t.Fatalf("the change %s, want it failed", report.State)
	}
	if _, err := f.engine.Undo(t.Context(), p.ChangeID, f.grace); err != nil {
		t.Errorf("undoing a change that completed a step: %v", err)
	}
}

func TestOnlyWhatCanBeUndoneIsUndone(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()

	previewed := f.previewReversible(t, []string{"a"}, []string{"undo a"})

	f.world.set("b", behavior{doErr: errors.New("the disk is full")})
	nothingDone := f.previewReversible(t, []string{"b"}, []string{"undo b"})
	f.start(t, ctx, nothingDone.ChangeID)

	f.world.set("wipe", behavior{irreversible: true})
	irreversible := f.previewReversible(t, []string{"wipe"}, []string{"unwipe"})
	if err := f.engine.Approve(ctx, irreversible.ChangeID, f.ada, f.approvers.codeOf(f.ada), ""); err != nil {
		t.Fatalf("approve: %v", err)
	}
	f.start(t, ctx, irreversible.ChangeID)

	noReverse := f.preview(t, []string{"machine:2"}, "c")
	f.start(t, ctx, noReverse.ChangeID)

	for name, id := range map[string]int64{
		"a previewed change":            previewed.ChangeID,
		"a change that did nothing":     nothingDone.ChangeID,
		"a step that cannot be undone":  irreversible.ChangeID,
		"an action without its reverse": noReverse.ChangeID,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := f.engine.Undo(t.Context(), id, f.grace); !errors.Is(err, ErrCannotUndo) {
				t.Errorf("returned %v, want ErrCannotUndo", err)
			}
		})
	}
}
