//go:build lab

package labtest

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

// transport speaks HTTPS to the lab's Lanvoy, whose certificate no authority
// the test trusts has signed; tests compare its fingerprint instead.
var transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // The fingerprint is checked.

// Admin is an admin of the Lanvoy at a lab address, signing in over HTTPS as
// Lanvoy's own pages do.
type Admin struct {
	Username string
	Password string
	Secret   []byte
	host     string
	lastStep int64 // The time step of the last code used.
	client   *http.Client
}

// At returns the same admin, of the Lanvoy at another host, as after a
// restore onto another machine.
func (a *Admin) At(host string) *Admin {
	b := NewAdmin(host, a.Username, a.Password)
	b.Secret, b.lastStep = a.Secret, a.lastStep
	return b
}

// NewAdmin returns an admin of the Lanvoy at host.
func NewAdmin(host, username, password string) *Admin {
	jar, _ := cookiejar.New(nil)
	return &Admin{Username: username, Password: password, host: host,
		client: &http.Client{Timeout: 10 * time.Second, Transport: transport, Jar: jar}}
}

// Enroll answers the console's question for a code, from the secret it
// showed.
func (a *Admin) Enroll(c *Console) {
	c.t.Helper()
	shown := c.WaitFor("Code from the app: ")
	link, err := url.Parse(regexp.MustCompile(`otpauth://\S+`).FindString(shown))
	if err != nil {
		c.t.Fatalf("read the authenticator link: %v", err)
	}
	if a.Secret, err = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(link.Query().Get("secret")); err != nil {
		c.t.Fatalf("read the secret: %v", err)
	}
	a.lastStep = 0
	c.TypeIn(a.Code())
}

// Code returns a code no one used yet, waiting for the next step if needed.
func (a *Admin) Code() string {
	for totp.Step(time.Now()) <= a.lastStep {
		time.Sleep(time.Second)
	}
	a.lastStep = totp.Step(time.Now())
	return totp.Code(a.Secret, a.lastStep)
}

// Do sends a request with the headers Lanvoy's pages send, and returns the
// status and the body.
func (a *Admin) Do(t *testing.T, method, path string, body []byte) (int, []byte) {
	t.Helper()
	status, out, err := a.TryDo(t, method, path, body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return status, out
}

// TryDo is Do for a Lanvoy that may be restarting, as during an update.
func (a *Admin) TryDo(t *testing.T, method, path string, body []byte) (int, []byte, error) {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), method, "https://"+a.host+"/api/v1"+path, bytes.NewReader(body))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Origin", "https://"+a.host)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := a.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(resp.Body)
	return resp.StatusCode, out, err
}

// TrySignIn signs in and returns the status.
func (a *Admin) TrySignIn(t *testing.T) int {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": a.Username, "password": a.Password, "code": a.Code()})
	status, _ := a.Do(t, http.MethodPost, "/session", body)
	return status
}

// SignIn signs in, or fails the test.
func (a *Admin) SignIn(t *testing.T) {
	t.Helper()
	if status := a.TrySignIn(t); status != http.StatusNoContent {
		t.Fatalf("%s signs in: %d, want 204", a.Username, status)
	}
}

// Get reads a JSON answer into v.
func (a *Admin) Get(t *testing.T, path string, v any) {
	t.Helper()
	status, body := a.Do(t, http.MethodGet, path, nil)
	if status != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, status, body)
	}
	if err := json.Unmarshal(body, v); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
}

// Flag is something someone should act on.
type Flag struct {
	Subject string
	Level   string
	Message string
}

// Flags lists the raised flags.
func (a *Admin) Flags(t *testing.T) []Flag {
	t.Helper()
	var list []Flag
	a.Get(t, "/flags", &list)
	return list
}

// Notice is a recovery the signed-in admin is yet to be shown.
type Notice struct {
	ID   int64 `json:"id"`
	Kind string
}

// Notices lists the signed-in admin's notices.
func (a *Admin) Notices(t *testing.T) []Notice {
	t.Helper()
	var session struct{ Notices []Notice }
	a.Get(t, "/session", &session)
	return session.Notices
}

// Dismiss dismisses a notice.
func (a *Admin) Dismiss(t *testing.T, id int64) {
	t.Helper()
	if status, body := a.Do(t, http.MethodDelete, fmt.Sprintf("/session/notices/%d", id), nil); status != http.StatusNoContent {
		t.Fatalf("dismiss notice %d: %d %s", id, status, body)
	}
}

// RunChange previews a change with a request, approves it as one's own with
// a fresh code when it needs approval, starts it, waits until it succeeds,
// and returns its id.
func (a *Admin) RunChange(t *testing.T, method, path string, body []byte) int64 {
	t.Helper()
	status, out := a.Do(t, method, path, body)
	if status != http.StatusCreated {
		t.Fatalf("%s %s: %d %s", method, path, status, out)
	}
	var preview struct {
		Change          int64
		ApprovalReasons []string
	}
	_ = json.Unmarshal(out, &preview)
	change := fmt.Sprintf("/changes/%d", preview.Change)
	if len(preview.ApprovalReasons) > 0 {
		approval, _ := json.Marshal(map[string]string{"code": a.Code(), "reason": "the lab"})
		if status, out := a.Do(t, http.MethodPost, change+"/approval", approval); status != http.StatusNoContent {
			t.Fatalf("approve %s: %d %s", change, status, out)
		}
	}
	if status, out := a.Do(t, http.MethodPost, change+"/start", nil); status != http.StatusAccepted {
		t.Fatalf("start %s: %d %s", change, status, out)
	}
	deadline := time.Now().Add(time.Minute)
	for {
		var report struct{ State string }
		a.Get(t, change, &report)
		if report.State == "succeeded" {
			return preview.Change
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s is %s after a minute, want succeeded", change, report.State)
		}
		time.Sleep(time.Second)
	}
}

// Serves reports whether Lanvoy at host answers over HTTPS, as it does before
// anyone signs in.
func Serves(t *testing.T, host string) bool {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+host+"/api/v1/session", nil)
	resp, err := (&http.Client{Timeout: 5 * time.Second, Transport: transport}).Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusUnauthorized
}

// WaitForHTTPS waits up to a minute until Lanvoy at host answers over HTTPS.
func WaitForHTTPS(t *testing.T, host string) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); !Serves(t, host); time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("Lanvoy does not answer over HTTPS at %s", host)
		}
	}
}

// ServedFingerprint returns the SHA-256 fingerprint of the certificate
// Lanvoy at host serves, as browsers show it.
func ServedFingerprint(t *testing.T, host string) string {
	t.Helper()
	sum := sha256.Sum256(served(t, host).Raw)
	pairs := make([]string, len(sum))
	for i, b := range sum {
		pairs[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(pairs, ":")
}

// ServedAddresses lists the addresses the certificate Lanvoy serves at host
// names.
func ServedAddresses(t *testing.T, host string) []string {
	t.Helper()
	var list []string
	for _, ip := range served(t, host).IPAddresses {
		list = append(list, ip.String())
	}
	return list
}

// served returns the certificate Lanvoy serves at host.
func served(t *testing.T, host string) *x509.Certificate {
	t.Helper()
	dialer := &tls.Dialer{Config: transport.TLSClientConfig}
	conn, err := dialer.DialContext(t.Context(), "tcp", net.JoinHostPort(host, "443"))
	if err != nil {
		t.Fatalf("reach Lanvoy over TLS: %v", err)
	}
	defer func() { _ = conn.Close() }()
	return conn.(*tls.Conn).ConnectionState().PeerCertificates[0]
}
