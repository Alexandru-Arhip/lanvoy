package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// upgrade asks for a WebSocket, as a browser does.
var upgrade = []string{
	"Connection", "Upgrade",
	"Upgrade", "websocket",
	"Sec-WebSocket-Version", "13",
	"Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==",
}

// adoptedMachine records an adopted machine that answers, as observation
// would, without reaching it.
func (f *fixture) adoptedMachine(t *testing.T, hostName string) int64 {
	t.Helper()
	var id int64
	if err := f.db.Superuser.QueryRow(t.Context(), `
		INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, host_name, distribution, version, kernel, started_at, time_zone)
		VALUES (gen_random_uuid(), '192.0.2.11', 'adopted', now(), now(), $1, 'debian', '13', '6.12', now(), 'Etc/UTC')
		RETURNING id`, hostName).Scan(&id); err != nil {
		t.Fatalf("add %s: %v", hostName, err)
	}
	f.connectedOverSSH(t, id)
	return id
}

// connectedOverSSH records Lanvoy's access to a machine, as connecting it
// does; the key is no key, since these tests never sign in.
func (f *fixture) connectedOverSSH(t *testing.T, id int64) {
	t.Helper()
	if _, err := f.db.Superuser.Exec(t.Context(),
		"INSERT INTO live.machine_access (machine_id, username, private_key, host_key) VALUES ($1, 'lanvoy', '\\x00', '')", id); err != nil {
		t.Fatalf("record the access to machine %d: %v", id, err)
	}
}

func TestATerminalSaysWhyItCannotOpenBeforeTheUpgrade(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	lab1 := f.adoptedMachine(t, "lab-1")
	check := func() TerminalCheck {
		t.Helper()
		resp, body := f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d/terminal/check", lab1), "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("check: %d %s", resp.StatusCode, body)
		}
		return decode[TerminalCheck](t, body)
	}
	socket := func(headers ...string) (reply, string) {
		t.Helper()
		return f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d/terminal?cols=80&rows=24", lab1), "", append(append([]string(nil), upgrade...), headers...)...)
	}

	// Without a scope, both say why not.
	if c := check(); c.State != NotAllowed || !strings.Contains(c.Reason, "your scopes do not cover the whole of lab-1") {
		t.Errorf("without a scope, the check says %+v", c)
	}
	if resp, body := socket(); resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "your scopes do not cover") {
		t.Errorf("without a scope, the socket answers %d %s, want 403 with the reason", resp.StatusCode, body)
	}

	// Covered, with her account in place, on a machine that asks approval
	// for every change: a grant first.
	for _, sql := range []string{
		"INSERT INTO accounts.scopes (person_id, machine_id, level, given_at) VALUES ($1, $2, 'whole', now())",
		"INSERT INTO live.machine_accounts (person_id, machine_id, username, name, active, keys) VALUES ($1, $2, 'grace', 'Grace Example', true, '{}')",
		"UPDATE live.machines SET approval_for_every_change = true WHERE id = $2 AND $1::bigint IS NOT NULL",
	} {
		if _, err := f.db.Superuser.Exec(t.Context(), sql, f.grace, lab1); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if c := check(); c.State != NeedsGrant || !strings.Contains(c.Reason, "ask for a terminal first") {
		t.Errorf("on a marked machine, the check says %+v", c)
	}
	if resp, body := socket(); resp.StatusCode != http.StatusConflict {
		t.Errorf("on a marked machine, the socket answers %d %s, want 409", resp.StatusCode, body)
	}
	resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/terminal/grant", lab1), "")
	if resp.StatusCode != http.StatusCreated || !strings.Contains(body, "Let Grace Example open one terminal on lab-1 within 15 minutes") {
		t.Errorf("previewing a grant: %d %s", resp.StatusCode, body)
	}

	// Unmarked, it opens; a page of another site is refused at the upgrade
	// all the same.
	if _, err := f.db.Superuser.Exec(t.Context(), "UPDATE live.machines SET approval_for_every_change = false WHERE id = $1", lab1); err != nil {
		t.Fatal(err)
	}
	if c := check(); c.State != Allowed || c.Reason != "" {
		t.Errorf("unmarked, the check says %+v", c)
	}
	if resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/terminal/grant", lab1), ""); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("a grant where none is needed: %d %s, want 422", resp.StatusCode, body)
	}
	if resp, body := socket("Origin", "https://elsewhere.example", "Sec-Fetch-Site", "cross-site"); resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "elsewhere.example") {
		t.Errorf("a socket from another site: %d %s, want 403 naming its origin", resp.StatusCode, body)
	}

	// A machine Lanvoy does not know.
	if resp, _ := f.do(t, http.MethodGet, "/machines/999999/terminal/check", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("checking an unknown machine: %d, want 404", resp.StatusCode)
	}
	if resp, _ := f.do(t, http.MethodGet, "/machines/999999/terminal", "", upgrade...); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a socket to an unknown machine: %d, want 404", resp.StatusCode)
	}
}

