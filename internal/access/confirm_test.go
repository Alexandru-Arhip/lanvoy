package access

import (
	"errors"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

// personOf returns the person behind a user name.
func (f *fixture) personOf(t *testing.T, username string) int64 {
	t.Helper()
	var id int64
	if err := f.db.Superuser.QueryRow(t.Context(),
		"SELECT person_id FROM accounts.accounts WHERE username = $1", username).Scan(&id); err != nil {
		t.Fatalf("find %s: %v", username, err)
	}
	return id
}

func TestASecondFactorIsConfirmedWithAFreshCode(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	secret := f.createFirstAdmin(t)
	grace := f.personOf(t, testUsername)
	ctx := t.Context()

	code := f.nextCode(secret)
	if err := f.svc.ConfirmSecondFactor(ctx, grace, code); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	// Each code works once, for signing in and confirming alike.
	if err := f.svc.ConfirmSecondFactor(ctx, grace, code); !errors.Is(err, ErrWrongCode) {
		t.Errorf("confirming with a used code returned %v, want ErrWrongCode", err)
	}
	if _, err := f.svc.SignIn(ctx, testUsername, testPassword, code); !errors.Is(err, ErrRefused) {
		t.Errorf("signing in with a code spent on a confirmation returned %v, want ErrRefused", err)
	}
}

func TestWrongCodesAtConfirmationCountAsFailedSignIns(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	secret := f.createFirstAdmin(t)
	grace := f.personOf(t, testUsername)
	ctx := t.Context()
	wrong := func() string { return totp.Code(secret, totp.Step(f.clock.Now())+5) }

	for range slowAfter {
		if err := f.svc.ConfirmSecondFactor(ctx, grace, wrong()); !errors.Is(err, ErrWrongCode) {
			t.Fatalf("a wrong code returned %v, want ErrWrongCode", err)
		}
	}
	var slowed *SlowedError
	if err := f.svc.ConfirmSecondFactor(ctx, grace, wrong()); !errors.As(err, &slowed) {
		t.Errorf("a code right after three wrong ones returned %v, want SlowedError", err)
	}
	if _, err := f.svc.SignIn(ctx, testUsername, testPassword, wrong()); !errors.As(err, &slowed) {
		t.Errorf("signing in after three wrong codes returned %v, want SlowedError", err)
	}
}

func TestOnlyAnActiveAccountConfirms(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	secret := f.createFirstAdmin(t)
	grace := f.personOf(t, testUsername)
	ctx := t.Context()

	if err := f.svc.ConfirmSecondFactor(ctx, grace+100, "123456"); !errors.Is(err, ErrNoActiveAccount) {
		t.Errorf("a person without an account returned %v, want ErrNoActiveAccount", err)
	}
	if _, err := f.db.Core.Exec(ctx, "UPDATE accounts.accounts SET disabled_at = now()"); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if err := f.svc.ConfirmSecondFactor(ctx, grace, f.nextCode(secret)); !errors.Is(err, ErrNoActiveAccount) {
		t.Errorf("a disabled account returned %v, want ErrNoActiveAccount", err)
	}
}

func TestOnlyAnActiveAdminIsOne(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.createFirstAdmin(t)
	grace := f.personOf(t, testUsername)
	ctx := t.Context()

	var ada int64
	if err := f.db.Core.QueryRow(ctx, `
		WITH person AS (INSERT INTO accounts.people (name) VALUES ('Ada Example') RETURNING id)
		INSERT INTO accounts.accounts (person_id, username, role, password_hash, created_at)
		SELECT id, 'ada', 'engineer', 'unused', now() FROM person RETURNING person_id`).Scan(&ada); err != nil {
		t.Fatalf("add an engineer: %v", err)
	}

	for name, c := range map[string]struct {
		person int64
		want   bool
	}{
		"admin":     {grace, true},
		"engineer":  {ada, false},
		"no person": {grace + 100, false},
	} {
		if got, err := f.svc.IsActiveAdmin(ctx, c.person); err != nil || got != c.want {
			t.Errorf("%s: %t, %v; want %t", name, got, err, c.want)
		}
	}

	if _, err := f.db.Core.Exec(ctx, "UPDATE accounts.accounts SET disabled_at = now() WHERE person_id = $1", grace); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if admin, _ := f.svc.IsActiveAdmin(ctx, grace); admin {
		t.Error("a disabled admin still counts as an active one")
	}
}
