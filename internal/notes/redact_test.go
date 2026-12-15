package notes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/history"
)

// anyAdmin stands in for the access service: everyone approves, with any
// code.
type anyAdmin struct{}

func (anyAdmin) MayApprove(context.Context, int64, []string) (bool, error)       { return true, nil }
func (anyAdmin) ScopeReasons(context.Context, int64, []string) ([]string, error) { return nil, nil }
func (anyAdmin) ConfirmSecondFactor(context.Context, int64, string) error        { return nil }

// fakeCopies stands in for the copies: one step, which fails as often as
// asked before it succeeds.
type fakeCopies struct {
	mu    sync.Mutex
	fails int
	done  int
}

func (c *fakeCopies) NoteCopySteps(context.Context, int64, int64) ([]changes.Step, error) {
	return []changes.Step{&fakeCopyStep{c: c}}, nil
}

type fakeCopyStep struct{ c *fakeCopies }

func (s *fakeCopyStep) Name() string                       { return "reach the copies" }
func (s *fakeCopyStep) Effects() changes.Effects           { return changes.Effects{} }
func (s *fakeCopyStep) Done(context.Context) (bool, error) { return false, nil }
func (s *fakeCopyStep) Check(context.Context) error        { return nil }
func (s *fakeCopyStep) Do(context.Context) error {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	if s.c.fails > 0 {
		s.c.fails--
		return errors.New("the copies are out of reach")
	}
	s.c.done++
	return nil
}

