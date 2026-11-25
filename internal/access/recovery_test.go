package access

import (
	"errors"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/certificate"
	"github.com/Alexandru-Arhip/lanvoy/internal/recovery"
	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

const newPassword = "staple battery horse correct"

// setUp sets the machine up as its console does, and returns the first
// admin's authenticator secret and the recovery key.
func (f *fixture) setUp(t *testing.T) ([]byte, string) {
	t.Helper()
	key, err := recovery.NewKey(f.dataKey)
	if err != nil {
		t.Fatalf("new recovery key: %v", err)
	}
	admin, err := f.svc.StartFirstAdmin(t.Context(), testName, testUsername, testPassword)
	if err != nil {
		t.Fatalf("start the first admin: %v", err)
	}
	cert, err := certificate.Generate([]string{"lab-2"}, f.clock.Now())
	if err != nil {
		t.Fatalf("make the certificate: %v", err)
	}
	if err := f.svc.FinishSetup(t.Context(), admin, f.nextCode(admin.secret), key, cert); err != nil {
		t.Fatalf("finish setup: %v", err)
	}
	return admin.secret, key.Secret()
}

func (f *fixture) proof(t *testing.T, secret string) recovery.Proof {
	t.Helper()
	proof, err := recovery.Check(t.Context(), f.db.Core, f.dataKey, secret)
	if err != nil {
		t.Fatalf("check the recovery key: %v", err)
	}
	return proof
}

func (f *fixture) recoveries(t *testing.T) []string {
	t.Helper()
	rows, err := f.db.Superuser.Query(t.Context(), `
		SELECT r.kind || ' ' || p.name FROM history.recoveries r JOIN accounts.people p ON p.id = r.person_id ORDER BY r.id`)
	if err != nil {
		t.Fatalf("read the recoveries: %v", err)
	}
	defer rows.Close()
	var list []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		list = append(list, s)
	}
	return list
}

func TestSetupSavesTheRecoveryKeyWithTheFirstAdmin(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, secret := f.setUp(t)
	if !f.proof(t, secret).Valid() {
		t.Error("the recovery key saved at setup does not check")
	}

	g := newFixture(t)
	admin, _ := g.svc.StartFirstAdmin(t.Context(), testName, testUsername, testPassword)
	if err := g.svc.FinishSetup(t.Context(), admin, g.nextCode(admin.secret), nil, nil); err == nil {
		t.Error("setup finished without a recovery key")
	}
	if n := g.count(t, "SELECT count(*) FROM accounts.accounts"); n != 0 {
		t.Errorf("a refused setup left %d accounts", n)
	}
}

func TestARecoveryRestoresAnAdminsAccess(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	oldSecret, key := f.setUp(t)
	oldSession := f.signIn(t, oldSecret)
	// Locked out by failed sign-ins, as when the password is forgotten.
	for range 10 {
		_, _ = f.svc.SignIn(t.Context(), testUsername, "wrong horse battery", f.nextCode(oldSecret))
	}

	admins, err := f.svc.Admins(t.Context())
	if err != nil || len(admins) != 1 || admins[0].Username != testUsername {
		t.Fatalf("the admins are %+v, %v; want Grace", admins, err)
	}
	e, err := f.svc.StartRestore(t.Context(), admins[0].PersonID, newPassword)
	if err != nil {
		t.Fatalf("start the restore: %v", err)
	}
	if err := f.svc.FinishRecovery(t.Context(), f.proof(t, key), e, f.nextCode(e.secret)); err != nil {
		t.Fatalf("finish the restore: %v", err)
	}

	if _, err := f.svc.SignIn(t.Context(), testUsername, testPassword, f.nextCode(oldSecret)); !errors.Is(err, ErrRefused) {
		t.Errorf("the old password and authenticator: %v, want ErrRefused", err)
	}
	if _, err := f.svc.Session(t.Context(), oldSession); !errors.Is(err, ErrNoSession) {
		t.Errorf("the session from before: %v, want it ended", err)
	}
	if _, err := f.svc.SignIn(t.Context(), testUsername, newPassword, f.nextCode(e.secret)); err != nil {
		t.Errorf("the new password and authenticator: %v", err)
	}
	if got := f.recoveries(t); len(got) != 1 || got[0] != "restored "+testName {
		t.Errorf("the recoveries are %q, want Grace's access restored", got)
	}
}

