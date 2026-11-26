package machines

import (
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// adaAccount is Ada's account, with a key the test holds, and her person.
func (f *fixture) adaAccount(t *testing.T, active bool) (MachineAccount, []byte) {
	t.Helper()
	var ada int64
	if err := f.db.Core.QueryRow(t.Context(), "INSERT INTO accounts.people (name) VALUES ('Ada Example') RETURNING id").Scan(&ada); err != nil {
		t.Fatalf("add Ada: %v", err)
	}
	signer, private := newSSHKey(t)
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " ada@laptop"
	return MachineAccount{Person: ada, Username: "ada", Name: "Ada Example", Active: active, Keys: []string{line}}, private
}

// runSteps does each step as the engine would.
func runSteps(t *testing.T, steps []changes.Step) {
	t.Helper()
	for _, s := range steps {
		if err := s.Do(t.Context()); err != nil {
			t.Fatalf("%s: %v", s.Name(), err)
		}
		if err := s.Check(t.Context()); err != nil {
			t.Fatalf("%s: check: %v", s.Name(), err)
		}
	}
}

func (f *fixture) flagged(t *testing.T) []flags.Flag {
	t.Helper()
	list, err := flags.New(f.db.Core).List(t.Context())
	if err != nil {
		t.Fatalf("flags: %v", err)
	}
	return list
}

func TestAPersonsAccountIsCreatedThenLockedOnAMachine(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.machines.UseFlags(flags.New(f.db.Core))
	m, _ := f.adopted(t)
	ada, private := f.adaAccount(t, true)

	steps, err := f.machines.AccountSteps(t.Context(), ada, []int64{m.ID})
	if err != nil || len(steps) != 1 {
		t.Fatalf("steps: %v, %v", steps, err)
	}
	if want := "Create the account ada on lab-1 for Ada Example, with administrator rights and 1 key, at once or when lab-1 next answers"; steps[0].Name() != want {
		t.Errorf("the step reads %q, want %q", steps[0].Name(), want)
	}
	runSteps(t, steps)
	if _, err := f.dialer().Dial(t.Context(), f.lab1.address, "ada", sshconn.Auth{PrivateKey: private}, nil); err != nil {
		t.Errorf("Ada signing in with her key: %v", err)
	}
	if u, _ := f.lab1.user("ada"); !u.sudo || !strings.HasSuffix(u.comment, LanvoyMark) {
		t.Errorf("Ada's account is %+v, want administrator rights and Lanvoy's mark", u)
	}
	// The record holds her account as a user, so the next read sees no
	// outside change.
	f.observeOnce(t)
	if got := f.outsideChanges(t, m.ID); len(got) != 0 {
		t.Errorf("Lanvoy's own work shows as outside changes: %q", got)
	}
	if again, _ := f.machines.AccountSteps(t.Context(), ada, []int64{m.ID}); len(again) != 0 {
		t.Errorf("an account in line gets steps: %v", again)
	}

	ada.Active = false
	steps, _ = f.machines.AccountSteps(t.Context(), ada, []int64{m.ID})
	if len(steps) != 1 || !strings.HasPrefix(steps[0].Name(), "Lock the account ada on lab-1 and end its sessions") || len(steps[0].Effects().Stops) != 1 {
		t.Fatalf("the lock's steps are %v", steps)
	}
	runSteps(t, steps)
	if _, err := f.dialer().Dial(t.Context(), f.lab1.address, "ada", sshconn.Auth{PrivateKey: private}, nil); err == nil {
		t.Error("Ada signs in after her account was locked")
	}
}

func TestAMachineThatDoesNotAnswerOwesTheLockAndCatchesUp(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.machines.UseFlags(flags.New(f.db.Core))
	m, _ := f.adopted(t)
	ada, private := f.adaAccount(t, true)
	steps, _ := f.machines.AccountSteps(t.Context(), ada, []int64{m.ID})
	runSteps(t, steps)

	f.lab1.mu.Lock()
	f.lab1.answers = false
	f.lab1.mu.Unlock()
	ada.Active = false
	steps, _ = f.machines.AccountSteps(t.Context(), ada, []int64{m.ID})
	runSteps(t, steps) // The step succeeds, owing the lock.
	list := f.flagged(t)
	if len(list) != 1 || list[0].Level != flags.ActNow || !strings.Contains(list[0].Message, "still lets ada sign in") {
		t.Errorf("the flags are %+v, want lab-1 owing Ada's lock, to act on now", list)
	}

	f.lab1.mu.Lock()
	f.lab1.answers = true
	f.lab1.mu.Unlock()
	f.observeOnce(t)
	if _, err := f.dialer().Dial(t.Context(), f.lab1.address, "ada", sshconn.Auth{PrivateKey: private}, nil); err == nil {
		t.Error("Ada signs in after lab-1 caught up")
	}
	if list := f.flagged(t); len(list) != 0 {
		t.Errorf("the flags after lab-1 caught up are %+v, want none", list)
	}
	if n := f.count(t, "SELECT count(*) FROM history.account_catch_ups WHERE machine_id = $1 AND NOT active", m.ID); n != 1 {
		t.Errorf("the history holds %d catch-ups, want the lock", n)
	}
	if got := f.outsideChanges(t, m.ID); slices.ContainsFunc(got, func(c string) bool { return strings.HasPrefix(c, "user ada") }) {
		t.Errorf("the lock caught up on shows as an outside change: %q", got)
	}
}

func TestLanvoyNeverTakesOverAUserItDoesNotKeep(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.lab1.mu.Lock()
	f.lab1.users["ada"] = &pretendUser{comment: "Ada, by hand"}
	f.lab1.mu.Unlock()
	m, _ := f.adopted(t)
	f.observeOnce(t)
	ada, _ := f.adaAccount(t, true)
	if _, err := f.machines.AccountSteps(t.Context(), ada, []int64{m.ID}); err == nil || !strings.Contains(err.Error(), "Lanvoy does not keep") {
		t.Errorf("an account over a user Lanvoy does not keep: %v, want a refusal", err)
	}
}

func TestAUserChangedByHandIsAnOutsideChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.connected(t)
	f.observeOnce(t)
	key, _ := newSSHKey(t)
	f.lab1.mu.Lock()
	f.lab1.users["bob"] = &pretendUser{comment: "Bob", keys: []ssh.PublicKey{key.PublicKey()}}
	f.lab1.mu.Unlock()
	f.observeOnce(t)
	want := "user bob: none → active, keys " + ssh.FingerprintSHA256(key.PublicKey())
	if got := f.outsideChanges(t, m.ID); !slices.Contains(got, want) {
		t.Errorf("the outside changes are %q, want %q", got, want)
	}
}

