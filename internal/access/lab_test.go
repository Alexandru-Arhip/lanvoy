//go:build lab

package access

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

// The lab machines engineers get accounts on: Debian, Ubuntu and Proxmox.
var labMachines = []struct{ name, address string }{
	{"lab-1", "192.168.150.11"},
	{"lab-3", "192.168.150.15"},
	{"lab-pve", "192.168.150.14"},
}

// newKey makes an SSH key pair, as authorized_keys line and private PEM.
func newKey(t *testing.T, comment string) (string, []byte) {
	t.Helper()
	public, private, _ := ed25519.GenerateKey(rand.Reader)
	block, err := ssh.MarshalPrivateKey(private, comment)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	key, _ := ssh.NewPublicKey(public)
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))) + " " + comment, pem.EncodeToMemory(block)
}

// signsIn reports whether username signs in at address with private, and
// has administrator rights there.
func signsIn(t *testing.T, address, username string, private []byte) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	session, err := (sshconn.Client{}).Dial(ctx, address, username, sshconn.Auth{PrivateKey: private}, nil)
	if err != nil {
		return false
	}
	defer func() { _ = session.Close() }()
	out, err := session.Run(ctx, "id -un && sudo -n true && echo sudo", nil)
	if err != nil || string(out) != username+"\nsudo\n" {
		t.Errorf("%s at %s: %q, %v; want the account with sudo", username, address, out, err)
	}
	return true
}

