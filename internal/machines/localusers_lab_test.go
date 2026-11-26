//go:build lab

package machines

import (
	"context"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// labConnectOn connects one more lab machine to svc.
func labConnectOn(t *testing.T, svc *Service, engine *changes.Engine, grace int64, given Credentials, address string) Machine {
	t.Helper()
	ctx := t.Context()
	handle, err := svc.GiveCredentials(ctx, given)
	if err != nil {
		t.Fatalf("give credentials: %v", err)
	}
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, ConnectKind, ConnectParameters{Address: address, Credentials: handle})
	})
	m, err := svc.machineAt(ctx, address)
	if err != nil {
		t.Fatalf("find the machine at %s: %v", address, err)
	}
	return m
}

// TestLabLocalUsers creates a local user on the Debian, Ubuntu and Proxmox
// lab machines, signs in with its key, replaces the key, then removes the
// user and its files.
func TestLabLocalUsers(t *testing.T) {
	svc, engine, grace, given := labFixture(t)
	ctx := t.Context()
	addresses := []string{"192.168.150.11", "192.168.150.15", "192.168.150.14"}
	emergency, _ := newSSHKey(t)
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, EmergencyKeysKind, EmergencyKeysParameters{
			Keys: []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(emergency.PublicKey()))) + " lab-emergency"},
		})
	})
	var ids []int64
	for _, address := range addresses {
		m := labConnectOn(t, svc, engine, grace, given, address)
		labRun(t, engine, grace, func() (changes.Preview, error) {
			return engine.Preview(ctx, grace, AdoptKind, MachineParameters{Machine: m.ID})
		})
		ids = append(ids, m.ID)
	}
	run := func(kind string, params any) changes.Report {
		t.Helper()
		return labRun(t, engine, grace, func() (changes.Preview, error) { return engine.Preview(ctx, grace, kind, params) })
	}
	key := func(comment string) (string, []byte) {
		signer, private := newSSHKey(t)
		return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " " + comment, private
	}
	signIn := func(address string, private []byte) (string, error) {
		session, err := (sshconn.Client{}).Dial(ctx, address, "svc-lab", sshconn.Auth{PrivateKey: private}, nil)
		if err != nil {
			return "", err
		}
		defer func() { _ = session.Close() }()
		out, err := session.Run(ctx, "id -un; sudo -n true 2>/dev/null && echo SUDO-OK; true", nil)
		return string(out), err
	}

	// Debian's own backup user is not Lanvoy's to take.
	oldLine, oldPrivate := key("svc-lab@old")
	taken, _ := NewLocalUser("backup", "", []string{oldLine}, ids)
	if _, err := engine.Preview(ctx, grace, CreateLocalUserKind, taken); err == nil || !strings.Contains(err.Error(), "never takes over") {
		t.Errorf("creating Debian's backup user: %v", err)
	}

	params, err := NewLocalUser("svc-lab", "The lab's service", []string{oldLine}, ids)
	if err != nil {
		t.Fatalf("the parameters: %v", err)
	}
	run(CreateLocalUserKind, params)
	for _, address := range addresses {
		out, err := signIn(address, oldPrivate)
		if err != nil || out != "svc-lab\n" {
			t.Errorf("signing in to %s as svc-lab: %q, %v; want svc-lab, without sudo", address, out, err)
		}
	}

	newLine, newPrivate := key("svc-lab@new")
	keys, err := svc.LocalUserKeysParametersFor(ctx, "svc-lab", []string{newLine}, ids)
	if err != nil {
		t.Fatalf("the keys' parameters: %v", err)
	}
	run(LocalUserKeysKind, keys)
	for _, address := range addresses {
		if _, err := signIn(address, oldPrivate); err == nil {
			t.Errorf("the old key still signs in to %s", address)
		}
		if _, err := signIn(address, newPrivate); err != nil {
			t.Errorf("the new key does not sign in to %s: %v", address, err)
		}
	}

	// Removing it from lab-1 leaves no account or files there, and the
	// others as they were; then it goes from them too.
	run(RemoveLocalUserKind, RemoveLocalUserParameters{Username: "svc-lab", Machines: ids[:1]})
	debian, err := (sshconn.Client{}).Dial(ctx, addresses[0], "debian", given.auth(), nil)
	if err != nil {
		t.Fatalf("sign in as debian: %v", err)
	}
	out, _ := debian.Run(ctx, "getent passwd svc-lab; test -e /home/svc-lab && echo FILES; true", nil)
	_ = debian.Close()
	if strings.TrimSpace(string(out)) != "" {
		t.Errorf("lab-1 keeps %q after the removal", out)
	}
	if _, err := signIn(addresses[1], newPrivate); err != nil {
		t.Errorf("lab-3 lost the user, which the removal did not choose: %v", err)
	}
	report := run(RemoveLocalUserKind, RemoveLocalUserParameters{Username: "svc-lab", Machines: ids[1:]})
	if len(report.Steps) != 4 {
		t.Errorf("removing it from two machines took %d steps, want 4", len(report.Steps))
	}
	if list, _ := svc.LocalUsers(ctx); len(list) != 0 {
		t.Errorf("the record keeps %+v", list)
	}

	// A user sshd denies fails the check, on the machine itself.
	byHand := func(script string) {
		t.Helper()
		session, err := (sshconn.Client{}).Dial(ctx, addresses[0], "debian", given.auth(), nil)
		if err != nil {
			t.Fatalf("sign in as debian: %v", err)
		}
		defer func() { _ = session.Close() }()
		if out, err := session.Run(ctx, script, nil); err != nil {
			t.Fatalf("%s: %v %s", script, err, out)
		}
	}
	byHand(`echo "DenyUsers svc-deny" | sudo tee /etc/ssh/sshd_config.d/99-lanvoy-lab.conf >/dev/null`)
	t.Cleanup(func() {
		session, err := (sshconn.Client{}).Dial(context.Background(), addresses[0], "debian", given.auth(), nil)
		if err == nil {
			_, _ = session.Run(context.Background(), "sudo rm -f /etc/ssh/sshd_config.d/99-lanvoy-lab.conf; sudo userdel --remove svc-deny 2>/dev/null; true", nil)
			_ = session.Close()
		}
	})
	denied, _ := NewLocalUser("svc-deny", "", []string{newLine}, ids[:1])
	p, err := engine.Preview(ctx, grace, CreateLocalUserKind, denied)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if report, _ := engine.Start(ctx, p.ChangeID, grace); report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "sshd denies it") {
		t.Errorf("creating a user sshd denies: %s %+v, want its step failed by the check", report.State, report.Steps)
	}
}
