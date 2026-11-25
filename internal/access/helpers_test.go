package access

import (
	"crypto/rand"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

const (
	testName     = "Grace Example"
	testUsername = "grace"
	testPassword = "correct horse battery"
)

// clock is a time that moves only when a test moves it.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type fixture struct {
	db      *recordtest.DB
	svc     *Service
	clock   *clock
	dataKey []byte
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
	c := &clock{now: time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)}
	svc := New(db.Core, box)
	svc.now = c.Now
	return &fixture{db: db, svc: svc, clock: c, dataKey: key}
}

// createFirstAdmin creates the first admin the way the command line does,
// and returns their authenticator secret.
func (f *fixture) createFirstAdmin(t *testing.T) []byte {
	t.Helper()
	admin, err := f.svc.StartFirstAdmin(t.Context(), testName, testUsername, testPassword)
	if err != nil {
		t.Fatalf("start the first admin: %v", err)
	}
	if err := f.svc.FinishFirstAdmin(t.Context(), admin, totp.Code(admin.secret, totp.Step(f.clock.Now()))); err != nil {
		t.Fatalf("finish the first admin: %v", err)
	}
	return admin.secret
}

// nextCode moves to the next 30-second step, since each code works once, and
// returns the code for it.
func (f *fixture) nextCode(secret []byte) string {
	f.clock.Advance(totp.Period)
	return totp.Code(secret, totp.Step(f.clock.Now()))
}

// signIn signs in as the first admin with a fresh code, and returns the
// session's token.
func (f *fixture) signIn(t *testing.T, secret []byte) string {
	t.Helper()
	token, err := f.svc.SignIn(t.Context(), testUsername, testPassword, f.nextCode(secret))
	if err != nil {
		t.Fatalf("sign in: %v", err)
	}
	return token
}

func (f *fixture) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := f.db.Superuser.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}