func TestARecoveryCreatesANewAdmin(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	graceSecret, key := f.setUp(t)
	e, err := f.svc.StartNewAdmin(t.Context(), "Ada Example", "ada", newPassword)
	if err != nil {
		t.Fatalf("start the new admin: %v", err)
	}
	if err := f.svc.FinishRecovery(t.Context(), f.proof(t, key), e, f.nextCode(e.secret)); err != nil {
		t.Fatalf("finish the new admin: %v", err)
	}
	if _, err := f.svc.SignIn(t.Context(), "ada", newPassword, f.nextCode(e.secret)); err != nil {
		t.Errorf("the new admin signs in: %v", err)
	}
	f.signIn(t, graceSecret) // Grace keeps her access.
	if got := f.recoveries(t); len(got) != 1 || got[0] != "created Ada Example" {
		t.Errorf("the recoveries are %q, want Ada created", got)
	}

	taken, _ := f.svc.StartNewAdmin(t.Context(), "Grace Again", testUsername, newPassword)
	if err := f.svc.FinishRecovery(t.Context(), f.proof(t, key), taken, f.nextCode(taken.secret)); !errors.Is(err, ErrUsernameTaken) {
		t.Errorf("a new admin with a taken user name: %v, want ErrUsernameTaken", err)
	}
}

func TestOnlyTheRecoveryKeyRecovers(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.setUp(t)
	e, _ := f.svc.StartNewAdmin(t.Context(), "Ada Example", "ada", newPassword)
	if err := f.svc.FinishRecovery(t.Context(), recovery.Proof{}, e, totp.Code(e.secret, totp.Step(f.clock.Now()))); !errors.Is(err, ErrNoRecoveryKey) {
		t.Errorf("a recovery without the recovery key: %v, want ErrNoRecoveryKey", err)
	}
	if n := f.count(t, "SELECT count(*) FROM accounts.accounts"); n != 1 {
		t.Errorf("there are %d accounts, want the first admin alone", n)
	}
	if _, err := f.svc.StartRestore(t.Context(), 999, newPassword); !errors.Is(err, ErrNotAnAdmin) {
		t.Errorf("restoring someone who is not an admin: %v, want ErrNotAnAdmin", err)
	}
}

func TestEveryAccountIsShownARecoveryUntilItDismissesIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, key := f.setUp(t)
	e, _ := f.svc.StartNewAdmin(t.Context(), "Ada Example", "ada", newPassword)
	if err := f.svc.FinishRecovery(t.Context(), f.proof(t, key), e, f.nextCode(e.secret)); err != nil {
		t.Fatalf("recover: %v", err)
	}

	accounts := map[string]int64{}
	rows, _ := f.db.Superuser.Query(t.Context(), "SELECT username, id FROM accounts.accounts")
	for rows.Next() {
		var name string
		var id int64
		_ = rows.Scan(&name, &id)
		accounts[name] = id
	}
	rows.Close()

	for name, id := range accounts {
		notices, err := f.svc.Notices(t.Context(), id)
		if err != nil || len(notices) != 1 || notices[0].Kind != Created || notices[0].PersonName != "Ada Example" {
			t.Errorf("%s's notices are %+v, %v; want Ada's creation", name, notices, err)
		}
	}
	grace := accounts[testUsername]
	notices, _ := f.svc.Notices(t.Context(), grace)
	if err := f.svc.DismissNotice(t.Context(), grace, notices[0].RecoveryID); err != nil {
		t.Fatalf("dismiss: %v", err)
	}
	if left, _ := f.svc.Notices(t.Context(), grace); len(left) != 0 {
		t.Errorf("Grace's notices after dismissing are %+v, want none", left)
	}
	if err := f.svc.DismissNotice(t.Context(), grace, notices[0].RecoveryID); !errors.Is(err, ErrNoNotice) {
		t.Errorf("dismissing twice: %v, want ErrNoNotice", err)
	}
	if left, _ := f.svc.Notices(t.Context(), accounts["ada"]); len(left) != 1 {
		t.Errorf("Ada's notices are %+v, want hers kept", left)
	}
}
