package access

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// fakeCopies stands in for the copies: one step, which fails as often as
// asked before it succeeds.
type fakeCopies struct {
	mu    sync.Mutex
	fails int
	done  int
}

func (c *fakeCopies) CopySteps(context.Context, int64, int64) ([]changes.Step, error) {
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

// holding counts the rows of the record's tables whose text holds what.
func (p *people) holding(t *testing.T, what string) []string {
	t.Helper()
	ctx := t.Context()
	rows, err := p.db.Superuser.Query(ctx, `
		SELECT table_schema || '.' || table_name FROM information_schema.tables
		WHERE table_schema IN ('accounts', 'live', 'history', 'facts') AND table_type = 'BASE TABLE' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	var found []string
	for _, table := range tables {
		var n int
		if err := p.db.Superuser.QueryRow(ctx, "SELECT count(*) FROM "+table+" x WHERE x::text ~ $1", what).Scan(&n); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if n > 0 {
			found = append(found, table)
		}
	}
	return found
}

func TestAnAdminReplacesADisabledPersonsNameWithALabel(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ctx := t.Context()
	fake := &fakeMachines{}
	p.svc.UseMachines(fake)
	copies := &fakeCopies{fails: 1}
	p.svc.UseCopies(copies)
	lab1 := p.addMachine(t, "lab-1")
	ada := p.create(t, "Ada Example", "ada", Engineer)
	p.setUp(t, ada, "a password long enough")
	edPublic, _, _ := ed25519.GenerateKey(rand.Reader)
	keys, err := p.svc.AddKeyParameters(ctx, ada.ID, ada.ID, keyLine(t, edPublic, "ada@laptop"))
	if err != nil {
		t.Fatal(err)
	}
	if preview, err := p.engine.Preview(ctx, ada.ID, SetKeysKind, keys); err != nil {
		t.Fatal(err)
	} else if _, err := p.engine.Start(ctx, preview.ChangeID, ada.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.db.Superuser.Exec(ctx, `
		INSERT INTO live.machine_accounts (machine_id, person_id, username, active, keys)
		VALUES ($1, $2, 'ada', true, '{}')`, lab1, ada.ID); err != nil {
		t.Fatal(err)
	}

	// A second request for Ada's account, never run, holds her name too.
	if _, err := p.engine.Preview(ctx, p.grace, CreateAccountKind, CreateAccountParameters{Request: p.request(t, "Ada Example", "ada", Engineer), CreatedBy: p.grace}); err == nil {
		t.Error("a second account for ada previews")
	}
	p.request(t, "Ada Example", "ada", Engineer)

	// Only a disabled account's name is replaced.
	if _, err := p.svc.ReplaceNameParametersFor(ctx, ada.ID, SuggestedLabel(ada), p.grace); !errors.Is(err, ErrNotDisabled) {
		t.Errorf("replacing an active account's name: %v, want ErrNotDisabled", err)
	}
	p.run(t, DisableAccountKind, PersonParameters{Person: ada.ID})
	if _, err := p.svc.ReplaceNameParametersFor(ctx, ada.ID, "former ⟦user:1⟧", p.grace); err == nil {
		t.Error("a label holding the marks of a number passes")
	}

	label := SuggestedLabel(ada)
	if want := fmt.Sprintf("former engineer %d", ada.ID); label != want {
		t.Errorf("the suggested label is %q, want %q", label, want)
	}
	params, err := p.svc.ReplaceNameParametersFor(ctx, ada.ID, label, p.grace)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := p.engine.Preview(ctx, p.grace, ReplaceNameKind, params)
	if err != nil {
		t.Fatal(err)
	}
	former := FormerUsername(ada.ID)
	wantSteps := []string{
		fmt.Sprintf("Replace the name of Ada Example with the label \"%s\", and the user name ada with %s, removing their SSH keys", label, former),
		fmt.Sprintf("rename to %s on machine %d", former, lab1),
		"reach the copies",
	}
	var got []string
	for _, s := range preview.Steps {
		got = append(got, s.Name)
	}
	if !slices.Equal(got, wantSteps) || !slices.Contains(preview.ApprovalReasons, "it changes access") || preview.Steps[0].Effects.Undoable {
		t.Fatalf("the preview is %q, %q, %+v; want %q, an access change that cannot be undone", got, preview.ApprovalReasons, preview.Steps[0].Effects, wantSteps)
	}

	// The copies fail once; a retry finds the same steps, and ends it.
	if err := p.engine.Approve(ctx, preview.ChangeID, p.grace, p.nextCode(p.secret), "Ada asked to be erased"); err != nil {
		t.Fatal(err)
	}
	report, err := p.engine.Start(ctx, preview.ChangeID, p.grace)
	if err != nil || report.State != changes.Failed {
		t.Fatalf("the first run: %s, %v; want it failed at the copies", report.State, err)
	}
	report, err = p.engine.Retry(ctx, preview.ChangeID, p.grace)
	if err != nil || report.State != changes.Succeeded || copies.done != 1 {
		t.Fatalf("the retry: %s, %v, copies reached %d times", report.State, err, copies.done)
	}

	after, err := p.svc.Person(ctx, ada.ID)
	if err != nil || after.Name != label || after.Username != former || !after.Replaced || after.State != Disabled {
		t.Errorf("Ada is now %+v, %v", after, err)
	}
	if list, _ := p.svc.Keys(ctx, ada.ID); len(list) != 0 {
		t.Errorf("the profile keeps %d keys", len(list))
	}
	// Every text the record keeps names the label; no row holds the name,
	// nor the user name.
	// The stand-in for the machines renames nothing there; the machines'
	// own test does.
	if found := p.holding(t, "Ada Example|\\mada\\M"); !slices.Equal(found, []string{"live.machine_accounts"}) {
		t.Errorf("the name or user name stays in %q", found)
	}
	report, _ = p.engine.Report(ctx, preview.ChangeID)
	if name := report.Steps[0].Name; !strings.HasPrefix(name, "Replace the name of "+label+" with the label") {
		t.Errorf("the change's page reads %q", name)
	}
	var summaries int
	if err := p.db.Core.QueryRow(ctx, "SELECT count(*) FROM history.entries WHERE summary LIKE '%' || $1 || '%'", label).Scan(&summaries); err != nil || summaries < 3 {
		t.Errorf("%d history entries name the label, %v; want the creation, the disabling and the replacement", summaries, err)
	}

	// The account stays disabled for good, and its name is replaced once.
	if _, err := p.engine.Preview(ctx, p.grace, EnableAccountKind, PersonParameters{Person: ada.ID}); !errors.Is(err, ErrReplaced) {
		t.Errorf("enabling a replaced account: %v, want ErrReplaced", err)
	}
	if _, err := p.svc.ReplaceNameParametersFor(ctx, ada.ID, "someone else", p.grace); !errors.Is(err, ErrReplaced) {
		t.Errorf("replacing it again: %v, want ErrReplaced", err)
	}
}
