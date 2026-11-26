package machines

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

func TestConnectingAMachineIsAnAccessChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p, err := f.previewConnect(t, f.give(t, f.debianKey()))
	if err != nil {
		t.Fatalf("preview: %v", err)
	}

	// The preview names the machine by its identity and its host key.
	fingerprint := sshconn.Fingerprint(f.lab1.hostKey.PublicKey())
	if name := p.Steps[0].Name; !strings.Contains(name, f.lab1.facts.SystemUUID) || !strings.Contains(name, fingerprint) {
		t.Errorf("the first step is %q, want it to name the system UUID and %s", name, fingerprint)
	}
	if !slices.Contains(p.ApprovalReasons, "it changes access") {
		t.Errorf("the reasons for approval are %q, want it to change access", p.ApprovalReasons)
	}
	if _, err := f.engine.Start(t.Context(), p.ChangeID, f.grace); !errors.Is(err, changes.ErrNeedsApproval) {
		t.Errorf("starting unapproved returned %v, want ErrNeedsApproval", err)
	}
}

func TestConnectingCreatesLanvoysAccountAndForgetsTheCredentials(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()

	report := f.connect(t, f.debianKey())
	if report.State != changes.Succeeded {
		t.Fatalf("the change %s: %+v", report.State, report.Steps)
	}

	// The machine is recorded under its system UUID, as observed.
	var id int64
	if err := f.db.Superuser.QueryRow(ctx, "SELECT id FROM live.machines").Scan(&id); err != nil {
		t.Fatalf("find the machine: %v", err)
	}
	m, err := f.machines.Machine(ctx, id)
	if err != nil {
		t.Fatalf("machine: %v", err)
	}
	if m.SystemUUID != f.lab1.facts.SystemUUID || m.HostName != "lab-1" || m.State != Observed || m.TimeZone != "Etc/UTC" {
		t.Errorf("the machine is %+v, want lab-1 observed under its system UUID", m)
	}

	// Lanvoy's own account exists, with sudo, and Lanvoy signs in with it.
	if u, ok := f.lab1.user(AccountName); !ok || !u.sudo || len(u.keys) != 1 {
		t.Errorf("Lanvoy's account on the machine is %+v, present %t; want one key and sudo", u, ok)
	}
	session, err := f.machines.dialAsLanvoy(ctx, m)
	if err != nil {
		t.Fatalf("sign in as Lanvoy: %v", err)
	}
	_ = session.Close()

	// The given credentials are gone, and Lanvoy's key is kept encrypted.
	if n := f.count(t, "SELECT count(*) FROM engine.given_credentials"); n != 0 {
		t.Errorf("%d given credentials are kept, want none", n)
	}
	if n := f.count(t, "SELECT count(*) FROM live.machine_access WHERE strpos(encode(private_key, 'escape'), 'PRIVATE KEY') > 0"); n != 0 {
		t.Error("Lanvoy's key for the machine is kept in plain text")
	}
}