// edit is the history entry of a note's version.
func (w *world) edit(t *testing.T, thing string, version int) int64 {
	t.Helper()
	var id int64
	if err := w.db.Core.QueryRow(t.Context(), "SELECT id FROM history.note_edits WHERE thing = $1 AND version = $2", thing, version).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAnAdminRedactsAnEarlierVersionThatHoldsASecret(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	copies := &fakeCopies{fails: 1}
	w.s.UseCopies(copies)
	engine := changes.New(w.db.Core, anyAdmin{}, w.s.Kinds())
	thing := "machine:" + itoa(w.lab1)
	saves := []Save{
		{Text: "Runs the shop's web.", Person: w.grace},
		{Text: "Runs the shop's web.\npassword=hunter2-is-the-secret", From: 1, Person: w.ada, Confirmed: true},
		{Text: "Runs the shop's web.\nIts password is in the vault.", From: 2, Person: w.grace},
	}
	for _, s := range saves {
		s.Thing, s.Name = thing, "lab-1"
		if _, err := w.s.Save(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	held, current := w.edit(t, thing, 2), w.edit(t, thing, 3)

	// The note as it stands is edited first; a version that does not exist
	// is none to redact.
	if _, err := w.s.RedactParametersFor(ctx, current, w.grace); !errors.Is(err, ErrCurrentVersion) {
		t.Errorf("redacting the current version: %v, want ErrCurrentVersion", err)
	}
	if _, err := w.s.RedactParametersFor(ctx, current+100, w.grace); !errors.Is(err, ErrNoVersion) {
		t.Errorf("redacting no version: %v, want ErrNoVersion", err)
	}
	params, err := w.s.RedactParametersFor(ctx, held, w.grace)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := engine.Preview(ctx, w.grace, RedactKind, params)
	if err != nil {
		t.Fatal(err)
	}
	step := preview.Steps[0]
	if !strings.HasPrefix(step.Name, "Redact version 2 of the note on lab-1, saved by Ada Example on ") ||
		!strings.Contains(step.Name, "must still be changed wherever it is used") || step.Effects.Undoable ||
		len(preview.Steps) != 2 || !strings.Contains(strings.Join(preview.ApprovalReasons, "; "), "it changes access") {
		t.Fatalf("the preview is %+v", preview)
	}

	// The copies fail once; a retry finds the same steps, and ends it.
	if err := engine.Approve(ctx, preview.ChangeID, w.grace, "000000", "Ada saved the router's password"); err != nil {
		t.Fatal(err)
	}
	if report, err := engine.Start(ctx, preview.ChangeID, w.grace); err != nil || report.State != changes.Failed {
		t.Fatalf("the first run: %s, %v; want it failed at the copies", report.State, err)
	}
	if report, err := engine.Retry(ctx, preview.ChangeID, w.grace); err != nil || report.State != changes.Succeeded || copies.done != 1 {
		t.Fatalf("the retry: %s, %v, copies reached %d times", report.State, err, copies.done)
	}

	// The version keeps its place, author and time; its text is gone, from
	// the history and every row.
	v, err := w.s.Version(ctx, held)
	if err != nil || v.Text != "" || v.Redacted != preview.ChangeID || v.Person != w.ada || v.Version != 2 {
		t.Errorf("the redacted version is %+v, %v", v, err)
	}
	if next, _ := w.s.Version(ctx, current); next.Previous != "" || next.PreviousRedacted != preview.ChangeID {
		t.Errorf("the version after it is %+v", next)
	}
	var holding int
	if err := w.db.Superuser.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM history.note_edits WHERE body LIKE '%hunter2%') + (SELECT count(*) FROM facts.notes WHERE body LIKE '%hunter2%')`).Scan(&holding); err != nil || holding != 0 {
		t.Errorf("%d rows hold the secret, %v", holding, err)
	}
	// The entries read as they did, and say which change redacted it.
	got := w.history(t, history.Filter{})
	want := []string{
		"Grace Example: Wrote a note on lab-1: 1 line",
		fmt.Sprintf("Ada Example: Edited the note on lab-1: 2 lines, was 1, saved past a warning of a secret, its text redacted by change %d", preview.ChangeID),
		"Grace Example: Edited the note on lab-1: 2 lines, was 2",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the history reads\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if _, err := w.s.RedactParametersFor(ctx, held, w.grace); !errors.Is(err, ErrRedacted) {
		t.Errorf("redacting it again: %v, want ErrRedacted", err)
	}
}

func TestTheHistoryRefusesEveryOtherEditOfANote(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	thing := "machine:" + itoa(w.lab1)
	for i, text := range []string{"first", "second"} {
		if _, err := w.s.Save(ctx, Save{Thing: thing, Name: "lab-1", Text: text, From: i, Person: w.grace}); err != nil {
			t.Fatal(err)
		}
	}
	first, second := w.edit(t, thing, 1), w.edit(t, thing, 2)
	// A change to redact under, so only the function's own checks refuse.
	var change int64
	if err := w.db.Superuser.QueryRow(ctx, `
		INSERT INTO history.changes (recorded_at, requested_by, action, parameters, targets, access)
		VALUES (now(), $1, 'redact-note-version', '{}', '{note version:1}', true) RETURNING id`, w.grace).Scan(&change); err != nil {
		t.Fatal(err)
	}
	for _, attempt := range []struct {
		name string
		db   func(context.Context, string, ...any) error
		sql  string
		args []any
	}{
		{"the core edits a version", func(ctx context.Context, sql string, args ...any) error {
			_, err := w.db.Core.Exec(ctx, sql, args...)
			return err
		}, "UPDATE history.note_edits SET body = 'changed' WHERE id = $1", []any{first}},
		{"the owner edits a version, marked as redacting it", func(ctx context.Context, sql string, args ...any) error {
			if _, err := w.db.Superuser.Exec(ctx, "SELECT set_config('lanvoy.redacting', $1, false)", fmt.Sprint(args[0])); err != nil {
				t.Fatalf("mark the version: %v", err)
			}
			_, err := w.db.Superuser.Exec(ctx, sql, args...)
			return err
		}, "UPDATE history.note_edits SET body = 'changed' WHERE id = $1", []any{first}},
		{"the owner deletes a version", func(ctx context.Context, sql string, args ...any) error {
			_, err := w.db.Superuser.Exec(ctx, sql, args...)
			return err
		}, "DELETE FROM history.note_edits WHERE id = $1", []any{first}},
		{"the core redacts the current version", func(ctx context.Context, sql string, args ...any) error {
			_, err := w.db.Core.Exec(ctx, sql, args...)
			return err
		}, "SELECT history.redact_note_edit($1, $2)", []any{second, change}},
	} {
		if err := attempt.db(ctx, attempt.sql, attempt.args...); err == nil {
			t.Errorf("%s passes", attempt.name)
		}
	}
	if v, _ := w.s.Version(ctx, first); v.Text != "first" || v.Redacted != 0 {
		t.Errorf("the first version is %+v", v)
	}
	// The function itself redacts the earlier one, which the guard lets
	// through.
	if _, err := w.db.Core.Exec(ctx, "SELECT history.redact_note_edit($1, $2)", first, change); err != nil {
		t.Errorf("the function redacting an earlier version: %v", err)
	}
}