// dialer reaches the fixture's pretend machines as anyone would.
func (f *fixture) dialer() sshconn.Dialer {
	return &pretendDialer{machines: map[string]*pretendMachine{f.lab1.address: f.lab1, f.lab2.address: f.lab2}}
}

func TestAnObservedMachineGetsNoAccountUntilAdopted(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.connected(t)
	ada, private := f.adaAccount(t, true)
	if steps, err := f.machines.AccountSteps(t.Context(), ada, []int64{m.ID}); err != nil || len(steps) != 0 {
		t.Fatalf("an observed machine gets %v, %v; want no step", steps, err)
	}
	// Ada's whole scope on lab-1, then adopting it, puts her account there.
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO accounts.accounts (person_id, username, role, created_at) VALUES ($1, 'ada', 'engineer', now())", []any{ada.Person}},
		{"INSERT INTO accounts.scopes (person_id, machine_id, level, given_at) VALUES ($1, $2, 'whole', now())", []any{ada.Person, m.ID}},
		{"INSERT INTO accounts.ssh_keys (person_id, fingerprint, line, added_at) VALUES ($1, 'SHA256:ada', $2, now())", []any{ada.Person, ada.Keys[0]}},
	} {
		if _, err := f.db.Superuser.Exec(t.Context(), statement.sql, statement.args...); err != nil {
			t.Fatalf("give Ada lab-1: %v", err)
		}
	}
	f.run(t, EmergencyKeysKind, EmergencyKeysParameters{Keys: []string{publicKey(t, "it-safe")}})
	p, err := f.engine.Preview(t.Context(), f.grace, AdoptKind, MachineParameters{Machine: m.ID})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if !slices.ContainsFunc(p.Steps, func(s changes.PlannedStep) bool {
		return strings.HasPrefix(s.Name, "Create the account ada on lab-1 for Ada Example, with administrator rights and 1 key")
	}) {
		t.Fatalf("adopting lab-1 does %+v, want Ada's account created", p.Steps)
	}
	if err := f.engine.Approve(t.Context(), p.ChangeID, f.grace, "123456", "the test"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if report, err := f.engine.Start(t.Context(), p.ChangeID, f.grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("adopt: %s, %v", report.State, err)
	}
	if _, err := f.dialer().Dial(t.Context(), f.lab1.address, "ada", sshconn.Auth{PrivateKey: private}, nil); err != nil {
		t.Errorf("Ada signing in once lab-1 is adopted: %v", err)
	}
}
