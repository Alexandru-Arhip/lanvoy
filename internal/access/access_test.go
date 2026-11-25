package access

import (
	"errors"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

func TestTheFirstAdminSignsIn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	secret := f.createFirstAdmin(t)

	token := f.signIn(t, secret)
	session, err := f.svc.Session(t.Context(), token)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	if session.Role != Admin || session.Name != testName {
		t.Errorf("the session is %q's, with the role %q; want %q's, an admin", session.Name, session.Role, testName)
	}

	if n := f.count(t, `
		SELECT count(*) FROM history.account_creations h
		JOIN accounts.accounts a ON a.person_id = h.person_id
		WHERE a.username = $1 AND h.role = 'admin' AND h.created_by IS NULL`, testUsername); n != 1 {
		t.Errorf("the history records the first admin's creation %d times, want once", n)
	}
	if n := f.count(t, "SELECT count(*) FROM accounts.sessions WHERE token_hash = $1", hashToken(token)); n != 1 {
		t.Error("the session is not found by its token's hash")
	}
	if n := f.count(t, "SELECT count(*) FROM accounts.sessions WHERE token_hash = $1", []byte(token)); n != 0 {
		t.Error("the database holds the session's token itself")
	}
}

func TestTheFirstAdminNeedsTheRightCode(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin, err := f.svc.StartFirstAdmin(t.Context(), testName, testUsername, testPassword)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	later := totp.Code(admin.secret, totp.Step(f.clock.Now())+5)
	if err := f.svc.FinishFirstAdmin(t.Context(), admin, later); !errors.Is(err, ErrWrongCode) {
		t.Errorf("finishing with a wrong code returned %v, want ErrWrongCode", err)
	}
	if n := f.count(t, "SELECT count(*) FROM accounts.accounts"); n != 0 {
		t.Errorf("%d accounts were saved, want none", n)
	}
}

func TestThereIsOnlyOneFirstAdmin(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()

	// Two terminals start at once; the second to finish is refused.
	first, err := f.svc.StartFirstAdmin(ctx, testName, testUsername, testPassword)
	if err != nil {
		t.Fatalf("start the first: %v", err)
	}
	second, err := f.svc.StartFirstAdmin(ctx, "Ada Example", "ada", testPassword)
	if err != nil {
		t.Fatalf("start the second: %v", err)
	}
	step := totp.Step(f.clock.Now())
	if err := f.svc.FinishFirstAdmin(ctx, first, totp.Code(first.secret, step)); err != nil {
		t.Fatalf("finish the first: %v", err)
	}
	if err := f.svc.FinishFirstAdmin(ctx, second, totp.Code(second.secret, step)); !errors.Is(err, ErrAdminExists) {
		t.Errorf("finishing a second first admin returned %v, want ErrAdminExists", err)
	}

	if _, err := f.svc.StartFirstAdmin(ctx, "Ada Example", "ada", testPassword); !errors.Is(err, ErrAdminExists) {
		t.Errorf("starting another first admin returned %v, want ErrAdminExists", err)
	}
}

func TestTheFirstAdminsDetailsAreChecked(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	for name, input := range map[string][3]string{
		"empty name":            {"  ", testUsername, testPassword},
		"long name":             {strings.Repeat("a", MaxNameLength+1), testUsername, testPassword},
		"control in name":       {"Grace\nExample", testUsername, testPassword},
		"capital in user name":  {testName, "Grace", testPassword},
		"digit first":           {testName, "1grace", testPassword},
		"long user name":        {testName, "g" + strings.Repeat("a", 32), testPassword},
		"space in user name":    {testName, "grace example", testPassword},
		"short password":        {testName, testUsername, "short"},
		"empty user name":       {testName, "", testPassword},
		"dot in user name":      {testName, "grace.example", testPassword},
		"unicode in user name":  {testName, "grâce", testPassword},
		"hyphen first":          {testName, "-grace", testPassword},
		"underscore first":      {testName, "_grace", testPassword},
		"long password":         {testName, testUsername, strings.Repeat("a", MaxPasswordLength+1)},
		"name with only a tab":  {"\t", testUsername, testPassword},
		"user name with a dash": {testName, "grace-", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := f.svc.StartFirstAdmin(t.Context(), input[0], input[1], input[2]); err == nil {
				t.Error("accepted")
			}
		})
	}

	if _, err := f.svc.StartFirstAdmin(t.Context(), testName, "g_race-1", testPassword); err != nil {
		t.Errorf("refused a valid user name: %v", err)
	}
}
