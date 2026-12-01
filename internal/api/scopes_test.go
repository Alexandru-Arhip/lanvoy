package api

import (
	"encoding/base32"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

// newPerson creates an account as Grace, has its person set it up in a
// browser of their own, signs them in, and returns that browser and the
// person's id.
func (f *fixture) newPerson(t *testing.T, name, username, role string) (*fixture, int64) {
	t.Helper()
	f.runChange(t, "/people", fmt.Sprintf(`{"name": %q, "username": %q, "role": %q}`, name, username, role))
	_, body := f.do(t, http.MethodGet, "/people", "")
	people := decode[[]Account](t, body)
	i := slices.IndexFunc(people, func(a Account) bool { return a.Username == username })
	if i < 0 {
		t.Fatalf("no account %s in %s", username, body)
	}
	id := people[i].Person
	resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/people/%d/setup-code", id), "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("make a setup code: %d %s", resp.StatusCode, body)
	}
	code := decode[SetupCode](t, body).Code
	g := f.another()
	start, _ := json.Marshal(SetupStart{Code: code, Password: username + "'s own long password"})
	resp, body = g.do(t, http.MethodPost, "/setup/start", string(start))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("start the setup: %d %s", resp.StatusCode, body)
	}
	g.secret, _ = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ReplaceAll(decode[SetupAuthenticator](t, body).Text, " ", ""))
	finish, _ := json.Marshal(SetupFinish{Code: code, Totp: totp.Code(g.secret, totp.Step(f.clock.Now()))})
	if resp, body := g.do(t, http.MethodPost, "/setup/finish", string(finish)); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("finish the setup: %d %s", resp.StatusCode, body)
	}
	if resp, body := g.signIn(t, username, username+"'s own long password", g.code()); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("%s signs in: %d %s", username, resp.StatusCode, body)
	}
	return g, id
}

func TestOnlyAnAdminWhoCoversAMachineApprovesAChangeReachingIt(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	var lab1 int64
	if err := f.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, host_name, distribution, version, kernel, started_at, time_zone)
		VALUES (gen_random_uuid(), '192.168.150.11', 'adopted', now(), now(), 'lab-1', 'debian', '13', '6.12', now(), 'Etc/UTC') RETURNING id`).Scan(&lab1); err != nil {
		t.Fatalf("add lab-1: %v", err)
	}
	if _, err := f.db.Superuser.Exec(t.Context(),
		"INSERT INTO accounts.scopes (person_id, machine_id, level, given_at) VALUES ($1, $2, 'whole', now())", f.grace, lab1); err != nil {
		t.Fatalf("give Grace lab-1: %v", err)
	}
	bob, bobID := f.newPerson(t, "Bob Example", "bob", "admin")

	// Bob, an admin outside lab-1, needs Grace's approval to mark it.
	resp, body := bob.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/approval", lab1), `{"required": true}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("preview: %d %s", resp.StatusCode, body)
	}
	p := decode[Preview](t, body)
	if !slices.Contains(p.ApprovalReasons, "it reaches outside its requester's scopes: lab-1") {
		t.Errorf("Bob's change needs approval for %q, want lab-1 outside his scopes", p.ApprovalReasons)
	}
	approval := func(who *fixture) reply {
		resp, _ := who.do(t, http.MethodPost, fmt.Sprintf("/changes/%d/approval", p.Change), fmt.Sprintf(`{"code": %q, "reason": "the test"}`, who.code()))
		return resp
	}
	if resp := approval(bob); resp.StatusCode != http.StatusForbidden {
		t.Errorf("Bob approving his own change outside his scopes: %d, want 403", resp.StatusCode)
	}
	if resp := approval(f); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("Grace approving: %d", resp.StatusCode)
	}
	if resp, body := bob.do(t, http.MethodPost, fmt.Sprintf("/changes/%d/start", p.Change), ""); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start: %d %s", resp.StatusCode, body)
	}
	f.waitFor(t, p.Change, ReportStateSucceeded)
	if _, body := f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d", lab1), ""); !decode[Machine](t, body).ApprovalForEveryChange {
		t.Errorf("lab-1 is %s, want it marked", body)
	}

	// Given the whole scope, Bob's changes there need approval only for the
	// mark.
	f.runChange(t, fmt.Sprintf("/people/%d/scopes", bobID), fmt.Sprintf(`{"machine": %d, "level": "whole"}`, lab1))
	_, body = f.do(t, http.MethodGet, "/people", "")
	people := decode[[]Account](t, body)
	i := slices.IndexFunc(people, func(a Account) bool { return a.Person == bobID })
	if i < 0 || len(people[i].Scopes) != 1 || value(people[i].Scopes[0].HostName) != "lab-1" || people[i].Scopes[0].Level != ScopeLevelWhole {
		t.Errorf("the people are %s, want Bob with the whole of lab-1", body)
	}
	_, body = bob.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/approval", lab1), `{"required": false}`)
	if got := decode[Preview](t, body).ApprovalReasons; !slices.Equal(got, []string{"it changes access", "lab-1 needs approval for every change"}) {
		t.Errorf("Bob unmarking lab-1 needs approval for %q", got)
	}
}
