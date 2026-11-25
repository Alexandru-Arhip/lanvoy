package changes

import (
	"errors"
	"slices"
	"testing"
)

func TestAPreviewShowsTheStepsAndTheirEffects(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.world.set("write", behavior{irreversible: true})
	f.world.set("restart", behavior{stops: []string{"the web server"}})
	p := f.preview(t, machine1, "write", "restart")

	want := []PlannedStep{
		{Position: 1, Name: "write"},
		{Position: 2, Name: "restart", Effects: Effects{Stops: []string{"the web server"}, Undoable: true}},
	}
	if len(p.Steps) != len(want) {
		t.Fatalf("the preview shows %d steps, want %d", len(p.Steps), len(want))
	}
	for i, s := range p.Steps {
		w := want[i]
		if s.Position != w.Position || s.Name != w.Name || s.Effects.Undoable != w.Effects.Undoable ||
			!slices.Equal(s.Effects.Stops, w.Effects.Stops) {
			t.Errorf("step %d is %+v, want %+v", i+1, s, w)
		}
	}
	// A step that does not say it can be undone counts as one that cannot.
	if (Effects{}).Undoable {
		t.Error("effects that say nothing count as undoable")
	}

	// The report shows the same, read back from the record.
	report, err := f.engine.Report(t.Context(), p.ChangeID)
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if report.State != Previewed || report.RequestedBy != f.grace || report.Steps[1].Effects.Stops[0] != "the web server" {
		t.Errorf("the report is %+v, want the previewed change Grace asked for", report)
	}
}

func TestAPreviewNeedsAKnownActionWithTargetsAndSteps(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()

	for name, preview := range map[string]func() error{
		"unknown kind": func() error {
			_, err := f.engine.Preview(ctx, f.grace, "unknown", fakeParameters{Targets: machine1, Steps: []string{"a"}})
			return err
		},
		"no targets": func() error {
			_, err := f.engine.Preview(ctx, f.grace, "fake", fakeParameters{Steps: []string{"a"}})
			return err
		},
		"no steps": func() error {
			_, err := f.engine.Preview(ctx, f.grace, "fake", fakeParameters{Targets: machine1})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := preview(); err == nil {
				t.Error("accepted")
			}
		})
	}
}

func TestAReportNeedsAChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if _, err := f.engine.Report(t.Context(), 999); !errors.Is(err, ErrNoChange) {
		t.Errorf("returned %v, want ErrNoChange", err)
	}
}