func TestAConsoleSaysWhyItCannotOpenBeforeTheUpgrade(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	lab1 := f.adoptedMachine(t, "lab-1")
	check := func() TerminalCheck {
		t.Helper()
		resp, body := f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d/console/check", lab1), "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("check: %d %s", resp.StatusCode, body)
		}
		return decode[TerminalCheck](t, body)
	}
	if c := check(); c.State != NotAllowed || c.Reason != "no console may open there: lab-1 has no management interface; connect one first" {
		t.Errorf("without an interface: %+v", c)
	}
	if _, err := f.db.Superuser.Exec(t.Context(), `
		INSERT INTO live.machine_interfaces (machine_id, protocol, address, certificate, username, password, system_path, cipher_suite,
		                                     uuid, serial_number, connected_at, console_note)
		VALUES ($1, 'ipmi', '10.0.10.22', '', 'lanvoy', '\x00', '', 3, gen_random_uuid()::text, 'S1', now(),
		        'serial-over-LAN is off on the interface')`, lab1); err != nil {
		t.Fatal(err)
	}
	if c := check(); c.State != NotAllowed || !strings.Contains(c.Reason, "lab-1 has no console: serial-over-LAN is off on the interface") {
		t.Errorf("serial-over-LAN off: %+v", c)
	}
	resp, body := f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d/console", lab1), "", upgrade...)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "serial-over-LAN is off") {
		t.Errorf("the socket answers %d %s, want 403 with the reason", resp.StatusCode, body)
	}

	// Offered, covered without an account, on a machine that asks approval
	// for every change: a grant first.
	for _, sql := range []string{
		"UPDATE live.machine_interfaces SET console_note = '', console_address = '10.0.10.22' WHERE machine_id = $2 AND $1::bigint IS NOT NULL",
		"INSERT INTO accounts.scopes (person_id, machine_id, level, given_at) VALUES ($1, $2, 'whole', now())",
		"UPDATE live.machines SET approval_for_every_change = true WHERE id = $2 AND $1::bigint IS NOT NULL",
	} {
		if _, err := f.db.Superuser.Exec(t.Context(), sql, f.grace, lab1); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	if c := check(); c.State != NeedsGrant || c.Reason != "every change on this machine needs approval: ask for a console first" {
		t.Errorf("on a marked machine: %+v", c)
	}
	resp, body = f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/console/grant", lab1), "")
	if resp.StatusCode != http.StatusCreated || !strings.Contains(body, "Let Grace Example open lab-1's console once within 15 minutes") {
		t.Errorf("previewing a grant: %d %s", resp.StatusCode, body)
	}
	_, body = f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d", lab1), "")
	if c := decode[Machine](t, body).ManagementInterface.Console; c == nil || c.Address != "10.0.10.22" || c.Note != "" {
		t.Errorf("the machine's console: %+v", c)
	}
}

func TestATerminalNeedsASession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	lab1 := f.adoptedMachine(t, "lab-1")
	if resp, _ := f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d/terminal", lab1), "", upgrade...); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a socket without a session: %d, want 401", resp.StatusCode)
	}
}
