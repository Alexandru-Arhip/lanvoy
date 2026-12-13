//go:build lab

package terminal

import (
	"bytes"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
	"github.com/Alexandru-Arhip/lanvoy/internal/totp"
)

var labMachines = []struct{ name, address string }{
	{"lab-1", "192.168.150.11"},
	{"lab-3", "192.168.150.15"},
	{"lab-pve", "192.168.150.14"},
}

// clock moves when the test moves it, so each code is fresh.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) next() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(totp.Period)
	return c.now
}

// lab is the whole stack, on the real lab machines.
type lab struct {
	engine *changes.Engine
	acc    *access.Service
	mach   *machines.Service
	term   *Service
	clock  *clock
	grace  int64
	secret []byte
}

// run previews a change as person, approves it as Grace when it needs
// approval, starts it, and returns its report.
func (l *lab) run(t *testing.T, person int64, kind string, parameters any) changes.Report {
	t.Helper()
	ctx := t.Context()
	p, err := l.engine.Preview(ctx, person, kind, parameters)
	if err != nil {
		t.Fatalf("preview %s: %v", kind, err)
	}
	if len(p.ApprovalReasons) > 0 {
		if err := l.engine.Approve(ctx, p.ChangeID, l.grace, totp.Code(l.secret, totp.Step(l.clock.next())), "the lab"); err != nil {
			t.Fatalf("approve %s: %v", kind, err)
		}
	}
	report, err := l.engine.Start(ctx, p.ChangeID, person)
	if err != nil || report.State != changes.Succeeded {
		t.Fatalf("run %s: %s, %v %+v", kind, report.State, err, report.Steps)
	}
	return report
}

// typeIn types script into a terminal, then exit once it shows done, as a
// person would, and returns what it showed until the shell ended: what is
// typed ahead may be dropped, as sudo does. done is what script prints, never
// a part of what is typed, since the terminal may echo a line more than once
// before it runs.
func typeIn(t *testing.T, s *Session, script, done string) string {
	t.Helper()
	var mu sync.Mutex
	var out bytes.Buffer
	ended := make(chan struct{})
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := s.Output().Read(buf)
			mu.Lock()
			out.Write(buf[:n])
			mu.Unlock()
			if err != nil {
				close(ended)
				return
			}
		}
	}()
	shown := func() string {
		mu.Lock()
		defer mu.Unlock()
		return out.String()
	}
	if _, err := s.Input().Write([]byte(script + "\n")); err != nil {
		t.Fatalf("type: %v", err)
	}
	for deadline := time.Now().Add(30 * time.Second); !strings.Contains(shown(), done); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the terminal did not show %q; it showed:\n%s", done, shown())
		}
	}
	if _, err := s.Input().Write([]byte("exit\n")); err != nil {
		t.Fatalf("type exit: %v", err)
	}
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		t.Fatalf("the shell did not end; it showed:\n%s", shown())
	}
	return shown()
}

func newLab(t *testing.T) *lab {
	t.Helper()
	ctx := t.Context()
	db := recordtest.New(t)
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	box, _ := secrets.New(key)
	l := &lab{clock: &clock{now: time.Now()}}
	l.acc = access.New(db.Core, box)
	l.acc.SetClock(l.clock.Now)
	l.mach = machines.New(db.Core, box, sshconn.Client{})
	l.mach.UseFlags(flags.New(db.Core))
	l.acc.UseMachines(l.mach)
	l.term = New(db.Core, box, l.mach, l.acc)
	l.mach.UseTerminalAuthority(l.term.AuthorityKey)
	l.acc.OnAccessLost(l.term.CloseFor)
	kinds := l.mach.Kinds()
	maps.Copy(kinds, l.acc.Kinds())
	maps.Copy(kinds, l.term.Kinds())
	l.engine = changes.New(db.Core, l.acc, kinds)

	admin, err := l.acc.StartFirstAdmin(ctx, "Grace Example", "grace", "correct horse battery")
	if err != nil {
		t.Fatalf("start the first admin: %v", err)
	}
	if l.secret, err = base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ReplaceAll(admin.AuthenticatorText(), " ", "")); err != nil {
		t.Fatalf("read the secret: %v", err)
	}
	if err := l.acc.FinishFirstAdmin(ctx, admin, totp.Code(l.secret, totp.Step(l.clock.Now()))); err != nil {
		t.Fatalf("finish the first admin: %v", err)
	}
	if err := db.Core.QueryRow(ctx, "SELECT person_id FROM accounts.accounts WHERE username = 'grace'").Scan(&l.grace); err != nil {
		t.Fatalf("find Grace: %v", err)
	}
	return l
}

