package machines

import (
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// bothAdopted adopts lab-1 and lab-2.
func (f *fixture) bothAdopted(t *testing.T) (Machine, Machine) {
	t.Helper()
	lab1, _ := f.adopted(t)
	if report := f.connectAt(t, f.lab2.address, f.debianKey()); report.State != changes.Succeeded {
		t.Fatalf("connect lab-2: %s", report.State)
	}
	m, err := f.machines.machineAt(t.Context(), f.lab2.address)
	if err != nil {
		t.Fatalf("find lab-2: %v", err)
	}
	if report := f.run(t, AdoptKind, MachineParameters{Machine: m.ID}); report.State != changes.Succeeded {
		t.Fatalf("adopt lab-2: %s %+v", report.State, report.Steps)
	}
	return lab1, f.machine(t, m.ID)
}

// serviceKey returns a key a service holds: its authorized_keys line and
// private key.
func serviceKey(t *testing.T, comment string) (string, []byte) {
	t.Helper()
	signer, private := newSSHKey(t)
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " " + comment, private
}

func (f *fixture) signsIn(t *testing.T, address, username string, private []byte) bool {
	t.Helper()
	_, err := f.dialer().Dial(t.Context(), address, username, sshconn.Auth{PrivateKey: private}, nil)
	return err == nil
}

func TestALocalUserIsCreatedOnTheChosenMachinesAndSignsIn(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	lab1, lab2 := f.bothAdopted(t)
	key, private := serviceKey(t, "backup@vault")
	params, err := NewLocalUser("svc-backup", " Nightly backups ", []string{key, "", key}, []int64{lab1.ID, lab2.ID})
	if err != nil || len(params.Keys) != 1 || params.Comment != "Nightly backups" {
		t.Fatalf("the parameters: %+v, %v", params, err)
	}
	p, err := f.engine.Preview(t.Context(), f.grace, CreateLocalUserKind, params)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if len(p.ApprovalReasons) != 0 || len(p.Steps) != 2 || p.Steps[1].Name != "Create the local user svc-backup on lab-2, with 1 key and no administrator rights" {
		t.Errorf("the preview: %+v, approval %q", p.Steps, p.ApprovalReasons)
	}
	if report, err := f.engine.Start(t.Context(), p.ChangeID, f.grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("create: %s, %v %+v", report.State, err, report.Steps)
	}
	for _, lab := range []*pretendMachine{f.lab1, f.lab2} {
		u, ok := lab.user("svc-backup")
		if !ok || u.sudo || u.comment != "Nightly backups "+LanvoyMark {
			t.Errorf("the user on %s is %+v, want Lanvoy's mark and no administrator rights", lab.facts.HostName, u)
		}
		if !f.signsIn(t, lab.address, "svc-backup", private) {
			t.Errorf("the service cannot sign in to %s with its key", lab.facts.HostName)
		}
	}
	f.observeOnce(t)
	if got := f.outsideChanges(t, lab1.ID); len(got) != 0 {
		t.Errorf("Lanvoy's own work shows as outside changes: %q", got)
	}
	list, err := f.machines.LocalUsers(t.Context())
	if err != nil || len(list) != 1 || len(list[0].Machines) != 2 || !list[0].Machines[0].Present || list[0].Comment != "Nightly backups" {
		t.Errorf("the local users: %+v, %v", list, err)
	}
	var local bool
	for _, u := range f.machine(t, lab1.ID).Users {
		local = local || (u.Name == "svc-backup" && u.Local && u.Lanvoy)
	}
	if !local {
		t.Errorf("lab-1 does not show svc-backup as a local user Lanvoy created: %+v", f.machine(t, lab1.ID).Users)
	}

	// Creating it again with the same keys finds it done; with others, it
	// is a key change.
	if _, err := f.engine.Preview(t.Context(), f.grace, CreateLocalUserKind, params); err != nil {
		t.Errorf("creating it again as it is: %v", err)
	}
	other, _ := serviceKey(t, "other")
	again, _ := NewLocalUser("svc-backup", "Nightly backups", []string{other}, []int64{lab1.ID})
	if _, err := f.engine.Preview(t.Context(), f.grace, CreateLocalUserKind, again); err == nil || !strings.Contains(err.Error(), "change its keys instead") {
		t.Errorf("creating it again with other keys: %v", err)
	}
}

func TestALocalUserTakesNoNameItMustNot(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	lab1, _ := f.adopted(t)
	key, _ := serviceKey(t, "svc")
	if _, err := f.db.Core.Exec(t.Context(), `
		INSERT INTO accounts.accounts (person_id, username, role, created_at) VALUES ($1, 'grace', 'admin', now())`, f.grace); err != nil {
		t.Fatalf("give Grace an account: %v", err)
	}
	for _, c := range []struct{ name, username, want string }{
		{"a person's", "grace", "the user name of a person"},
		{"Lanvoy's own", AccountName, "Lanvoy's own account"},
		{"the emergency account", EmergencyAccount, "Lanvoy's own account"},
		{"an existing user's", "debian", "Lanvoy never takes over an existing user"},
	} {
		params, err := NewLocalUser(c.username, "", []string{key}, []int64{lab1.ID})
		if err == nil {
			_, err = f.engine.Preview(t.Context(), f.grace, CreateLocalUserKind, params)
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s name: %v, want %q", c.name, err, c.want)
		}
	}
	for _, c := range []struct {
		name     string
		username string
		comment  string
		keys     []string
		machines []int64
	}{
		{"a name with capitals", "Svc", "", []string{key}, []int64{lab1.ID}},
		{"no key", "svc", "", nil, []int64{lab1.ID}},
		{"a weak key", "svc", "", []string{"ssh-dss AAAAB3NzaC1kc3MAAACBAP svc"}, []int64{lab1.ID}},
		{"no machine", "svc", "", []string{key}, nil},
		{"a machine twice", "svc", "", []string{key}, []int64{lab1.ID, lab1.ID}},
		{"a colon in the description", "svc", "a:b", []string{key}, []int64{lab1.ID}},
	} {
		if _, err := NewLocalUser(c.username, c.comment, c.keys, c.machines); err == nil {
			t.Errorf("%s is taken", c.name)
		}
	}
}

func TestALocalUsersKeysChangeAndTheChangeUndoes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	lab1, _ := f.adopted(t)
	oldKey, oldPrivate := serviceKey(t, "old")
	params, _ := NewLocalUser("svc", "", []string{oldKey}, []int64{lab1.ID})
	f.run(t, CreateLocalUserKind, params)

	newKey, newPrivate := serviceKey(t, "new")
	keys, err := f.machines.LocalUserKeysParametersFor(t.Context(), "svc", []string{newKey}, []int64{lab1.ID})
	if err != nil {
		t.Fatalf("the keys' parameters: %v", err)
	}
	p, err := f.engine.Preview(t.Context(), f.grace, LocalUserKeysKind, keys)
	if err != nil || len(p.ApprovalReasons) != 0 || p.Steps[0].Name != "Put 1 key in the local user svc on lab-1" {
		t.Fatalf("the preview: %+v, %q, %v", p.Steps, p.ApprovalReasons, err)
	}
	if report, err := f.engine.Start(t.Context(), p.ChangeID, f.grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("change the keys: %s, %v", report.State, err)
	}
	if f.signsIn(t, f.lab1.address, "svc", oldPrivate) || !f.signsIn(t, f.lab1.address, "svc", newPrivate) {
		t.Error("after the change, the old key signs in or the new one does not")
	}
	undo, err := f.engine.Undo(t.Context(), p.ChangeID, f.grace)
	if err != nil {
		t.Fatalf("preview the undo: %v", err)
	}
	if report, err := f.engine.Start(t.Context(), undo.ChangeID, f.grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("undo: %s, %v", report.State, err)
	}
	if !f.signsIn(t, f.lab1.address, "svc", oldPrivate) || f.signsIn(t, f.lab1.address, "svc", newPrivate) {
		t.Error("after the undo, the old key does not sign in or the new one does")
	}
	if _, err := f.machines.LocalUserKeysParametersFor(t.Context(), "debian", []string{newKey}, []int64{lab1.ID}); err == nil {
		t.Error("the keys of a user Lanvoy did not create are offered for change")
	}
}

