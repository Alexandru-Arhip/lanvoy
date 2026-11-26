package access

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// fakeMachines stands in for the machines package: each step it gives says
// what it would do, and records it when done.
type fakeMachines struct {
	mu   sync.Mutex
	done []string
}

func (m *fakeMachines) AccountSteps(_ context.Context, a machines.MachineAccount, ids []int64) ([]changes.Step, error) {
	var steps []changes.Step
	for _, id := range ids {
		state := "lock"
		if a.Active {
			state = fmt.Sprintf("keep with %d keys", len(a.Keys))
		}
		steps = append(steps, &fakeAccountStep{m: m, name: fmt.Sprintf("%s %s on machine %d", state, a.Username, id)})
	}
	return steps, nil
}

func (m *fakeMachines) list() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.done)
}

type fakeAccountStep struct {
	m    *fakeMachines
	name string
}

func (s *fakeAccountStep) Name() string                       { return s.name }
func (s *fakeAccountStep) Effects() changes.Effects           { return changes.Effects{Undoable: true} }
func (s *fakeAccountStep) Done(context.Context) (bool, error) { return false, nil }
func (s *fakeAccountStep) Check(context.Context) error        { return nil }
func (s *fakeAccountStep) Do(context.Context) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.done = append(s.m.done, s.name)
	return nil
}

func keyLine(t *testing.T, public any, comment string) string {
	t.Helper()
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))) + " " + comment
}

func TestAProfileTakesStrongSSHKeysOnly(t *testing.T) {
	t.Parallel()
	edPublic, _, _ := ed25519.GenerateKey(rand.Reader)
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	weak, _ := rsa.GenerateKey(rand.Reader, 2048)
	strong, _ := rsa.GenerateKey(rand.Reader, 3072)
	for _, c := range []struct {
		name, text string
		ok         bool
	}{
		{"Ed25519", keyLine(t, edPublic, "ada@laptop"), true},
		{"ECDSA", keyLine(t, &ec.PublicKey, "ada@phone"), true},
		{"RSA of 3072 bits", keyLine(t, &strong.PublicKey, "ada@old"), true},
		{"RSA of 2048 bits", keyLine(t, &weak.PublicKey, "ada@older"), false},
		{"not a key", "hello", false},
	} {
		line, fingerprint, err := ParseKey("  " + c.text + "  ")
		if (err == nil) != c.ok {
			t.Errorf("%s: %v, want accepted %t", c.name, err, c.ok)
		}
		if c.ok && (!strings.HasPrefix(fingerprint, "SHA256:") || line != c.text) {
			t.Errorf("%s: %q, %q", c.name, line, fingerprint)
		}
	}
}

func TestScopesKeysAndDisablingKeepAccountsOnMachines(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ctx := t.Context()
	fake := &fakeMachines{}
	p.svc.UseMachines(fake)
	lab1 := p.addMachine(t, "lab-1")
	p.give(t, p.grace, lab1, Whole)
	ada := p.create(t, "Ada Example", "ada", Engineer)
	p.setUp(t, ada, "a password long enough")

	// A whole scope brings an account; a workloads scope none.
	params, _ := p.svc.GiveScopeParametersFor(ctx, ada.ID, lab1, Whole)
	p.run(t, GiveScopeKind, params)
	want := fmt.Sprintf("keep with 0 keys ada on machine %d", lab1)
	if got := fake.list(); !slices.Equal(got, []string{want}) {
		t.Fatalf("giving the scope did %q, want %q", got, want)
	}

	// Ada adds her own key: no approval, the account follows on lab-1.
	edPublic, _, _ := ed25519.GenerateKey(rand.Reader)
	keys, err := p.svc.AddKeyParameters(ctx, ada.ID, ada.ID, keyLine(t, edPublic, "ada@laptop"))
	if err != nil {
		t.Fatalf("parameters: %v", err)
	}
	preview, err := p.engine.Preview(ctx, ada.ID, SetKeysKind, keys)
	if err != nil || len(preview.ApprovalReasons) != 0 {
		t.Fatalf("Ada's own key change: %+v, %v; want no approval", preview.ApprovalReasons, err)
	}
	if _, err := p.engine.Start(ctx, preview.ChangeID, ada.ID); err != nil {
		t.Fatalf("start: %v", err)
	}
	if got := fake.list(); got[len(got)-1] != fmt.Sprintf("keep with 1 keys ada on machine %d", lab1) {
		t.Errorf("the key change did %q", got)
	}
	if list, _ := p.svc.Keys(ctx, ada.ID); len(list) != 1 || list[0].Comment != "ada@laptop" {
		t.Errorf("Ada's profile holds %+v", list)
	}

	// Grace removing Ada's key is an access change.
	list, _ := p.svc.Keys(ctx, ada.ID)
	remove, _ := p.svc.RemoveKeyParameters(ctx, ada.ID, p.grace, list[0].Fingerprint)
	removal, _ := p.engine.Preview(ctx, p.grace, SetKeysKind, remove)
	if !slices.Contains(removal.ApprovalReasons, "it changes access") {
		t.Errorf("an admin removing Ada's key needs approval for %q, want an access change", removal.ApprovalReasons)
	}

	// Disabling Ada locks the account the record keeps for her on lab-1.
	if _, err := p.db.Superuser.Exec(ctx, `
		INSERT INTO live.machine_accounts (machine_id, person_id, username, name, active, keys)
		VALUES ($1, $2, 'ada', 'Ada Example', true, '{}')`, lab1, ada.ID); err != nil {
		t.Fatalf("record Ada's account: %v", err)
	}
	disabled := p.run(t, DisableAccountKind, PersonParameters{Person: ada.ID})
	if got := fake.list(); got[len(got)-1] != fmt.Sprintf("lock ada on machine %d", lab1) {
		t.Errorf("disabling Ada did %q, want her account on lab-1 locked", got)
	}
	if len(disabled.Steps) != 2 || disabled.Steps[1].Name != fmt.Sprintf("lock ada on machine %d", lab1) {
		t.Errorf("the disable change's steps are %+v, want the lock after the disable", disabled.Steps)
	}
}

func TestLosingAMachineOrBeingDisabledTellsTheTerminals(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	ctx := t.Context()
	var lost []string
	var mu sync.Mutex
	p.svc.OnAccessLost(func(person, machine int64) {
		mu.Lock()
		defer mu.Unlock()
		lost = append(lost, fmt.Sprintf("%d:%d", person, machine))
	})
	lab1 := p.addMachine(t, "lab-1")
	p.give(t, p.grace, lab1, Whole)
	ada := p.create(t, "Ada Example", "ada", Engineer)
	p.setUp(t, ada, "a password long enough")
	params, _ := p.svc.GiveScopeParametersFor(ctx, ada.ID, lab1, Whole)
	p.run(t, GiveScopeKind, params)
	narrow, _ := p.svc.GiveScopeParametersFor(ctx, ada.ID, lab1, Workloads)
	p.run(t, GiveScopeKind, narrow)
	p.run(t, DisableAccountKind, PersonParameters{Person: ada.ID})
	mu.Lock()
	defer mu.Unlock()
	if want := []string{fmt.Sprintf("%d:%d", ada.ID, lab1), fmt.Sprintf("%d:0", ada.ID)}; !slices.Equal(lost, want) {
		t.Errorf("the terminals heard %q, want %q", lost, want)
	}
}