func TestGivenCredentialsNeverEnterTheRecordInPlainText(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	const password = "correct horse battery"

	p, err := f.previewConnect(t, f.give(t, Credentials{Username: "debian", Password: password}))
	if err != nil {
		t.Fatalf("preview with a password: %v", err)
	}

	// While the change waits for approval, no table holds the password.
	tables, err := f.db.Superuser.Query(ctx, `
		SELECT format('%I.%I', n.nspname, c.relname)
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind = 'r' AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg_toast%'`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	var names []string
	for tables.Next() {
		var name string
		_ = tables.Scan(&name)
		names = append(names, name)
	}
	tables.Close()
	for _, table := range names {
		// The table names come from the catalog, quoted by format's %I.
		query := "SELECT count(*) FROM " + table + " t WHERE strpos(t::text, $1) > 0"
		if n := f.count(t, query, password); n > 0 {
			t.Errorf("%s holds the given password in plain text", table)
		}
	}

	if err := f.engine.Approve(ctx, p.ChangeID, f.grace, "123456", "connecting the lab"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if report, err := f.engine.Start(ctx, p.ChangeID, f.grace); err != nil || report.State != changes.Succeeded {
		t.Errorf("connecting with a password: %s, %v", report.State, err)
	}
}

func TestAChangedHostKeyStopsTheConnection(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p, err := f.previewConnect(t, f.give(t, f.debianKey()))
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if err := f.engine.Approve(t.Context(), p.ChangeID, f.grace, "123456", "connecting the lab"); err != nil {
		t.Fatalf("approve: %v", err)
	}

	// Another machine, or the same one reinstalled, answers at the address.
	f.lab1.setHostKey(t)
	if _, err := f.engine.Start(t.Context(), p.ChangeID, f.grace); !errors.Is(err, changes.ErrPreviewChanged) {
		t.Errorf("starting after the host key changed returned %v, want ErrPreviewChanged", err)
	}
	if n := f.count(t, "SELECT count(*) FROM live.machines"); n != 0 {
		t.Errorf("%d machines were recorded, want none", n)
	}
}

func TestGivenCredentialsWaitADayAtMost(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	handle := f.give(t, f.debianKey())

	f.clock.Advance(CredentialsLifetime)
	if _, err := f.previewConnect(t, handle); !errors.Is(err, ErrCredentialsGone) {
		t.Errorf("previewing with day-old credentials returned %v, want ErrCredentialsGone", err)
	}
	if n := f.count(t, "SELECT count(*) FROM engine.given_credentials"); n != 0 {
		t.Errorf("%d expired credentials are kept, want none", n)
	}

	// Credentials nobody used are swept too.
	f.give(t, f.debianKey())
	f.clock.Advance(CredentialsLifetime)
	if err := f.machines.ForgetExpiredCredentials(t.Context()); err != nil {
		t.Fatalf("forget expired credentials: %v", err)
	}
	if n := f.count(t, "SELECT count(*) FROM engine.given_credentials"); n != 0 {
		t.Errorf("%d expired credentials are kept after the sweep, want none", n)
	}
}

func TestARetryFinishesTheConnection(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.lab1.breakAcc = true

	report := f.connect(t, f.debianKey())
	if report.State != changes.Failed || !strings.Contains(report.Steps[1].Reason, "cannot lock /etc/passwd") {
		t.Fatalf("the change %s with reason %q, want the account step failed", report.State, report.Steps[1].Reason)
	}
	if n := f.count(t, "SELECT count(*) FROM engine.given_credentials"); n != 1 {
		t.Errorf("%d given credentials are kept after the failure, want them kept for the retry", n)
	}

	f.lab1.mu.Lock()
	f.lab1.breakAcc = false
	f.lab1.mu.Unlock()
	report, err := f.engine.Retry(ctx, report.ChangeID, f.grace)
	if err != nil || report.State != changes.Succeeded {
		t.Fatalf("retry: %s, %v", report.State, err)
	}

	// Once the credentials are forgotten, the action reads the machine
	// with Lanvoy's own account.
	var params ConnectParameters
	if err := f.db.Superuser.QueryRow(ctx,
		"SELECT parameters->>'address', parameters->>'credentials' FROM history.changes").Scan(&params.Address, &params.Credentials); err != nil {
		t.Fatalf("read the change: %v", err)
	}
	action := &connect{s: f.machines, p: params}
	if steps, err := action.Steps(ctx); err != nil || len(steps) != 3 {
		t.Errorf("expanding the action after the credentials went: %d steps, %v", len(steps), err)
	}
}

func TestConnectingRefusesAccountsThatCannotAdminister(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	f.lab1.users["debian"].sudo = false
	if _, err := f.previewConnect(t, f.give(t, f.debianKey())); err == nil || !strings.Contains(err.Error(), "sudo") {
		t.Errorf("previewing with an account without sudo returned %v, want sudo named", err)
	}

	_, other := newSSHKey(t)
	if _, err := f.previewConnect(t, f.give(t, Credentials{Username: "debian", PrivateKey: other})); !errors.Is(err, sshconn.ErrAuthFailed) {
		t.Errorf("previewing with a wrong key returned %v, want ErrAuthFailed", err)
	}
}

func TestConnectingAKnownMachineAgainKeepsOneRecord(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.connect(t, f.debianKey())
	report := f.connect(t, f.debianKey())

	if report.State != changes.Succeeded {
		t.Fatalf("connecting again %s", report.State)
	}
	if got, want := []changes.Result{report.Steps[0].Result, report.Steps[1].Result}, []changes.Result{changes.AlreadyDone, changes.AlreadyDone}; !slices.Equal(got, want) {
		t.Errorf("the steps' results are %v, want the machine and the account found already done", got)
	}
	if n := f.count(t, "SELECT count(*) FROM live.machines"); n != 1 {
		t.Errorf("%d machines are recorded, want one", n)
	}
}

func TestGivenCredentialsNeedAUserAndASecret(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for name, c := range map[string]Credentials{
		"no user":   {Password: "secret"},
		"no secret": {Username: "debian"},
		"bad key":   {Username: "debian", PrivateKey: []byte("not a key")},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := f.machines.GiveCredentials(t.Context(), c); err == nil {
				t.Error("accepted")
			}
		})
	}
}