func TestRemovingALocalUserNeedsApprovalAndRemovesItsFiles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	lab1, lab2 := f.bothAdopted(t)
	key, _ := serviceKey(t, "svc")
	params, _ := NewLocalUser("svc", "", []string{key}, []int64{lab1.ID, lab2.ID})
	created := f.run(t, CreateLocalUserKind, params)

	// Undoing the creation is removing the user.
	undo, err := f.engine.Undo(t.Context(), created.ChangeID, f.grace)
	if err != nil || len(undo.Steps) != 4 || undo.Steps[0].Name != "Lock the local user svc on lab-1 and end its processes" {
		t.Fatalf("the undo: %+v, %v", undo.Steps, err)
	}
	p, err := f.engine.Preview(t.Context(), f.grace, RemoveLocalUserKind, RemoveLocalUserParameters{Username: "svc", Machines: []int64{lab1.ID}})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if len(p.ApprovalReasons) == 0 || len(p.Steps) != 2 || p.Steps[1].Name != "Remove the local user svc and its files from lab-1" ||
		len(p.Steps[1].Effects.Destroys) != 1 || p.Steps[1].Effects.Undoable {
		t.Errorf("the preview: %+v, approval %q", p.Steps, p.ApprovalReasons)
	}
	f.run(t, RemoveLocalUserKind, RemoveLocalUserParameters{Username: "svc", Machines: []int64{lab1.ID}})
	if _, ok := f.lab1.user("svc"); ok {
		t.Error("lab-1 still has the user")
	}
	if _, ok := f.lab2.user("svc"); !ok {
		t.Error("lab-2 lost the user, which the change did not choose")
	}
	f.observeOnce(t)
	if got := f.outsideChanges(t, lab1.ID); len(got) != 0 {
		t.Errorf("Lanvoy's own work shows as outside changes: %q", got)
	}
	if list, _ := f.machines.LocalUsers(t.Context()); len(list) != 1 || len(list[0].Machines) != 1 || list[0].Machines[0].Machine != lab2.ID {
		t.Errorf("the local users: %+v", list)
	}
	if _, err := f.engine.Preview(t.Context(), f.grace, RemoveLocalUserKind, RemoveLocalUserParameters{Username: "debian", Machines: []int64{lab1.ID}}); err == nil {
		t.Error("removing a user Lanvoy did not create is offered")
	}
}

