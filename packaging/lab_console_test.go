//go:build lab

package packaging

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/recovery"
	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

// consoleSession is Lanvoy's console on lab-2, run over SSH as systemd runs
// it on the machine's screen: as the lanvoy user, with the data key.
type consoleSession struct {
	t      *testing.T
	cmd    *exec.Cmd
	in     io.WriteCloser
	mu     sync.Mutex
	shown  strings.Builder
	offset int // Where the last wait ended.
	done   chan error
}

func (m *machine) console() *consoleSession {
	m.t.Helper()
	cmd := exec.CommandContext(m.ctx(), "ssh", m.ssh("debian@"+lab2, "sudo systemd-run --pipe --wait --quiet --collect "+
		"--property=User=lanvoy --property=LoadCredentialEncrypted=data-key:/var/lib/lanvoy/data-key.cred lanvoy console")...)
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	s := &consoleSession{t: m.t, cmd: cmd, in: in, done: make(chan error, 1)}
	cmd.Stderr = writerFunc(s.record)
	if err := cmd.Start(); err != nil {
		m.t.Fatalf("start the console: %v", err)
	}
	go func() {
		_, _ = io.Copy(writerFunc(s.record), out)
		s.done <- cmd.Wait()
	}()
	return s
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func (s *consoleSession) record(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shown.Write(p)
}

// waitFor waits until the console shows text, and returns what it showed
// since the last wait.
func (s *consoleSession) waitFor(text string) string {
	s.t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		s.mu.Lock()
		all := s.shown.String()
		s.mu.Unlock()
		if i := strings.Index(all[s.offset:], text); i >= 0 {
			seen := all[s.offset : s.offset+i+len(text)]
			s.offset += i + len(text)
			return seen
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("the console did not show %q; it shows:\n%s", text, all[s.offset:])
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// typeIn types lines, each followed by Enter.
func (s *consoleSession) typeIn(lines ...string) {
	s.t.Helper()
	for _, line := range lines {
		if _, err := io.WriteString(s.in, line+"\n"); err != nil {
			s.t.Fatalf("type into the console: %v", err)
		}
	}
}

// close ends the console, as when its terminal closes.
func (s *consoleSession) close() {
	s.t.Helper()
	_ = s.in.Close()
	if err := <-s.done; err != nil {
		s.t.Errorf("the console ended with %v", err)
	}
}

var (
	recoveryKeyShown = regexp.MustCompile(`AGE-SECRET-KEY-1\n(?:    [0-9A-Z ]+\n)+`)
	fingerprintLine  = regexp.MustCompile(`[0-9A-F]{2}(?::[0-9A-F]{2}){15}`)
)

// setUp sets lab-2 up at its console, with a as the first admin, and returns
// the recovery key and the certificate's fingerprint the console showed.
func (m *machine) setUp(a *admin) (string, string) {
	m.t.Helper()
	s := m.console()
	shown := s.waitFor("Type the recovery key back, to show it was copied correctly: ")
	key := recovery.Normalize(recoveryKeyShown.FindString(shown))
	if key == "" {
		m.t.Fatalf("the console showed no recovery key:\n%s", shown)
	}
	s.typeIn(key)
	s.waitFor("2. The first admin")
	s.typeIn("Grace Example", a.username, a.password, a.password)
	a.enroll(s)
	s.waitFor("is its first admin.")
	shown = s.waitFor("To recover access with the recovery key, press Enter.")
	s.close()
	return key, strings.Join(fingerprintLine.FindAllString(shown, -1), ":")
}

// restore restores a's access at the console with the recovery key, with a new
// password and authenticator.
func (m *machine) restore(key string, a *admin, password string) {
	m.t.Helper()
	s := m.console()
	s.waitFor("press Enter.")
	s.typeIn("", key, "1")
	shown := s.waitFor("Choose an admin: ")
	choice := regexp.MustCompile(`(\d+)\. [^\n]* \(` + a.username + `\)`).FindStringSubmatch(shown)
	if choice == nil {
		m.t.Fatalf("the console does not list %s:\n%s", a.username, shown)
	}
	s.typeIn(choice[1], password, password)
	a.password = password
	a.enroll(s)
	s.waitFor("access is restored")
	s.waitFor("press Enter.")
	s.close()
}

// createAdmin creates a as a new admin at the console with the recovery key.
func (m *machine) createAdmin(key string, a *admin) {
	m.t.Helper()
	s := m.console()
	s.waitFor("press Enter.")
	s.typeIn("", key, "2", "Ada Example", a.username, a.password, a.password)
	a.enroll(s)
	s.waitFor("Admin " + a.username + " is created")
	s.waitFor("press Enter.")
	s.close()
}

// admin is an admin of the Lanvoy on lab-2, signing in over HTTPS as
// Lanvoy's own pages do.
type admin struct {
	username string
	password string
	secret   []byte
	lastStep int64 // The time step of the last code used.
	client   *http.Client
}

func newAdmin(username, password string) *admin {
	jar, _ := cookiejar.New(nil)
	return &admin{username: username, password: password, client: &http.Client{
		Timeout:   10 * time.Second,
		Transport: client.Transport,
		Jar:       jar,
	}}
}

// enroll answers the console's question for a code from the secret it showed.
func (a *admin) enroll(s *consoleSession) {
	s.t.Helper()
	shown := s.waitFor("Code from the app: ")
	link, err := url.Parse(regexp.MustCompile(`otpauth://\S+`).FindString(shown))
	if err != nil {
		s.t.Fatalf("read the authenticator link: %v", err)
	}
	if a.secret, err = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(link.Query().Get("secret")); err != nil {
		s.t.Fatalf("read the secret: %v", err)
	}
	a.lastStep = 0
	s.typeIn(a.code())
}

// code returns a code no one used yet, waiting for the next step if needed.
func (a *admin) code() string {
	for totp.Step(time.Now()) <= a.lastStep {
		time.Sleep(time.Second)
	}
	a.lastStep = totp.Step(time.Now())
	return totp.Code(a.secret, a.lastStep)
}

// do sends a request with the headers Lanvoy's pages send.
func (a *admin) do(t *testing.T, method, path string, body []byte) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), method, "https://"+lab2+"/api/v1"+path, bytes.NewReader(body))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Origin", "https://"+lab2)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := a.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

// trySignIn signs in and returns the status.
func (a *admin) trySignIn(t *testing.T) int {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": a.username, "password": a.password, "code": a.code()})
	status, _ := a.do(t, http.MethodPost, "/session", body)
	return status
}

func (a *admin) signIn(t *testing.T) {
	t.Helper()
	if status := a.trySignIn(t); status != http.StatusNoContent {
		t.Fatalf("%s signs in: %d, want 204", a.username, status)
	}
}

// get reads a JSON answer into v.
func (a *admin) get(t *testing.T, path string, v any) {
	t.Helper()
	status, body := a.do(t, http.MethodGet, path, nil)
	if status != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, status, body)
	}
	if err := json.Unmarshal(body, v); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
}