func TestTheAccountScriptFitsInSingleQuotes(t *testing.T) {
	t.Parallel()
	for _, script := range []string{lanvoyAccountScript, emergencyAccountScript} {
		if strings.Contains(script, "'") {
			t.Error("an account script holds a single quote, which would break asRoot")
		}
		// Found on the lab: a machine stopped hard seconds after being
		// connected came back with Lanvoy's key and sudo rule empty.
		if lines := strings.Split(strings.TrimSpace(script), "\n"); lines[len(lines)-1] != "sync" {
			t.Error("an account script does not end by writing everything to disk")
		}
	}
	// A recorded host key reads back as the key itself.
	signer, _ := newSSHKey(t)
	parsed, _, _, _, err := ssh.ParseAuthorizedKey(ssh.MarshalAuthorizedKey(signer.PublicKey()))
	if err != nil || !bytes.Equal(parsed.Marshal(), signer.PublicKey().Marshal()) {
		t.Errorf("the host key did not survive its round trip: %v", err)
	}
}

func TestLanvoyRefusesAConnectedMachineWhoseHostKeyChanged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.connect(t, f.debianKey())
	m, err := f.machines.machineAt(ctx, f.lab1.address)
	if err != nil {
		t.Fatalf("find the machine: %v", err)
	}

	f.lab1.setHostKey(t)
	if _, err := f.machines.dialAsLanvoy(ctx, m); !errors.Is(err, sshconn.ErrHostKeyChanged) {
		t.Errorf("signing in after the host key changed returned %v, want ErrHostKeyChanged", err)
	}
}

func TestConnectingAgainRepairsLanvoysRights(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.connect(t, f.debianKey())

	// Someone took sudo away from Lanvoy's account; it still signs in.
	f.lab1.mu.Lock()
	f.lab1.users[AccountName].sudo = false
	f.lab1.mu.Unlock()

	report := f.connect(t, f.debianKey())
	if report.State != changes.Succeeded || report.Steps[1].Result != changes.Done {
		t.Errorf("connecting again %s with the account step %s, want the account repaired", report.State, report.Steps[1].Result)
	}
	if u, _ := f.lab1.user(AccountName); !u.sudo {
		t.Error("Lanvoy's account is still without sudo")
	}
}

func TestConnectingGivesTheRequesterTheWholeScope(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p, err := f.engine.Preview(t.Context(), f.grace, ConnectKind, ConnectParameters{
		Address: f.lab1.address, Credentials: f.give(t, Credentials{Username: "debian", Password: "correct horse battery"}), RequestedBy: f.grace,
	})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if i := slices.IndexFunc(p.Steps, func(s changes.PlannedStep) bool {
		return s.Name == "Give Grace Example, who asked, the whole scope on lab-1"
	}); i < 0 {
		t.Fatalf("the preview's steps are %+v, want one giving Grace the whole scope", p.Steps)
	}
	if err := f.engine.Approve(t.Context(), p.ChangeID, f.grace, "123456", "connecting the lab"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if report, err := f.engine.Start(t.Context(), p.ChangeID, f.grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("connect: %s, %v", report.State, err)
	}
	if n := f.count(t, "SELECT count(*) FROM accounts.scopes WHERE person_id = $1 AND level = 'whole'", f.grace); n != 1 {
		t.Errorf("Grace holds %d whole scopes, want the one on lab-1", n)
	}
}