func TestACreationRetriedFinishesWhereItFailed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	lab1, lab2 := f.bothAdopted(t)
	key, private := serviceKey(t, "svc")
	params, _ := NewLocalUser("svc", "", []string{key}, []int64{lab1.ID, lab2.ID})
	p, err := f.engine.Preview(t.Context(), f.grace, CreateLocalUserKind, params)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	f.lab2.mu.Lock()
	f.lab2.answers = false
	f.lab2.mu.Unlock()
	if report, _ := f.engine.Start(t.Context(), p.ChangeID, f.grace); report.State != changes.Failed {
		t.Fatalf("with lab-2 silent: %s, want failed", report.State)
	}
	f.lab2.mu.Lock()
	f.lab2.answers = true
	f.lab2.mu.Unlock()
	if report, err := f.engine.Retry(t.Context(), p.ChangeID, f.grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("retry: %s, %v %+v", report.State, err, report.Steps)
	}
	if !f.signsIn(t, f.lab2.address, "svc", private) {
		t.Error("the retry did not create the user on lab-2")
	}
}

func TestALocalUserThatCannotSignInFailsItsStep(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	lab1, _ := f.adopted(t)
	f.lab1.mu.Lock()
	f.lab1.refuseSignIn = true
	f.lab1.mu.Unlock()
	key, _ := serviceKey(t, "svc")
	params, _ := NewLocalUser("svc", "", []string{key}, []int64{lab1.ID})
	report := f.run(t, CreateLocalUserKind, params)
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "sshd denies it") {
		t.Errorf("the change: %s %+v, want its step failed with sshd's refusal", report.State, report.Steps)
	}
}

func TestALeftoverOfLanvoysOwnIsTakenBack(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	lab1, _ := f.adopted(t)
	// A step that failed after creating the user, before the record did.
	f.lab1.mu.Lock()
	f.lab1.users["svc"] = &pretendUser{comment: "Half made " + LanvoyMark}
	f.lab1.mu.Unlock()
	key, private := serviceKey(t, "svc")
	params, _ := NewLocalUser("svc", "", []string{key}, []int64{lab1.ID})
	if report := f.run(t, CreateLocalUserKind, params); report.State != changes.Succeeded {
		t.Fatalf("create over Lanvoy's own leftover: %s %+v", report.State, report.Steps)
	}
	if !f.signsIn(t, f.lab1.address, "svc", private) {
		t.Error("the user does not sign in")
	}
}
