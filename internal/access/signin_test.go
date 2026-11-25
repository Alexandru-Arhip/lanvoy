package access

import (
	"errors"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

func TestARefusalNeverSaysWhy(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	secret := f.createFirstAdmin(t)
	ctx := t.Context()

	attempts := []struct {
		name               string
		username, password string
		code               func() string
	}{
		{"wrong password", testUsername, "wrong horse battery", func() string { return f.nextCode(secret) }},
		{"wrong code", testUsername, testPassword, func() string { return totp.Code(secret, totp.Step(f.clock.Now())+5) }},
		{"no code", testUsername, testPassword, func() string { return "" }},
		{"unknown name", "ada", testPassword, func() string { return f.nextCode(secret) }},
	}
	for _, a := range attempts {
		// Long enough for any wait from earlier failures to pass.
		f.clock.Advance(2 * time.Minute)
		if _, err := f.svc.SignIn(ctx, a.username, a.password, a.code()); err != ErrRefused { //nolint:errorlint // The refusal must be this exact error.
			t.Errorf("%s: returned %v, want ErrRefused", a.name, err)
		}
	}

	// A disabled account is refused the same way, even with everything right.
	if _, err := f.db.Core.Exec(ctx, "UPDATE accounts.accounts SET disabled_at = $1", f.clock.Now()); err != nil {
		t.Fatalf("disable the account: %v", err)
	}
	f.clock.Advance(2 * time.Minute)
	if _, err := f.svc.SignIn(ctx, testUsername, testPassword, f.nextCode(secret)); err != ErrRefused { //nolint:errorlint // The refusal must be this exact error.
		t.Errorf("disabled account: returned %v, want ErrRefused", err)
	}
}

func TestACodeWorksOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	secret := f.createFirstAdmin(t)
	ctx := t.Context()

	code := f.nextCode(secret)
	if _, err := f.svc.SignIn(ctx, testUsername, testPassword, code); err != nil {
		t.Fatalf("first use: %v", err)
	}
	if _, err := f.svc.SignIn(ctx, testUsername, testPassword, code); !errors.Is(err, ErrRefused) {
		t.Errorf("second use returned %v, want ErrRefused", err)
	}
}

func TestFailedSignInsAreSlowedThenLocked(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	secret := f.createFirstAdmin(t)
	ctx := t.Context()
	fail := func() error {
		_, err := f.svc.SignIn(ctx, testUsername, "wrong horse battery", f.nextCode(secret))
		return err
	}
	// nextCode moves the clock by a step, so the waits below are measured
	// from just after each failure.
	failNow := func() error {
		_, err := f.svc.SignIn(ctx, testUsername, "wrong horse battery", totp.Code(secret, totp.Step(f.clock.Now())))
		return err
	}

	// The first two failures cost nothing.
	for range 2 {
		if err := fail(); !errors.Is(err, ErrRefused) {
			t.Fatalf("an early failure returned %v, want ErrRefused", err)
		}
	}

	// From the third, each further attempt waits, twice as long each time.
	for _, wait := range []time.Duration{1, 2, 4, 8, 16, 32, 60} {
		wait *= time.Second
		if err := failNow(); !errors.Is(err, ErrRefused) {
			t.Fatalf("a failure returned %v, want ErrRefused", err)
		}
		var slowed *SlowedError
		if err := failNow(); !errors.As(err, &slowed) || slowed.Wait != wait {
			t.Fatalf("an attempt right after returned %v, want a wait of %s", err, wait)
		}
		f.clock.Advance(wait)
	}

	// The tenth locks the account, even against the right password and code.
	if err := failNow(); !errors.Is(err, ErrRefused) {
		t.Fatalf("the tenth failure returned %v, want ErrRefused", err)
	}
	lockedAt := f.clock.Now()
	var locked *LockedError
	if _, err := f.svc.SignIn(ctx, testUsername, testPassword, f.nextCode(secret)); !errors.As(err, &locked) {
		t.Fatalf("an attempt while locked returned %v, want LockedError", err)
	}
	if want := lockedAt.Add(LockDuration); !locked.Until.Equal(want) {
		t.Errorf("locked until %s, want %s", locked.Until, want)
	}
	if n := f.count(t, `
		SELECT count(*) FROM history.sign_in_locks h JOIN accounts.accounts a ON a.person_id = h.person_id
		WHERE a.username = $1 AND h.locked_until = $2`, testUsername, locked.Until); n != 1 {
		t.Errorf("the history records the lock %d times, want once", n)
	}

	// When the lock ends, signing in works, and failures count from zero.
	f.clock.Advance(LockDuration)
	f.signIn(t, secret)
	for range 2 {
		if err := failNow(); !errors.Is(err, ErrRefused) {
			t.Fatalf("a failure after the lock returned %v, want ErrRefused", err)
		}
	}
}

func TestUnknownNamesAreNeverSlowed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for range lockAfter + 2 {
		if _, err := f.svc.SignIn(t.Context(), "ada", testPassword, "123456"); !errors.Is(err, ErrRefused) {
			t.Fatalf("returned %v, want ErrRefused", err)
		}
	}
}

func TestAnAuthenticatorSecretCannotBeCopied(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	secret := f.createFirstAdmin(t)
	ctx := t.Context()

	// A second account receives a copy of the admin's encrypted secret.
	hash, err := hashPassword(ctx, testPassword)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	_, err = f.db.Core.Exec(ctx, `
		WITH person AS (INSERT INTO accounts.people (name) VALUES ('Ada Example') RETURNING id),
		     account AS (
		         INSERT INTO accounts.accounts (person_id, username, role, password_hash, created_at)
		         SELECT id, 'ada', 'engineer', $1, now() FROM person RETURNING id)
		INSERT INTO accounts.authenticators (account_id, secret, created_at)
		SELECT account.id, a.secret, now()
		FROM account, accounts.authenticators a`, hash)
	if err != nil {
		t.Fatalf("copy the secret: %v", err)
	}

	if _, err := f.svc.SignIn(ctx, "ada", testPassword, f.nextCode(secret)); !errors.Is(err, secrets.ErrUnreadable) {
		t.Errorf("signing in with a copied secret returned %v, want ErrUnreadable", err)
	}
}
