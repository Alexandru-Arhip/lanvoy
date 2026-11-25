package access

import (
	"errors"
	"testing"
	"time"
)

func TestASessionEndsAfterHalfAnHourIdle(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.signIn(t, f.createFirstAdmin(t))
	ctx := t.Context()

	// Each use keeps the session going.
	for range 2 {
		f.clock.Advance(IdleTimeout - time.Minute)
		if _, err := f.svc.Session(ctx, token); err != nil {
			t.Fatalf("a session used within the half hour: %v", err)
		}
	}

	f.clock.Advance(IdleTimeout)
	if _, err := f.svc.Session(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Errorf("a session idle for half an hour returned %v, want ErrNoSession", err)
	}
	if n := f.count(t, "SELECT count(*) FROM accounts.sessions"); n != 0 {
		t.Errorf("%d sessions remain, want the ended one removed", n)
	}
}

func TestASessionEndsAfterTwelveHoursInAnyCase(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.signIn(t, f.createFirstAdmin(t))
	ctx := t.Context()

	const every = 20 * time.Minute
	for elapsed := every; elapsed < SessionLimit; elapsed += every {
		f.clock.Advance(every)
		if _, err := f.svc.Session(ctx, token); err != nil {
			t.Fatalf("an active session after %s: %v", elapsed, err)
		}
	}
	f.clock.Advance(every)
	if _, err := f.svc.Session(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Errorf("an active session after twelve hours returned %v, want ErrNoSession", err)
	}
}

func TestCheckingASessionIsNoActivity(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.signIn(t, f.createFirstAdmin(t))
	ctx := t.Context()

	for _, step := range []time.Duration{15 * time.Minute, 14 * time.Minute} {
		f.clock.Advance(step)
		if lasts, err := f.svc.SessionLasts(ctx, token); err != nil || !lasts {
			t.Fatalf("within the half hour: %t, %v", lasts, err)
		}
	}
	// Half an hour after the sign-in, the checks did not keep it going.
	f.clock.Advance(time.Minute)
	if lasts, err := f.svc.SessionLasts(ctx, token); err != nil || lasts {
		t.Errorf("after half an hour of checks only: %t, %v; want it ended", lasts, err)
	}
}

func TestSigningOutEndsTheSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.signIn(t, f.createFirstAdmin(t))

	if err := f.svc.SignOut(t.Context(), token); err != nil {
		t.Fatalf("sign out: %v", err)
	}
	if _, err := f.svc.Session(t.Context(), token); !errors.Is(err, ErrNoSession) {
		t.Errorf("a session after signing out returned %v, want ErrNoSession", err)
	}
}

func TestDisablingAnAccountEndsItsSessions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	token := f.signIn(t, f.createFirstAdmin(t))

	if _, err := f.db.Core.Exec(t.Context(), "UPDATE accounts.accounts SET disabled_at = $1", f.clock.Now()); err != nil {
		t.Fatalf("disable the account: %v", err)
	}
	if _, err := f.svc.Session(t.Context(), token); !errors.Is(err, ErrNoSession) {
		t.Errorf("a disabled account's session returned %v, want ErrNoSession", err)
	}
}

func TestAnUnknownTokenHasNoSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if _, err := f.svc.Session(t.Context(), "not a token"); !errors.Is(err, ErrNoSession) {
		t.Errorf("returned %v, want ErrNoSession", err)
	}
}