func virsh(t *testing.T, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(context.WithoutCancel(t.Context()), "virsh", append([]string{"--connect", "qemu:///system"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("virsh %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

// TestLabEngineersAccountsOnMachines gives an engineer accounts on the real
// lab machines through scopes, signs her in directly with her key, replaces
// it, disables her, and locks her out of a machine that was off at the time
// once it answers again.
func TestLabEngineersAccountsOnMachines(t *testing.T) {
	ctx := t.Context()
	labKey, err := os.ReadFile(filepath.Join("..", "..", ".dev", "lab_ed25519"))
	if err != nil {
		t.Fatalf("read the lab's key; run make lab-up first: %v", err)
	}
	db := recordtest.New(t)
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, _ := secrets.New(key)
	c := &clock{now: time.Now()}
	acc := New(db.Core, box)
	acc.now = c.Now
	mach := machines.New(db.Core, box, sshconn.Client{})
	fl := flags.New(db.Core)
	mach.UseFlags(fl)
	acc.UseMachines(mach)
	kinds := mach.Kinds()
	maps.Copy(kinds, acc.Kinds())
	engine := changes.New(db.Core, acc, kinds)

	admin, err := acc.StartFirstAdmin(ctx, testName, testUsername, testPassword)
	if err != nil {
		t.Fatalf("start the first admin: %v", err)
	}
	if err := acc.FinishFirstAdmin(ctx, admin, totp.Code(admin.secret, totp.Step(c.Now()))); err != nil {
		t.Fatalf("finish the first admin: %v", err)
	}
	p := &people{fixture: &fixture{db: db, svc: acc, clock: c, dataKey: key}, engine: engine, secret: admin.secret}
	if err := db.Core.QueryRow(ctx, "SELECT person_id FROM accounts.accounts WHERE username = $1", testUsername).Scan(&p.grace); err != nil {
		t.Fatalf("find Grace: %v", err)
	}

	// Grace connects and adopts the three machines.
	emergency, _ := newKey(t, "lab-emergency")
	p.run(t, machines.EmergencyKeysKind, machines.EmergencyKeysParameters{Keys: []string{emergency}})
	ids := map[string]int64{}
	for _, lab := range labMachines {
		handle, err := mach.GiveCredentials(ctx, machines.Credentials{Username: "debian", PrivateKey: labKey})
		if err != nil {
			t.Fatalf("give credentials: %v", err)
		}
		p.run(t, machines.ConnectKind, machines.ConnectParameters{Address: lab.address, Credentials: handle, RequestedBy: p.grace})
		all, _ := mach.Machines(ctx)
		for _, m := range all {
			if m.Address == lab.address {
				ids[lab.name] = m.ID
			}
		}
		p.run(t, machines.AdoptKind, machines.MachineParameters{Machine: ids[lab.name]})
	}

	// Ada, an engineer, adds her own key, then gets the whole of each.
	ada := p.create(t, "Ada Example", "ada", Engineer)
	first, firstPrivate := newKey(t, "ada@laptop")
	addKey := func(line string) {
		t.Helper()
		params, err := acc.AddKeyParameters(ctx, ada.ID, ada.ID, line)
		if err != nil {
			t.Fatalf("parameters: %v", err)
		}
		preview, err := engine.Preview(ctx, ada.ID, SetKeysKind, params)
		if err != nil {
			t.Fatalf("preview: %v", err)
		}
		if report, err := engine.Start(ctx, preview.ChangeID, ada.ID); err != nil || report.State != changes.Succeeded {
			t.Fatalf("add a key: %s, %v %+v", report.State, err, report.Steps)
		}
	}
	addKey(first)
	for _, lab := range labMachines {
		params, _ := acc.GiveScopeParametersFor(ctx, ada.ID, ids[lab.name], Whole)
		p.run(t, GiveScopeKind, params)
	}
	for _, lab := range labMachines {
		if !signsIn(t, lab.address, "ada", firstPrivate) {
			t.Errorf("Ada does not sign in to %s with her key", lab.name)
		}
	}

	// A new key replaces the old one on every machine.
	second, secondPrivate := newKey(t, "ada@new-laptop")
	addKey(second)
	list, _ := acc.Keys(ctx, ada.ID)
	params, _ := acc.RemoveKeyParameters(ctx, ada.ID, ada.ID, list[0].Fingerprint)
	preview, _ := engine.Preview(ctx, ada.ID, SetKeysKind, params)
	if report, err := engine.Start(ctx, preview.ChangeID, ada.ID); err != nil || report.State != changes.Succeeded {
		t.Fatalf("remove the old key: %s, %v", report.State, err)
	}
	for _, lab := range labMachines {
		if signsIn(t, lab.address, "ada", firstPrivate) {
			t.Errorf("Ada's removed key still signs in to %s", lab.name)
		}
		if !signsIn(t, lab.address, "ada", secondPrivate) {
			t.Errorf("Ada's new key does not sign in to %s", lab.name)
		}
	}

	// Disabled, she signs in nowhere; enabled again, everywhere.
	disabled := p.run(t, DisableAccountKind, PersonParameters{Person: ada.ID})
	for _, lab := range labMachines {
		if signsIn(t, lab.address, "ada", secondPrivate) {
			t.Errorf("disabled Ada still signs in to %s", lab.name)
		}
	}
	undo, err := engine.Undo(ctx, disabled.ChangeID, p.grace)
	if err != nil {
		t.Fatalf("undo: %v", err)
	}
	p.finish(t, undo, p.grace, p.secret)
	if !signsIn(t, "192.168.150.11", "ada", secondPrivate) {
		t.Fatal("enabled again, Ada does not sign in to lab-1")
	}

	// lab-1 is off when Ada is disabled: it owes the lock, flagged, and
	// locks her out once it answers again.
	virsh(t, "destroy", "lanvoy-lab-1")
	t.Cleanup(func() {
		cmd := exec.CommandContext(context.Background(), "virsh", "--connect", "qemu:///system", "start", "lanvoy-lab-1")
		_ = cmd.Run() // Already running when the test got that far.
	})
	p.run(t, DisableAccountKind, PersonParameters{Person: ada.ID})
	flagged, _ := fl.List(ctx)
	if len(flagged) != 1 || flagged[0].Level != flags.ActNow || !strings.Contains(flagged[0].Message, "still lets ada sign in") {
		t.Errorf("the flags while lab-1 is off are %+v, want it owing Ada's lock", flagged)
	}
	virsh(t, "start", "lanvoy-lab-1")
	deadline := time.Now().Add(4 * time.Minute)
	for {
		_ = mach.ObserveOnce(ctx)
		var owed int
		_ = db.Superuser.QueryRow(ctx, "SELECT count(*) FROM live.machine_accounts WHERE owed_since IS NOT NULL").Scan(&owed)
		if owed == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("lab-1 still owes %d accounts 4 minutes after it started", owed)
		}
		time.Sleep(5 * time.Second)
	}
	if signsIn(t, "192.168.150.11", "ada", secondPrivate) {
		t.Error("Ada still signs in to lab-1 after it caught up")
	}
	if flagged, _ := fl.List(ctx); len(flagged) != 0 {
		t.Errorf("the flags after lab-1 caught up are %+v, want none", flagged)
	}
	var caughtUp int
	_ = db.Superuser.QueryRow(ctx, "SELECT count(*) FROM history.account_catch_ups WHERE machine_id = $1 AND NOT active", ids["lab-1"]).Scan(&caughtUp)
	if caughtUp != 1 {
		t.Errorf("the history holds %d catch-ups on lab-1, want the lock", caughtUp)
	}

	// Her name replaced, her account on each machine takes the user name of
	// her number, with its group, home folder and comment, locked and
	// without keys; no user ada stays.
	replace, err := acc.ReplaceNameParametersFor(ctx, ada.ID, SuggestedLabel(ada), p.grace)
	if err != nil {
		t.Fatal(err)
	}
	p.run(t, ReplaceNameKind, replace)
	former := FormerUsername(ada.ID)
	for _, lab := range labMachines {
		debian, err := (sshconn.Client{}).Dial(ctx, lab.address, "debian", sshconn.Auth{PrivateKey: labKey}, nil)
		if err != nil {
			t.Fatalf("sign in as debian to %s: %v", lab.name, err)
		}
		out, err := debian.Run(ctx, fmt.Sprintf("getent passwd %[1]s | cut -d: -f5,6; getent passwd ada || echo no ada; "+
			"getent group %[1]s >/dev/null && echo its group; sudo test -e /home/%[1]s/.ssh/authorized_keys && echo keys || echo no keys", former), nil)
		_ = debian.Close()
		if want := former + " (Lanvoy):/home/" + former + "\nno ada\nits group\nno keys\n"; err != nil || string(out) != want {
			t.Errorf("on %s the account reads %q, %v; want %q", lab.name, out, err, want)
		}
		if signsIn(t, lab.address, former, secondPrivate) {
			t.Errorf("the renamed account signs in to %s", lab.name)
		}
	}
	// The renamed accounts go, so the walk, which numbers its people from
	// the start too, finds no user of the same name on the machines.
	for _, lab := range labMachines {
		debian, err := (sshconn.Client{}).Dial(ctx, lab.address, "debian", sshconn.Auth{PrivateKey: labKey}, nil)
		if err != nil {
			t.Fatalf("sign in as debian to %s: %v", lab.name, err)
		}
		out, err := debian.Run(ctx, fmt.Sprintf("sudo userdel --remove %[1]s 2>&1; sudo rm -f /etc/sudoers.d/lanvoy-user-%[1]s /etc/ssh/lanvoy-principals/%[1]s; "+
			"! getent passwd %[1]s", former), nil)
		_ = debian.Close()
		if err != nil {
			t.Errorf("remove %s from %s: %v %s", former, lab.name, err, out)
		}
	}
}