type notice struct {
	ID   int64 `json:"id"`
	Kind string
}

func (a *admin) notices(t *testing.T) []notice {
	t.Helper()
	var session struct{ Notices []notice }
	a.get(t, "/session", &session)
	return session.Notices
}

func (a *admin) dismiss(t *testing.T, id int64) {
	t.Helper()
	if status, body := a.do(t, http.MethodDelete, fmt.Sprintf("/session/notices/%d", id), nil); status != http.StatusNoContent {
		t.Fatalf("dismiss notice %d: %d %s", id, status, body)
	}
}

// servedFingerprint returns the SHA-256 fingerprint of the certificate Lanvoy
// serves, as browsers show it.
func servedFingerprint(t *testing.T) string {
	t.Helper()
	dialer := &tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // The fingerprint is what is checked.
	conn, err := dialer.DialContext(t.Context(), "tcp", net.JoinHostPort(lab2, "443"))
	if err != nil {
		t.Fatalf("reach Lanvoy over TLS: %v", err)
	}
	defer func() { _ = conn.Close() }()
	sum := sha256.Sum256(conn.(*tls.Conn).ConnectionState().PeerCertificates[0].Raw)
	pairs := make([]string, len(sum))
	for i, b := range sum {
		pairs[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(pairs, ":")
}

// companyCertificate is a certificate from a test authority, as a company's
// own authority issues one.
type companyCertificate struct {
	chain       string // The certificate, then the authority's.
	key         string
	fingerprint string
}

func newCompanyCertificate(t *testing.T, address string) companyCertificate {
	t.Helper()
	now := time.Now()
	authorityKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	authority := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Example Company Authority"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	authorityDER, err := x509.CreateCertificate(rand.Reader, authority, authority, &authorityKey.PublicKey, authorityKey)
	if err != nil {
		t.Fatalf("make the authority: %v", err)
	}
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: address},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IPAddresses: []net.IP{net.ParseIP(address)},
		KeyUsage:    x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, authority, &leafKey.PublicKey, authorityKey)
	if err != nil {
		t.Fatalf("make the certificate: %v", err)
	}
	keyDER, _ := x509.MarshalPKCS8PrivateKey(leafKey)
	sum := sha256.Sum256(leafDER)
	pairs := make([]string, len(sum))
	for i, b := range sum {
		pairs[i] = fmt.Sprintf("%02X", b)
	}
	return companyCertificate{
		chain: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})) +
			string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: authorityDER})),
		key:         string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})),
		fingerprint: strings.Join(pairs, ":"),
	}
}

// withKey returns the body that gives the certificate with key.
func (c companyCertificate) withKey(t *testing.T, key string) []byte {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"certificate": c.chain, "key": key})
	return body
}

// runChange previews a change with a request, approves it as one's own with
// a fresh code, starts it, waits until it succeeds, and returns its id.
func (a *admin) runChange(t *testing.T, method, path string, body []byte) int64 {
	t.Helper()
	status, out := a.do(t, method, path, body)
	if status != http.StatusCreated {
		t.Fatalf("%s %s: %d %s", method, path, status, out)
	}
	var preview struct{ Change int64 }
	_ = json.Unmarshal(out, &preview)
	change := fmt.Sprintf("/changes/%d", preview.Change)
	approval, _ := json.Marshal(map[string]string{"code": a.code(), "reason": "the lab"})
	if status, out := a.do(t, http.MethodPost, change+"/approval", approval); status != http.StatusNoContent {
		t.Fatalf("approve %s: %d %s", change, status, out)
	}
	if status, out := a.do(t, http.MethodPost, change+"/start", nil); status != http.StatusAccepted {
		t.Fatalf("start %s: %d %s", change, status, out)
	}
	deadline := time.Now().Add(time.Minute)
	for {
		var report struct{ State string }
		a.get(t, change, &report)
		if report.State == "succeeded" {
			return preview.Change
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s is %s after a minute, want succeeded", change, report.State)
		}
		time.Sleep(time.Second)
	}
}
