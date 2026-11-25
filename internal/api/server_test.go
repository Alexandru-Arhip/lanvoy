package api

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

const (
	testUsername = "grace"
	testPassword = "correct horse battery"
)

type fixture struct {
	server *Server
	https  *httptest.Server
	client *http.Client
	secret []byte // The admin's authenticator secret.
	step   int64  // The last step whose code was used.
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := recordtest.New(t)
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, err := secrets.New(key)
	if err != nil {
		t.Fatalf("new box: %v", err)
	}
	acc := access.New(db.Core, box)

	admin, err := acc.StartFirstAdmin(t.Context(), "Grace Example", testUsername, testPassword)
	if err != nil {
		t.Fatalf("start the first admin: %v", err)
	}
	link, _ := url.Parse(admin.AuthenticatorURI())
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(link.Query().Get("secret"))
	if err != nil {
		t.Fatalf("read the secret: %v", err)
	}
	step := totp.Step(time.Now())
	if err := acc.FinishFirstAdmin(t.Context(), admin, totp.Code(secret, step)); err != nil {
		t.Fatalf("finish the first admin: %v", err)
	}

	f := &fixture{server: New(acc), secret: secret, step: step}
	f.https = httptest.NewTLSServer(f.server.Handler())
	t.Cleanup(f.https.Close)
	f.client = f.https.Client()
	f.client.Jar, _ = cookiejar.New(nil)
	return f
}

// code returns a code not used before. Codes from the next step are
// accepted, to allow for drifting clocks.
func (f *fixture) code() string {
	f.step++
	return totp.Code(f.secret, f.step)
}

// reply is a response, read and closed.
type reply struct {
	StatusCode int
	Header     http.Header
}

// do sends a request as Lanvoy's own pages do, and returns the response and
// its body.
func (f *fixture) do(t *testing.T, method, path, body string, headers ...string) (reply, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, f.https.URL+BasePath+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Origin", f.https.URL)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return reply{StatusCode: resp.StatusCode, Header: resp.Header}, string(out)
}

func (f *fixture) signIn(t *testing.T, username, password, code string) (reply, string) {
	t.Helper()
	body, _ := json.Marshal(SignIn{Username: username, Password: password, Code: code})
	return f.do(t, http.MethodPost, "/session", string(body))
}

func TestSigningInAndOut(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	resp, body := f.signIn(t, testUsername, testPassword, f.code())
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("sign in: %d %s", resp.StatusCode, body)
	}
	cookie := resp.Header.Get("Set-Cookie")
	for _, want := range []string{cookieName + "=", "Secure", "HttpOnly", "SameSite=Strict", "Path=/"} {
		if !strings.Contains(cookie, want) {
			t.Errorf("the cookie %q lacks %s", cookie, want)
		}
	}

	resp, body = f.do(t, http.MethodGet, "/session", "")
	var session Session
	if err := json.Unmarshal([]byte(body), &session); resp.StatusCode != http.StatusOK || err != nil {
		t.Fatalf("the session: %d %s", resp.StatusCode, body)
	}
	if session.Name != "Grace Example" || session.Role != Admin {
		t.Errorf("the session is %+v, want Grace's, as an admin", session)
	}

	if resp, body := f.do(t, http.MethodDelete, "/session", ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("sign out: %d %s", resp.StatusCode, body)
	}
	if resp, _ := f.do(t, http.MethodGet, "/session", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("the session after signing out: %d, want 401", resp.StatusCode)
	}
}

func TestARequestWithoutASessionIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	resp, body := f.do(t, http.MethodGet, "/session", "")
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "sign in first") {
		t.Errorf("returned %d %s, want 401 asking to sign in", resp.StatusCode, body)
	}
	if resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("the refusal is %s, want JSON", resp.Header.Get("Content-Type"))
	}
}

func TestARefusedSignInNeverSaysWhy(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	_, wrongPassword := f.signIn(t, testUsername, "wrong horse battery", f.code())
	resp, unknownName := f.signIn(t, "ada", testPassword, f.code())
	if resp.StatusCode != http.StatusUnauthorized || wrongPassword != unknownName {
		t.Errorf("a wrong password says %q, an unknown name %d %q; want the same 401", wrongPassword, resp.StatusCode, unknownName)
	}
}

func TestFailedSignInsAreSlowed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for range 3 {
		f.signIn(t, testUsername, "wrong horse battery", f.code())
	}
	resp, body := f.signIn(t, testUsername, testPassword, f.code())
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Errorf("an attempt right after three failures: %d %s, Retry-After %q; want 429 with a wait",
			resp.StatusCode, body, resp.Header.Get("Retry-After"))
	}
}

func TestSignInsFromOneAddressAreLimited(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.server.signIns = newLimiter(2, time.Minute)

	for range 2 {
		if resp, _ := f.signIn(t, "nobody", testPassword, "000000"); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("an attempt within the limit: %d, want 401", resp.StatusCode)
		}
	}
	resp, body := f.signIn(t, testUsername, testPassword, f.code())
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(body, "from this address") {
		t.Errorf("an attempt over the limit: %d %s, want 429 for the address", resp.StatusCode, body)
	}
}

func TestRequestsThatChangeSomethingComeFromLanvoysOwnPages(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	body, _ := json.Marshal(SignIn{Username: testUsername, Password: testPassword, Code: f.code()})

	for name, c := range map[string]struct {
		headers []string
		status  int
	}{
		"another origin":    {[]string{"Origin", "https://evil.example"}, http.StatusForbidden},
		"another site":      {[]string{"Sec-Fetch-Site", "cross-site"}, http.StatusForbidden},
		"not JSON":          {[]string{"Content-Type", "text/plain"}, http.StatusUnsupportedMediaType},
		"a form, as a site": {[]string{"Content-Type", "application/x-www-form-urlencoded"}, http.StatusUnsupportedMediaType},
	} {
		t.Run(name, func(t *testing.T) {
			if resp, out := f.do(t, http.MethodPost, "/session", string(body), c.headers...); resp.StatusCode != c.status {
				t.Errorf("returned %d %s, want %d", resp.StatusCode, out, c.status)
			}
		})
	}

	if resp, out := f.do(t, http.MethodPost, "/session", "{not json"); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("malformed JSON returned %d %s, want 400", resp.StatusCode, out)
	}
}

func TestEveryResponseCarriesTheSecurityHeaders(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	resp, _ := f.do(t, http.MethodGet, "/session", "")
	for header, want := range map[string]string{
		"Content-Security-Policy":   "frame-ancestors 'none'",
		"X-Content-Type-Options":    "nosniff",
		"Strict-Transport-Security": "max-age=",
		"Cache-Control":             "no-store",
	} {
		if got := resp.Header.Get(header); !strings.Contains(got, want) {
			t.Errorf("%s is %q, want it to hold %q", header, got, want)
		}
	}
}

func TestTheLimiterRefills(t *testing.T) {
	t.Parallel()
	l := newLimiter(2, time.Minute)
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }

	for range 2 {
		if _, ok := l.allow("10.0.0.1"); !ok {
			t.Fatal("an event within the limit was refused")
		}
	}
	wait, ok := l.allow("10.0.0.1")
	if ok || wait != 30*time.Second {
		t.Errorf("a third event: allowed %t, wait %s; want refused for 30 s", ok, wait)
	}
	if _, ok := l.allow("10.0.0.2"); !ok {
		t.Error("another address was refused")
	}
	now = now.Add(30 * time.Second)
	if _, ok := l.allow("10.0.0.1"); !ok {
		t.Error("an event after the refill was refused")
	}
}
