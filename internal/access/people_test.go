package access

import (
	"errors"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

// people is a fixture with the first admin, Grace, and an engine that runs
// the access changes.
type people struct {
	*fixture
	engine *changes.Engine
	grace  int64
	secret []byte
}

func newPeople(t *testing.T) *people {
	t.Helper()
	f := newFixture(t)
	secret := f.createFirstAdmin(t)
	var grace int64
	if err := f.db.Core.QueryRow(t.Context(), "SELECT person_id FROM accounts.accounts WHERE username = $1", testUsername).Scan(&grace); err != nil {
		t.Fatalf("find Grace: %v", err)
	}
	return &people{fixture: f, engine: changes.New(f.db.Core, f.svc, f.svc.Kinds()), grace: grace, secret: secret}
}

// run previews a change as Grace, approves it as her own when it needs
// approval, starts it, and returns its report.
func (p *people) run(t *testing.T, kind string, parameters any) changes.Report {
	t.Helper()
	preview, err := p.engine.Preview(t.Context(), p.grace, kind, parameters)
	if err != nil {
		t.Fatalf("preview %s: %v", kind, err)
	}
	return p.finish(t, preview, p.grace, p.secret)
}

// finish approves a previewed change as its requester's own when it needs
// approval, starts it, and returns its report.
func (p *people) finish(t *testing.T, preview changes.Preview, person int64, secret []byte) changes.Report {
	t.Helper()
	if len(preview.ApprovalReasons) > 0 {
		if err := p.engine.Approve(t.Context(), preview.ChangeID, person, p.nextCode(secret), "the test"); err != nil {
			t.Fatalf("approve change %d: %v", preview.ChangeID, err)
		}
	}
	report, err := p.engine.Start(t.Context(), preview.ChangeID, person)
	if err != nil || report.State != changes.Succeeded {
		t.Fatalf("run change %d: %s, %v", preview.ChangeID, report.State, err)
	}
	return report
}

// request asks for an account, as an admin does before its change.
func (p *people) request(t *testing.T, name, username string, role Role) int64 {
	t.Helper()
	id, err := p.svc.RequestAccount(t.Context(), name, username, role, p.grace)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// create creates an account and returns its person.
func (p *people) create(t *testing.T, name, username string, role Role) Person {
	t.Helper()
	p.run(t, CreateAccountKind, CreateAccountParameters{Request: p.request(t, name, username, role), CreatedBy: p.grace})
	var id int64
	if err := p.db.Core.QueryRow(t.Context(), "SELECT person_id FROM accounts.accounts WHERE username = $1", username).Scan(&id); err != nil {
		t.Fatalf("find %s: %v", username, err)
	}
	person, err := p.svc.Person(t.Context(), id)
	if err != nil {
		t.Fatalf("person: %v", err)
	}
	return person
}

// setUp sets an account up from a fresh setup code, and returns its secret.
func (p *people) setUp(t *testing.T, person Person, password string) []byte {
	t.Helper()
	code, _, err := p.svc.IssueSetupCode(t.Context(), p.grace, person.ID)
	if err != nil {
		t.Fatalf("issue a setup code: %v", err)
	}
	e, err := p.svc.StartAccountSetup(t.Context(), code, password)
	if err != nil {
		t.Fatalf("start the setup: %v", err)
	}
	if err := p.svc.FinishAccountSetup(t.Context(), code, totp.Code(e.secret, totp.Step(p.clock.Now()))); err != nil {
		t.Fatalf("finish the setup: %v", err)
	}
	return e.secret
}

func TestAnAdminCreatesAnEngineerWhoSetsUpFromACode(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ctx := t.Context()

	preview, err := p.engine.Preview(ctx, p.grace, CreateAccountKind, CreateAccountParameters{Request: p.request(t, "Ada Example", "ada", Engineer), CreatedBy: p.grace})
	if err != nil || len(preview.ApprovalReasons) == 0 || preview.ApprovalReasons[0] != "it changes access" {
		t.Fatalf("the preview is %+v, %v; want an access change", preview, err)
	}
	ada := p.create(t, "Ada Example", "ada", Engineer)
	if ada.State != Pending || ada.Role != Engineer {
		t.Fatalf("Ada is %+v, want a pending engineer", ada)
	}
	if _, err := p.svc.SignIn(ctx, "ada", "", "000000"); !errors.Is(err, ErrRefused) {
		t.Errorf("signing in before the setup: %v, want a refusal", err)
	}
	if _, err := p.engine.Preview(ctx, p.grace, CreateAccountKind, CreateAccountParameters{Request: p.request(t, "Ada Again", "ada", Engineer)}); !errors.Is(err, ErrUsernameTaken) {
		t.Errorf("a taken user name: %v, want ErrUsernameTaken", err)
	}
	// A local user Lanvoy created holds its name too.
	lab1 := p.addMachine(t, "lab-1")
	if _, err := p.db.Superuser.Exec(ctx, "INSERT INTO live.local_users (machine_id, username, comment, keys, created_at) VALUES ($1, 'svc', '', '{}', now())", lab1); err != nil {
		t.Fatal(err)
	}
	if _, err := p.engine.Preview(ctx, p.grace, CreateAccountKind, CreateAccountParameters{Request: p.request(t, "A Service", "svc", Engineer)}); !errors.Is(err, ErrUsernameTaken) {
		t.Errorf("a local user's name: %v, want ErrUsernameTaken", err)
	}

	// A new code replaces the one before.
	first, expires, err := p.svc.IssueSetupCode(ctx, p.grace, ada.ID)
	if err != nil || !expires.Equal(p.clock.Now().Add(SetupCodeLifetime)) {
		t.Fatalf("issue a code: %v, expiring %s", err, expires)
	}
	second, _, err := p.svc.IssueSetupCode(ctx, p.grace, ada.ID)
	if err != nil || second == first {
		t.Fatalf("issue a second code: %v", err)
	}
	if _, err := p.svc.StartAccountSetup(ctx, first, "a password long enough"); !errors.Is(err, ErrSetupCode) {
		t.Errorf("the replaced code: %v, want ErrSetupCode", err)
	}

	e, err := p.svc.StartAccountSetup(ctx, second, "short")
	if err == nil {
		t.Errorf("a short password was accepted: %v", e)
	}
	e, err = p.svc.StartAccountSetup(ctx, second, "a password long enough")
	if err != nil || e.Username() != "ada" {
		t.Fatalf("start the setup: %v", err)
	}
	if err := p.svc.FinishAccountSetup(ctx, second, "000000"); !errors.Is(err, ErrWrongCode) {
		t.Errorf("a wrong code: %v, want ErrWrongCode", err)
	}
	if err := p.svc.FinishAccountSetup(ctx, second, totp.Code(e.secret, totp.Step(p.clock.Now()))); err != nil {
		t.Fatalf("finish the setup: %v", err)
	}
	if got, _ := p.svc.Person(ctx, ada.ID); got.State != Active {
		t.Errorf("Ada is %s after her setup, want active", got.State)
	}
	// The setup spent this step's code; she signs in with the next one.
	p.clock.Advance(totp.Period)
	if _, err := p.svc.SignIn(ctx, "ada", "a password long enough", totp.Code(e.secret, totp.Step(p.clock.Now()))); err != nil {
		t.Errorf("Ada signing in: %v", err)
	}

	// The code is spent, and an account set up gets none.
	if _, err := p.svc.StartAccountSetup(ctx, second, "a password long enough"); !errors.Is(err, ErrSetupCode) {
		t.Errorf("the spent code: %v, want ErrSetupCode", err)
	}
	if _, _, err := p.svc.IssueSetupCode(ctx, p.grace, ada.ID); !errors.Is(err, ErrSetUpAlready) {
		t.Errorf("a code for an account set up: %v, want ErrSetUpAlready", err)
	}
	if n := p.count(t, "SELECT count(*) FROM history.setup_codes WHERE person_id = $1 AND issued_by = $2", ada.ID, p.grace); n != 2 {
		t.Errorf("the history holds %d setup codes, want 2", n)
	}
	if n := p.count(t, "SELECT count(*) FROM history.account_setups WHERE person_id = $1", ada.ID); n != 1 {
		t.Errorf("the history holds %d setups, want 1", n)
	}
	if n := p.count(t, "SELECT count(*) FROM history.account_creations WHERE person_id = $1 AND created_by = $2", ada.ID, p.grace); n != 1 {
		t.Errorf("the history holds %d creations by Grace, want 1", n)
	}
}

func TestASetupCodeExpires(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ada := p.create(t, "Ada Example", "ada", Engineer)
	code, _, err := p.svc.IssueSetupCode(t.Context(), p.grace, ada.ID)
	if err != nil {
		t.Fatalf("issue a code: %v", err)
	}
	p.clock.Advance(SetupCodeLifetime)
	if _, err := p.svc.StartAccountSetup(t.Context(), code, "a password long enough"); !errors.Is(err, ErrSetupCode) {
		t.Errorf("an expired code: %v, want ErrSetupCode", err)
	}
}

func TestTheLastAdminStays(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ctx := t.Context()
	token := p.signIn(t, p.secret)

	if _, err := p.engine.Preview(ctx, p.grace, SetRoleKind, SetRoleParameters{Person: p.grace, Role: Engineer, Previous: Admin}); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("making the last admin an engineer: %v, want ErrLastAdmin", err)
	}
	if _, err := p.engine.Preview(ctx, p.grace, DisableAccountKind, PersonParameters{Person: p.grace}); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("disabling the last admin: %v, want ErrLastAdmin", err)
	}

	// An admin who has yet to set up is no active admin.
	bob := p.create(t, "Bob Example", "bob", Admin)
	if _, err := p.engine.Preview(ctx, p.grace, DisableAccountKind, PersonParameters{Person: p.grace}); !errors.Is(err, ErrLastAdmin) {
		t.Errorf("disabling Grace beside an admin not set up: %v, want ErrLastAdmin", err)
	}
	if admin, _ := p.svc.IsActiveAdmin(ctx, bob.ID); admin {
		t.Error("an admin not set up approves changes")
	}

	// Once Ada, an engineer made admin, is set up, Grace may go.
	ada := p.create(t, "Ada Example", "ada", Engineer)
	adaSecret := p.setUp(t, ada, "a password long enough")
	params, err := p.svc.SetRoleParametersFor(ctx, ada.ID, Admin)
	if err != nil {
		t.Fatalf("parameters: %v", err)
	}
	made := p.run(t, SetRoleKind, params)
	if got, _ := p.svc.Person(ctx, ada.ID); got.Role != Admin {
		t.Fatalf("Ada is %s, want an admin", got.Role)
	}
	disabled := p.run(t, DisableAccountKind, PersonParameters{Person: p.grace})
	if got, _ := p.svc.Person(ctx, p.grace); got.State != Disabled {
		t.Errorf("Grace is %s, want disabled", got.State)
	}
	if _, err := p.svc.Session(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Errorf("Grace's session after she was disabled: %v, want it ended", err)
	}

	// Undoing gives back what was, as access changes of their own: Ada
	// enables Grace again, then becomes an engineer again, now that Grace is
	// an admin beside her.
	for _, changeID := range []int64{disabled.ChangeID, made.ChangeID} {
		preview, err := p.engine.Undo(ctx, changeID, ada.ID)
		if err != nil {
			t.Fatalf("undo change %d: %v", changeID, err)
		}
		if len(preview.ApprovalReasons) == 0 {
			t.Errorf("the undo of change %d needs no approval", changeID)
		}
		p.finish(t, preview, ada.ID, adaSecret)
	}
	if got, _ := p.svc.Person(ctx, p.grace); got.State != Active || got.Role != Admin {
		t.Errorf("Grace is %+v after the undo, want an active admin", got)
	}
	if got, _ := p.svc.Person(ctx, ada.ID); got.Role != Engineer {
		t.Errorf("Ada is %s after the undo, want an engineer", got.Role)
	}
}
