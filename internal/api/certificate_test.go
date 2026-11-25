package api

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/certificate"
	"github.com/Alexandru-Arhip/lanvoy/internal/tlscert"
)

// newCertificate returns a certificate for hosts and its key, as JSON for
// POST /certificate.
func newCertificate(t *testing.T, hosts ...string) (string, string) {
	t.Helper()
	certPEM, keyPEM, err := tlscert.Generate(hosts, time.Now())
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	body, _ := json.Marshal(NewCertificate{Certificate: string(certPEM), Key: string(keyPEM)})
	return string(body), string(certPEM)
}

func TestAnAdminReplacesTheCertificateAsAnAccessChange(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	if resp, body := f.do(t, http.MethodGet, "/certificate", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("the certificate of an empty record: %d %s, want 404", resp.StatusCode, body)
	}

	// The test server is open at 127.0.0.1.
	wrongName, _ := newCertificate(t, "lanvoy.example.com")
	if resp, body := f.do(t, http.MethodPost, "/certificate", wrongName); resp.StatusCode != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "does not name 127.0.0.1") {
		t.Errorf("a certificate for another name: %d %s, want 422 naming the address", resp.StatusCode, body)
	}
	good, certPEM := newCertificate(t, "127.0.0.1")
	_, otherKey, _ := tlscert.Generate([]string{"127.0.0.1"}, time.Now())
	mismatched, _ := json.Marshal(NewCertificate{Certificate: certPEM, Key: string(otherKey)})
	if resp, body := f.do(t, http.MethodPost, "/certificate", string(mismatched)); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("another certificate's key: %d %s, want 422", resp.StatusCode, body)
	}

	resp, body := f.do(t, http.MethodPost, "/certificate", good)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("preview: %d %s", resp.StatusCode, body)
	}
	if strings.Contains(body, "PRIVATE KEY") {
		t.Error("the preview sends the key back")
	}
	p := decode[Preview](t, body)
	if !slices.Contains(p.ApprovalReasons, "it changes access") {
		t.Errorf("the preview is %+v, want an access change", p)
	}
	path := fmt.Sprintf("/changes/%d", p.Change)
	if resp, body := f.do(t, http.MethodPost, path+"/approval", fmt.Sprintf(`{"code": %q, "reason": "the company's certificate"}`, f.code())); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("approve: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, path+"/start", ""); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start: %d %s", resp.StatusCode, body)
	}
	f.waitFor(t, p.Change, ReportStateSucceeded)

	_, body = f.do(t, http.MethodGet, "/certificate", "")
	served := decode[Certificate](t, body)
	block, _ := pem.Decode([]byte(certPEM))
	if served.Fingerprint != certificate.Fingerprint(block.Bytes) || !slices.Contains(served.Names, "127.0.0.1") {
		t.Errorf("the certificate served is %+v, want the one given", served)
	}
}

func TestOnlyAnAdminReplacesTheCertificate(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	good, _ := newCertificate(t, "127.0.0.1")
	var body NewCertificate
	_ = json.Unmarshal([]byte(good), &body)
	ctx := t.Context()
	ctx = contextWith(ctx, access.Session{PersonID: f.grace, Role: access.Engineer}, "127.0.0.1")
	if _, err := f.server.PreviewCertificate(ctx, PreviewCertificateRequestObject{Body: &body}); err == nil ||
		!strings.Contains(err.Error(), "only admins") {
		t.Errorf("an engineer's replacement: %v, want a refusal", err)
	}
}

// contextWith carries a session and a host, as withSession hands them to
// handlers.
func contextWith(ctx context.Context, s access.Session, host string) context.Context {
	return context.WithValue(context.WithValue(ctx, sessionKey, s), hostKey, host)
}
