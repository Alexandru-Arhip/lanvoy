package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/mail/mailtest"
)

func TestAnAdminSetsUpEmailAndSendsATest(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	m := mailtest.New(t, mailtest.Options{Username: "lanvoy", Password: "correct horse battery"})

	if _, body := f.do(t, http.MethodGet, "/mail", ""); body != "{}\n" && body != "{}" {
		t.Errorf("the mail settings before any are %s", body)
	}
	if resp, body := f.do(t, http.MethodPost, "/mail/test", ""); resp.StatusCode != http.StatusConflict {
		t.Errorf("a test before email is set up: %d %s, want 409", resp.StatusCode, body)
	}
	username, password := "lanvoy", "correct horse battery"
	settings := NewMailSettings{
		Host: m.Host, Port: m.Port, Security: MailSecurityStarttls, Username: &username, Password: &password,
		Sender: "lanvoy@example.com", Recipients: []string{" ops@example.com ", ""},
	}
	untrusted, _ := json.Marshal(settings)
	if resp, body := f.do(t, http.MethodPost, "/mail", string(untrusted)); resp.StatusCode != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "certificate") {
		t.Errorf("a server whose certificate no trusted authority signed: %d %s, want 422", resp.StatusCode, body)
	}
	plain := settings
	plain.Security = MailSecurityNone
	refused, _ := json.Marshal(plain)
	if resp, body := f.do(t, http.MethodPost, "/mail", string(refused)); resp.StatusCode != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "encrypted connection") {
		t.Errorf("a password over no encryption: %d %s, want 422", resp.StatusCode, body)
	}

	settings.Authority = &m.Authority
	good, _ := json.Marshal(settings)
	resp, body := f.do(t, http.MethodPost, "/mail", string(good))
	if resp.StatusCode != http.StatusCreated || strings.Contains(body, password) {
		t.Fatalf("preview: %d %s", resp.StatusCode, body)
	}
	p := decode[Preview](t, body)
	if len(p.ApprovalReasons) == 0 || len(p.Steps) != 1 || !strings.Contains(p.Steps[0].Name, "with STARTTLS, signed in as lanvoy, from lanvoy@example.com to ops@example.com") {
		t.Errorf("the preview is %+v, want an access change needing approval", p)
	}
	path := fmt.Sprintf("/changes/%d", p.Change)
	if resp, body := f.do(t, http.MethodPost, path+"/approval", fmt.Sprintf(`{"code": %q, "reason": "the company's mail server"}`, f.code())); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("approve: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, path+"/start", ""); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start: %d %s", resp.StatusCode, body)
	}
	f.waitFor(t, p.Change, ReportStateSucceeded)

	_, body = f.do(t, http.MethodGet, "/mail", "")
	got := decode[MailSetup](t, body)
	if s := got.Settings; s == nil || s.Host != m.Host || s.Port != m.Port || s.Security != MailSecurityStarttls || !s.HasAuthority ||
		s.Username == nil || *s.Username != "lanvoy" || s.Sender != "lanvoy@example.com" || strings.Join(s.Recipients, " ") != "ops@example.com" ||
		s.Link != f.https.URL || strings.Contains(body, password) {
		t.Errorf("the mail settings are %s", body)
	}

	if resp, body := f.do(t, http.MethodPost, "/mail/test", ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("test: %d %s", resp.StatusCode, body)
	}
	if sent := m.Messages(); len(sent) != 1 || !strings.Contains(sent[0].Data, "Grace Example sent this test") {
		t.Errorf("the server took %+v", sent)
	}
	m.Refuse("554 5.7.1 Rejected")
	if resp, body := f.do(t, http.MethodPost, "/mail/test", ""); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "554 5.7.1 Rejected") {
		t.Errorf("a refused test: %d %s, want 422 with the server's answer", resp.StatusCode, body)
	}
}

func TestOnlyAnAdminSetsUpEmail(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	ctx := contextWith(t.Context(), access.Session{PersonID: f.grace, Role: access.Engineer}, "127.0.0.1")
	if _, err := f.server.PreviewMail(ctx, PreviewMailRequestObject{Body: &NewMailSettings{}}); err == nil || !strings.Contains(err.Error(), "only admins") {
		t.Errorf("an engineer's settings: %v, want a refusal", err)
	}
	if _, err := f.server.TestMail(ctx, TestMailRequestObject{}); err == nil || !strings.Contains(err.Error(), "only admins") {
		t.Errorf("an engineer's test: %v, want a refusal", err)
	}
}
