package terminal

import (
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// scope gives Ada the whole of lab-1, without an account there.
func (f *fixture) scope(t *testing.T) {
	t.Helper()
	if _, err := f.db.Superuser.Exec(t.Context(),
		"INSERT INTO accounts.scopes (person_id, machine_id, level, given_at) VALUES ($1, $2, 'whole', now())", f.ada, f.machine); err != nil {
		t.Fatal(err)
	}
}

func TestAConsoleOpensOnAnObservedMachineWithoutAnAccountAndIsRecorded(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if _, _, err := f.s.AllowedConsole(t.Context(), f.ada, f.machine); !errors.Is(err, ErrNotAllowed) ||
		err.Error() != "no console may open there: your scopes do not cover the whole of lab-1 or its guests" {
		t.Errorf("uncovered: %v", err)
	}
	f.scope(t)
	f.machines.machine.State, f.machines.machine.Reachable = machines.Observed, false
	session, err := f.s.OpenConsole(t.Context(), f.ada, f.machine)
	if err != nil {
		t.Fatal(err)
	}
	// The fake console echoes through a pipe, which a write waits on.
	go func() { _, _ = session.Input().Write([]byte("ver\r")) }()
	buf := make([]byte, 16)
	if n, err := io.ReadAtLeast(session.Output(), buf, 4); err != nil || string(buf[:n]) != "ver\r" {
		t.Errorf("echo: %q, %v", buf[:n], err)
	}
	session.Close()
	var kind string
	var ended bool
	if err := f.db.Superuser.QueryRow(t.Context(), `
		SELECT s.kind, EXISTS (SELECT FROM history.terminal_session_ends e WHERE e.session_id = s.id)
		FROM history.terminal_sessions s WHERE s.id = $1`, session.ID).Scan(&kind, &ended); err != nil || kind != Console || !ended {
		t.Errorf("recorded: %q, ended %v, %v", kind, ended, err)
	}
	var summary string
	if err := f.db.Superuser.QueryRow(t.Context(), "SELECT kind FROM history.entries WHERE key = $1", "console session:"+strconv.FormatInt(session.ID, 10)).Scan(&summary); err != nil || summary != "console session" {
		t.Errorf("history: %q, %v", summary, err)
	}
}

func TestAMachineWithoutAConsoleSaysWhy(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.scope(t)
	f.machines.noConsole = errors.New("lab-1 has no console: serial-over-LAN is off on the interface")
	_, err := f.s.OpenConsole(t.Context(), f.ada, f.machine)
	if !errors.Is(err, ErrNotAllowed) || err.Error() != "no console may open there: lab-1 has no console: serial-over-LAN is off on the interface" {
		t.Errorf("got %v", err)
	}
}

func TestOneConsoleOpensPerMachineAndTheRefusalNamesWhoHoldsIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.scope(t)
	first, err := f.s.OpenConsole(t.Context(), f.ada, f.machine)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.s.OpenConsole(t.Context(), f.ada, f.machine)
	if !errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), "Ada Example has had lab-1's console open since ") {
		t.Fatalf("a second console: %v", err)
	}
	first.Close()
	second, err := f.s.OpenConsole(t.Context(), f.ada, f.machine)
	if err != nil {
		t.Fatalf("once closed: %v", err)
	}
	// A console the interface ends ends the session.
	_ = f.machines.consoles[1].Close()
	select {
	case <-second.Closed():
	case <-time.After(5 * time.Second):
		t.Fatal("the session stays open after its console closed")
	}
}

func TestAMarkedMachineOpensOneConsolePerGrantOfItsKind(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.scope(t)
	f.machines.machine.ApprovalForEveryChange = true
	if _, err := f.s.OpenConsole(t.Context(), f.ada, f.machine); !errors.Is(err, ErrNeedsGrant) ||
		err.Error() != "every change on this machine needs approval: ask for a console first" {
		t.Fatalf("without a grant: %v", err)
	}
	run := func(kind string) {
		t.Helper()
		p, err := f.engine.Preview(t.Context(), f.ada, GrantKind, GrantParameters{Person: f.ada, Machine: f.machine, Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		if kind == Console && p.Steps[0].Name != "Let Ada Example open lab-1's console once within 15 minutes" {
			t.Errorf("the grant's preview: %s", p.Steps[0].Name)
		}
		if report, err := f.engine.Start(t.Context(), p.ChangeID, f.ada); err != nil || report.State != changes.Succeeded {
			t.Fatalf("grant: %s, %v", report.State, err)
		}
	}
	// A terminal's grant opens no console.
	if _, err := f.db.Superuser.Exec(t.Context(),
		"INSERT INTO live.machine_accounts (person_id, machine_id, username, name, active, keys) VALUES ($1, $2, 'ada', 'Ada', true, '{}')",
		f.ada, f.machine); err != nil {
		t.Fatal(err)
	}
	run(Terminal)
	if _, err := f.s.OpenConsole(t.Context(), f.ada, f.machine); !errors.Is(err, ErrNeedsGrant) {
		t.Fatalf("on a terminal's grant: %v", err)
	}
	run(Console)
	session, err := f.s.OpenConsole(t.Context(), f.ada, f.machine)
	if err != nil {
		t.Fatalf("on a console's grant: %v", err)
	}
	session.Close()
	if _, err := f.s.OpenConsole(t.Context(), f.ada, f.machine); !errors.Is(err, ErrNeedsGrant) {
		t.Errorf("a second console on one grant: %v", err)
	}
}

func TestLosingAccessClosesTheConsole(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.scope(t)
	session, err := f.s.OpenConsole(t.Context(), f.ada, f.machine)
	if err != nil {
		t.Fatal(err)
	}
	f.s.CloseFor(f.ada, f.machine)
	select {
	case <-session.Closed():
	case <-time.After(5 * time.Second):
		t.Fatal("the console stays open after its person lost access")
	}
	if _, err := f.s.OpenConsole(t.Context(), f.ada, f.machine); err != nil {
		t.Errorf("the console stays held: %v", err)
	}
}