// TestLabTheTerminalSignsInAsTheEngineer opens terminals as an engineer's own
// account on the Debian, Ubuntu and Proxmox lab machines, finds the
// certificate in the machine's own log, needs a grant on a machine marked
// so every change needs approval, and closes when the engineer is disabled.
func TestLabTheTerminalSignsInAsTheEngineer(t *testing.T) {
	ctx := t.Context()
	labKey, err := os.ReadFile(filepath.Join("..", "..", ".dev", "lab_ed25519"))
	if err != nil {
		t.Fatalf("read the lab's key; run make lab-up first: %v", err)
	}
	l := newLab(t)
	l.run(t, l.grace, machines.EmergencyKeysKind, machines.EmergencyKeysParameters{
		Keys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMS9eB2kEbsvoKmEJ7N6Ck6I6WQOv8yAbz8ER8LBbXKM lab-emergency"},
	})
	ids := map[string]int64{}
	for _, m := range labMachines {
		handle, err := l.mach.GiveCredentials(ctx, machines.Credentials{Username: "debian", PrivateKey: labKey})
		if err != nil {
			t.Fatalf("give credentials: %v", err)
		}
		l.run(t, l.grace, machines.ConnectKind, machines.ConnectParameters{Address: m.address, Credentials: handle, RequestedBy: l.grace})
		all, _ := l.mach.Machines(ctx)
		for _, found := range all {
			if found.Address == m.address {
				ids[m.name] = found.ID
			}
		}
		l.run(t, l.grace, machines.AdoptKind, machines.MachineParameters{Machine: ids[m.name]})
	}

	// Ada, an engineer, with the whole of each machine; her account comes
	// with each scope.
	request, err := l.acc.RequestAccount(ctx, "Ada Example", "ada", access.Engineer, l.grace)
	if err != nil {
		t.Fatal(err)
	}
	l.run(t, l.grace, access.CreateAccountKind, access.CreateAccountParameters{Request: request, CreatedBy: l.grace})
	people, _ := l.acc.People(ctx)
	var ada int64
	for _, p := range people {
		if p.Username == "ada" {
			ada = p.ID
		}
	}
	code, _, err := l.acc.IssueSetupCode(ctx, l.grace, ada)
	if err != nil {
		t.Fatalf("setup code: %v", err)
	}
	e, err := l.acc.StartAccountSetup(ctx, code, "ada's own long password")
	if err != nil {
		t.Fatalf("start the setup: %v", err)
	}
	adaSecret, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ReplaceAll(e.AuthenticatorText(), " ", ""))
	if err := l.acc.FinishAccountSetup(ctx, code, totp.Code(adaSecret, totp.Step(l.clock.Now()))); err != nil {
		t.Fatalf("finish the setup: %v", err)
	}
	for _, m := range labMachines {
		params, _ := l.acc.GiveScopeParametersFor(ctx, ada, ids[m.name], access.Whole)
		l.run(t, l.grace, access.GiveScopeKind, params)
	}

	for _, m := range labMachines {
		session, err := l.term.Open(ctx, ada, ids[m.name], 80, 24)
		if err != nil {
			t.Fatalf("open a terminal on %s: %v", m.name, err)
		}
		shown := typeIn(t, session, "id -un; sudo -n true && printf 'SUDO-%s\\n' OK", "SUDO-OK")
		select {
		case <-session.Closed():
		case <-time.After(10 * time.Second):
			t.Errorf("the session on %s stays open after its shell ended", m.name)
		}
		if !strings.Contains(shown, "ada\r\n") || !strings.Contains(shown, "SUDO-OK") {
			t.Errorf("the terminal on %s showed:\n%s\nwant ada, with sudo", m.name, shown)
		}
		// The machine's own log names the account and the certificate.
		debian, err := (sshconn.Client{}).Dial(ctx, m.address, "debian", sshconn.Auth{PrivateKey: labKey}, nil)
		if err != nil {
			t.Fatalf("sign in as debian to %s: %v", m.name, err)
		}
		logged, err := debian.Run(ctx, "sudo journalctl --no-pager --since '-10min' _COMM=sshd _COMM=sshd-session", nil)
		_ = debian.Close()
		want := "Accepted publickey for ada from 192.168.150.1 port"
		id := fmt.Sprintf("ID lanvoy terminal session %d for person %d", session.ID, ada)
		if err != nil || !strings.Contains(string(logged), want) || !strings.Contains(string(logged), id) {
			t.Errorf("the log of %s lacks %q with %q: %v\n%s", m.name, want, id, err, lastLines(string(logged), 8))
		}
	}

	// On a marked machine, a terminal needs a grant, good for one.
	l.run(t, l.grace, access.SetEveryChangeKind, access.SetEveryChangeParameters{Machine: ids["lab-1"], Required: true})
	if _, err := l.term.Open(ctx, ada, ids["lab-1"], 80, 24); !errors.Is(err, ErrNeedsGrant) {
		t.Fatalf("a terminal on marked lab-1 without a grant: %v", err)
	}
	l.run(t, ada, GrantKind, GrantParameters{Person: ada, Machine: ids["lab-1"]})
	session, err := l.term.Open(ctx, ada, ids["lab-1"], 80, 24)
	if err != nil {
		t.Fatalf("a terminal with the grant: %v", err)
	}

	// Disabling Ada closes the terminal she has open.
	l.run(t, l.grace, access.DisableAccountKind, access.PersonParameters{Person: ada})
	select {
	case <-session.Closed():
	case <-time.After(10 * time.Second):
		t.Error("Ada's terminal stays open after she was disabled")
	}
}

func lastLines(text string, n int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
