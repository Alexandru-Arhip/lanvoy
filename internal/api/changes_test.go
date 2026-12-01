package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// signedIn returns a fixture whose client is signed in as the admin.
func signedIn(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	if resp, body := f.signIn(t, testUsername, testPassword, f.code()); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("sign in: %d %s", resp.StatusCode, body)
	}
	return f
}

// decode reads a JSON body into v.
func decode[T any](t *testing.T, body string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return v
}

func emergencyKey(t *testing.T) string {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatalf("make a public key: %v", err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))) + " it-safe"
}

// waitFor fetches a change until it reaches state, or fails after 5 seconds.
func (f *fixture) waitFor(t *testing.T, change int64, state ReportState) Report {
	t.Helper()
	return f.waitUntil(t, change, string(state), func(r Report) bool { return r.State == state })
}

// waitUntil reads the change until ok holds of its report, for 5 seconds at
// most; want says what ok waits for.
func (f *fixture) waitUntil(t *testing.T, change int64, want string, ok func(Report) bool) Report {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, body := f.do(t, http.MethodGet, fmt.Sprintf("/changes/%d", change), "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("get the change: %d %s", resp.StatusCode, body)
		}
		report := decode[Report](t, body)
		if ok(report) {
			return report
		}
		if time.Now().After(deadline) {
			t.Fatalf("the change is %s after 5 seconds, want %s", report.State, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAChangeGoesFromPreviewToReport(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	key := emergencyKey(t)

	resp, body := f.do(t, http.MethodPost, "/emergency-keys", fmt.Sprintf(`{"keys": [%q]}`, key))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("preview: %d %s", resp.StatusCode, body)
	}
	p := decode[Preview](t, body)
	if !slices.Contains(p.ApprovalReasons, "it changes access") || len(p.Steps) != 1 {
		t.Errorf("the preview is %+v, want one step of an access change", p)
	}
	path := fmt.Sprintf("/changes/%d", p.Change)

	if resp, body := f.do(t, http.MethodPost, path+"/start", ""); resp.StatusCode != http.StatusConflict || !strings.Contains(body, "approval") {
		t.Errorf("starting unapproved: %d %s, want 409 asking for approval", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, path+"/approval", fmt.Sprintf(`{"code": %q}`, f.code())); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("approving one's own change without a reason: %d %s, want 400", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, path+"/approval", `{"code": "000000", "reason": "the lab"}`); resp.StatusCode != http.StatusForbidden {
		t.Errorf("approving with a wrong code: %d %s, want 403", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, path+"/approval", fmt.Sprintf(`{"code": %q, "reason": "the lab"}`, f.code())); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("approve: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, path+"/start", ""); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start: %d %s", resp.StatusCode, body)
	}

	report := f.waitFor(t, p.Change, ReportStateSucceeded)
	if report.RequestedBy.Name != "Grace Example" || report.Approval == nil || !report.Approval.SelfApproval ||
		len(report.Runs) != 1 || report.Runs[0].StartedBy.Name != "Grace Example" || report.Steps[0].Result != StepReportResultSucceeded {
		t.Errorf("the report is %+v, want Grace's change, self-approved, started by her, its step succeeded", report)
	}
	if resp, body := f.do(t, http.MethodGet, "/emergency-keys", ""); decode[EmergencyKeys](t, body).Keys[0] != key {
		t.Errorf("the registered keys: %d %s, want the key", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, path+"/start", ""); resp.StatusCode != http.StatusConflict {
		t.Errorf("starting again: %d %s, want 409", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, path+"/undo", ""); resp.StatusCode != http.StatusConflict {
		t.Errorf("undoing a change that cannot be undone: %d %s, want 409", resp.StatusCode, body)
	}

	resp, body = f.do(t, http.MethodGet, fmt.Sprintf("/history?person=%d", f.grace), "")
	entries := decode[[]Entry](t, body)
	var kinds []EntryKind
	for _, e := range entries {
		kinds = append(kinds, e.Kind)
	}
	for _, want := range []EntryKind{EntryKindAccessChange, EntryKindSelfApproval, EntryKindRun} {
		if !slices.Contains(kinds, want) {
			t.Errorf("Grace's history lists %v, want a %s", kinds, want)
		}
	}
	if entries[0].Who != "Grace Example" {
		t.Errorf("the latest entry is by %q, want Grace", entries[0].Who)
	}
}

func TestUnknownThingsAreNotFound(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/changes/999"},
		{http.MethodPost, "/changes/999/start"},
		{http.MethodPost, "/changes/999/undo"},
		{http.MethodGet, "/machines/999"},
		{http.MethodPost, "/machines/999/adopt"},
	} {
		if resp, body := f.do(t, c.method, c.path, ""); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s %s: %d %s, want 404", c.method, c.path, resp.StatusCode, body)
		}
	}
}

func TestMachinesAreListedAndChecked(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	if resp, body := f.do(t, http.MethodGet, "/machines", ""); resp.StatusCode != http.StatusOK || body != "[]\n" {
		t.Errorf("no machines: %d %q, want an empty list", resp.StatusCode, body)
	}

	// A machine connected earlier that has since stopped answering.
	var id int64
	if err := f.db.Core.QueryRow(t.Context(), `
		INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at,
		                           host_name, distribution, version, kernel, started_at, time_zone, reachable)
		VALUES (gen_random_uuid(), '192.168.150.11', 'adopted', now(), now(), 'lab-1', 'debian', '13', '6.12', now(), 'Etc/UTC', false)
		RETURNING id`).Scan(&id); err != nil {
		t.Fatalf("add a machine: %v", err)
	}
	f.connectedOverSSH(t, id)
	_, body := f.do(t, http.MethodGet, "/machines", "")
	if list := decode[[]Machine](t, body); len(list) != 1 || list[0].HostName != "lab-1" || list[0].Reachable {
		t.Errorf("the machines are %+v, want lab-1, unreachable", list)
	}
	resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/time-zone", id), `{"zone": "Europe/Bucharest"}`)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "unreachable since") {
		t.Errorf("a time zone change on an unreachable machine: %d %s, want 422 saying so", resp.StatusCode, body)
	}
}

func TestConnectingNeedsKeptCredentialsAndAMachineThatAnswers(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	if resp, body := f.do(t, http.MethodPost, "/credentials", `{"username": "debian"}`); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("credentials without a secret: %d %s, want 400", resp.StatusCode, body)
	}
	resp, body := f.do(t, http.MethodPost, "/credentials", `{"username": "debian", "password": "correct horse battery"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("keep credentials: %d %s", resp.StatusCode, body)
	}
	handle := decode[CredentialsHandle](t, body).Handle

	resp, body = f.do(t, http.MethodPost, "/machines/connect", fmt.Sprintf(`{"address": "127.0.0.1:1", "credentials": %q}`, handle))
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "reach 127.0.0.1:1") {
		t.Errorf("connecting where nothing answers: %d %s, want 422 saying so", resp.StatusCode, body)
	}
}
