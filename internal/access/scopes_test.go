package access

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// addMachine records a machine as connecting one would, and returns its id.
func (p *people) addMachine(t *testing.T, hostName string) int64 {
	t.Helper()
	var id int64
	if err := p.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, host_name, distribution, version, kernel, started_at, time_zone)
		VALUES (gen_random_uuid(), '192.168.150.' || (10 + (SELECT count(*) FROM live.machines)), 'adopted', now(), now(), $1, 'debian', '13', '6.12', now(), 'Etc/UTC')
		RETURNING id`, hostName).Scan(&id); err != nil {
		t.Fatalf("add %s: %v", hostName, err)
	}
	return id
}

// give gives person a scope directly, as a migration or a test would.
func (p *people) give(t *testing.T, person, machine int64, level ScopeLevel) {
	t.Helper()
	if _, err := p.db.Superuser.Exec(t.Context(),
		"INSERT INTO accounts.scopes (person_id, machine_id, level, given_at) VALUES ($1, $2, $3, $4)", person, machine, level, time.Now()); err != nil {
		t.Fatalf("give a scope: %v", err)
	}
}

func TestAChangeOutsideTheRequestersScopesOrOnAMarkedMachineNeedsApproval(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ctx := t.Context()
	lab1, lab2 := p.addMachine(t, "lab-1"), p.addMachine(t, "lab-2")
	ada := p.create(t, "Ada Example", "ada", Engineer)
	targets := []string{fmt.Sprintf("machine:%d", lab1), fmt.Sprintf("machine:%d", lab2), "Lanvoy's backups"}

	reasons, err := p.svc.ScopeReasons(ctx, ada.ID, targets)
	if err != nil || !slices.Equal(reasons, []string{"it reaches outside its requester's scopes: lab-1, lab-2"}) {
		t.Errorf("Ada without scopes: %q, %v", reasons, err)
	}
	// Only a whole scope covers a machine itself.
	p.give(t, ada.ID, lab1, Whole)
	p.give(t, ada.ID, lab2, Guests)
	if reasons, _ := p.svc.ScopeReasons(ctx, ada.ID, targets); !slices.Equal(reasons, []string{"it reaches outside its requester's scopes: lab-2"}) {
		t.Errorf("Ada with the whole of lab-1 and the guests of lab-2: %q", reasons)
	}
	if reasons, _ := p.svc.ScopeReasons(ctx, ada.ID, []string{"Lanvoy's backups"}); reasons != nil {
		t.Errorf("a change on Lanvoy's own settings: %q, want none from scopes", reasons)
	}

	// A marked machine asks approval for every change, whoever asks.
	p.give(t, p.grace, lab1, Whole)
	p.run(t, SetEveryChangeKind, SetEveryChangeParameters{Machine: lab1, Required: true})
	if reasons, _ := p.svc.ScopeReasons(ctx, p.grace, targets[:1]); !slices.Equal(reasons, []string{"lab-1 needs approval for every change"}) {
		t.Errorf("Grace on marked lab-1: %q", reasons)
	}
}

func TestOnlyAnAdminWhoseScopesCoverAChangeApprovesIt(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ctx := t.Context()
	lab1, orphan := p.addMachine(t, "lab-1"), p.addMachine(t, "lab-9")
	p.give(t, p.grace, lab1, Whole)
	bob := p.create(t, "Bob Example", "bob", Admin)
	p.setUp(t, bob, "a password long enough")
	ada := p.create(t, "Ada Example", "ada", Engineer)
	p.setUp(t, ada, "a password long enough")
	p.give(t, ada.ID, lab1, Whole)
	onLab1 := []string{fmt.Sprintf("machine:%d", lab1)}

	for _, c := range []struct {
		who     string
		person  int64
		targets []string
		may     bool
	}{
		{"Grace, who covers lab-1", p.grace, onLab1, true},
		{"Bob, an admin who does not", bob.ID, onLab1, false},
		{"Ada, an engineer who does", ada.ID, onLab1, false},
		{"Bob, on a machine no admin covers", bob.ID, []string{fmt.Sprintf("machine:%d", orphan)}, true},
		{"Bob, on Lanvoy's own settings", bob.ID, []string{"Lanvoy's backups"}, true},
	} {
		if may, err := p.svc.MayApprove(ctx, c.person, c.targets); err != nil || may != c.may {
			t.Errorf("%s may approve: %t, %v; want %t", c.who, may, err, c.may)
		}
	}
}

func TestAnAdminGivesAndRemovesScopes(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ctx := t.Context()
	lab1 := p.addMachine(t, "lab-1")
	p.give(t, p.grace, lab1, Whole)
	ada := p.create(t, "Ada Example", "ada", Engineer)

	params, err := p.svc.GiveScopeParametersFor(ctx, ada.ID, lab1, Guests)
	if err != nil {
		t.Fatalf("parameters: %v", err)
	}
	given := p.run(t, GiveScopeKind, params)
	if given.Steps[0].Name != "Give Ada Example (ada) the guests scope on lab-1" {
		t.Errorf("the step reads %q", given.Steps[0].Name)
	}
	params, _ = p.svc.GiveScopeParametersFor(ctx, ada.ID, lab1, Whole)
	widened := p.run(t, GiveScopeKind, params)
	if scopes, _ := p.svc.Scopes(ctx, ada.ID); len(scopes) != 1 || scopes[0].Level != Whole || scopes[0].HostName != "lab-1" {
		t.Errorf("Ada's scopes are %+v, want the whole of lab-1", scopes)
	}

	// Undoing the widening gives back the guests scope; removing it leaves
	// none, and undoing that gives it back.
	preview, err := p.engine.Undo(ctx, widened.ChangeID, p.grace)
	if err != nil {
		t.Fatalf("undo: %v", err)
	}
	p.finish(t, preview, p.grace, p.secret)
	if scopes, _ := p.svc.Scopes(ctx, ada.ID); len(scopes) != 1 || scopes[0].Level != Guests {
		t.Errorf("after the undo Ada holds %+v, want the guests scope", scopes)
	}
	remove, err := p.svc.RemoveScopeParametersFor(ctx, ada.ID, lab1)
	if err != nil {
		t.Fatalf("parameters: %v", err)
	}
	removed := p.run(t, RemoveScopeKind, remove)
	if scopes, _ := p.svc.Scopes(ctx, ada.ID); len(scopes) != 0 {
		t.Errorf("after the removal Ada holds %+v", scopes)
	}
	preview, err = p.engine.Undo(ctx, removed.ChangeID, p.grace)
	if err != nil {
		t.Fatalf("undo the removal: %v", err)
	}
	p.finish(t, preview, p.grace, p.secret)
	if scopes, _ := p.svc.Scopes(ctx, ada.ID); len(scopes) != 1 || scopes[0].Level != Guests {
		t.Errorf("after undoing the removal Ada holds %+v, want the guests scope", scopes)
	}
}
