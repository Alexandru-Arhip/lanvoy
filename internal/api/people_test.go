package api

import (
	"encoding/base32"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"slices"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

// runChange previews a change with a request, approves it as Grace's own
// with a reason, starts it and waits for it to succeed.
func (f *fixture) runChange(t *testing.T, path, body string) {
	t.Helper()
	resp, out := f.do(t, http.MethodPost, path, body)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("preview %s: %d %s", path, resp.StatusCode, out)
	}
	p := decode[Preview](t, out)
	change := fmt.Sprintf("/changes/%d", p.Change)
	if resp, out := f.do(t, http.MethodPost, change+"/approval", fmt.Sprintf(`{"code": %q, "reason": "the test"}`, f.code())); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("approve %s: %d %s", change, resp.StatusCode, out)
	}
	if resp, out := f.do(t, http.MethodPost, change+"/start", ""); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start %s: %d %s", change, resp.StatusCode, out)
	}
	f.waitFor(t, p.Change, ReportStateSucceeded)
}

// another returns the fixture as another browser, without Grace's session.
func (f *fixture) another() *fixture {
	g := *f
	// httptest hands out one client; this one shares only its transport.
	jar, _ := cookiejar.New(nil)
	g.client = &http.Client{Transport: f.https.Client().Transport, Jar: jar}
	return &g
}

func TestAnAdminCreatesAPersonWhoSetsUpAndIsDisabled(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	f.runChange(t, "/people", `{"name": "Ada Example", "username": "ada", "role": "engineer"}`)
	_, body := f.do(t, http.MethodGet, "/people", "")
	people := decode[[]Account](t, body)
	i := slices.IndexFunc(people, func(a Account) bool { return a.Username == "ada" })
	if i < 0 || people[i].State != Pending || people[i].Role != AccountRoleEngineer {
		t.Fatalf("the people are %s, want Ada pending as an engineer", body)
	}
	ada := people[i]
	if resp, body := f.do(t, http.MethodPost, "/people", `{"name": "Ada Again", "username": "ada", "role": "engineer"}`); resp.StatusCode != http.StatusConflict {
		t.Errorf("a taken user name: %d %s, want 409", resp.StatusCode, body)
	}

	resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/people/%d/setup-code", ada.Person), "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("make a setup code: %d %s", resp.StatusCode, body)
	}
	code := decode[SetupCode](t, body).Code

	// Ada, in a browser of her own, sets up without a session.
	g := f.another()
	start := func(password string) (reply, string) {
		b, _ := json.Marshal(SetupStart{Code: code, Password: password})
		return g.do(t, http.MethodPost, "/setup/start", string(b))
	}
	if resp, body := start("short"); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("a short password: %d %s, want 422", resp.StatusCode, body)
	}
	resp, body = start("ada's own long password")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("start the setup: %d %s", resp.StatusCode, body)
	}
	auth := decode[SetupAuthenticator](t, body)
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ReplaceAll(auth.Text, " ", ""))
	if err != nil || auth.Username != "ada" || !strings.HasPrefix(auth.Uri, "otpauth://totp/") {
		t.Fatalf("the authenticator is %+v, %v", auth, err)
	}
	finish := func(totpCode string) reply {
		b, _ := json.Marshal(SetupFinish{Code: code, Totp: totpCode})
		resp, _ := g.do(t, http.MethodPost, "/setup/finish", string(b))
		return resp
	}
	if resp := finish("000000"); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a wrong code from the app: %d, want 401", resp.StatusCode)
	}
	if resp := finish(totp.Code(secret, totp.Step(f.clock.Now()))); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("finish the setup: %d", resp.StatusCode)
	}
	if resp, _ := start("ada's own long password"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("the spent code: %d, want 403", resp.StatusCode)
	}
	f.clock.Advance(totp.Period)
	if resp, body := g.signIn(t, "ada", "ada's own long password", totp.Code(secret, totp.Step(f.clock.Now()))); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("Ada signs in: %d %s", resp.StatusCode, body)
	}

	// An engineer manages no accounts.
	if resp, _ := g.do(t, http.MethodPost, "/people", `{"name": "Bob Example", "username": "bob", "role": "admin"}`); resp.StatusCode != http.StatusForbidden {
		t.Errorf("an engineer creating an account: %d, want 403", resp.StatusCode)
	}

	// Disabling Ada ends her session; the last admin stays.
	f.runChange(t, fmt.Sprintf("/people/%d/disable", ada.Person), "")
	if resp, _ := g.do(t, http.MethodGet, "/session", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("Ada's session after she was disabled: %d, want 401", resp.StatusCode)
	}
	if resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/people/%d/disable", f.grace), ""); resp.StatusCode != http.StatusConflict || !strings.Contains(body, "last admin") {
		t.Errorf("disabling the last admin: %d %s, want 409", resp.StatusCode, body)
	}

	// The history holds the setup, never the code.
	_, body = f.do(t, http.MethodGet, fmt.Sprintf("/history?person=%d", ada.Person), "")
	if !strings.Contains(body, `"kind":"setup code"`) || !strings.Contains(body, `"kind":"account set up"`) || strings.Contains(body, code) {
		t.Errorf("Ada's history is %s, want the setup code issued and the setup, without the code", body)
	}

	// Disabled, Ada's name can give way to a label, offered by her role and
	// number; an active account's cannot.
	_, body = f.do(t, http.MethodGet, "/people", "")
	people = decode[[]Account](t, body)
	i = slices.IndexFunc(people, func(a Account) bool { return a.Person == ada.Person })
	label := fmt.Sprintf("former engineer %d", ada.Person)
	if people[i].Replaced || people[i].SuggestedLabel == nil || *people[i].SuggestedLabel != label {
		t.Fatalf("Ada disabled is %+v, want %q offered", people[i], label)
	}
	if resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/people/%d/replace-name", f.grace), `{"label": "former admin"}`); resp.StatusCode != http.StatusConflict {
		t.Errorf("replacing an active admin's name: %d %s, want 409", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/people/%d/replace-name", ada.Person), `{"label": " "}`); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("an empty label: %d %s, want 422", resp.StatusCode, body)
	}
	f.runChange(t, fmt.Sprintf("/people/%d/replace-name", ada.Person), fmt.Sprintf(`{"label": %q}`, label))
	_, body = f.do(t, http.MethodGet, "/people", "")
	people = decode[[]Account](t, body)
	i = slices.IndexFunc(people, func(a Account) bool { return a.Person == ada.Person })
	former := fmt.Sprintf("former%d", ada.Person)
	if p := people[i]; p.Name != label || p.Username != former || !p.Replaced || p.SuggestedLabel != nil || p.State != Disabled {
		t.Errorf("Ada replaced is %+v, want %q, %s, disabled for good", p, label, former)
	}
	_, body = f.do(t, http.MethodGet, fmt.Sprintf("/history?person=%d", ada.Person), "")
	if strings.Contains(body, "Ada") || strings.Contains(body, `ada `) || !strings.Contains(body, label) {
		t.Errorf("the history after the replacement is %s, want the label alone", body)
	}
	if resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/people/%d/enable", ada.Person), ""); resp.StatusCode != http.StatusConflict {
		t.Errorf("enabling a replaced account: %d %s, want 409", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/people/%d/replace-name", ada.Person), `{"label": "someone"}`); resp.StatusCode != http.StatusConflict {
		t.Errorf("replacing the name again: %d %s, want 409", resp.StatusCode, body)
	}
}
