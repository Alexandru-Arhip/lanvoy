package machines

import (
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/ipmi"
	"github.com/Alexandru-Arhip/lanvoy/internal/redfish/redfishtest"
)

// readConsole reads a console until it shows want, or fails after a few
// seconds.
func readConsole(t *testing.T, r io.Reader, want string) {
	t.Helper()
	found := make(chan string, 1)
	go func() {
		var got strings.Builder
		buf := make([]byte, 256)
		for {
			n, err := r.Read(buf)
			got.Write(buf[:n])
			if strings.Contains(got.String(), want) || err != nil {
				found <- got.String()
				return
			}
		}
	}()
	select {
	case got := <-found:
		if !strings.Contains(got, want) {
			t.Fatalf("the console showed %q, not %q", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the console never showed %q", want)
	}
}

// within waits until ok holds, for a few seconds.
func within(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTheConsoleOfAMachineConnectedOverIPMIOpensOnItsInterface(t *testing.T) {
	f := interfaceFixture(t)
	i := newIPMI(t, guidOf(t, newHandle(), "IPMI"))
	m := f.connectIPMI(t, i)
	if _, err := f.machines.ConsoleOffered(t.Context(), m.ID); err == nil || !strings.Contains(err.Error(), "has not been read yet") {
		t.Errorf("before the full read: %v", err)
	}
	f.observe(t)
	m = f.ipmiMachine(t, i)
	if c := m.Management.Console; c == nil || c.Address != i.Address() || c.Note != "" {
		t.Fatalf("console: %+v", c)
	}
	k, err := f.machines.OpenConsole(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	within(t, "a console attached", i.Attached)
	i.Print("Shell> ")
	readConsole(t, k, "Shell> ")
	if _, err := k.Write([]byte("ver\r")); err != nil {
		t.Fatal(err)
	}
	within(t, "ver typed", func() bool { return i.Typed() == "ver\r" })

	// Someone else cannot open it meanwhile, outside Lanvoy either.
	other, err := ipmi.Dial(t.Context(), i.Address(), "admin", "secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.OpenConsole(t.Context()); err == nil {
		t.Error("a second console opened")
	}
	other.Close()
	_ = k.Close()
	within(t, "the console detached", func() bool { return !i.Attached() })
}

func TestAConsoleHeldOutsideLanvoyOrSwitchedOffDoesNotOpen(t *testing.T) {
	f := interfaceFixture(t)
	i := newIPMI(t, guidOf(t, newHandle(), "IPMI"))
	m := f.connectIPMI(t, i)
	f.observe(t)
	other, err := ipmi.Dial(t.Context(), i.Address(), "admin", "secret")
	if err != nil {
		t.Fatal(err)
	}
	held, err := other.OpenConsole(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.machines.OpenConsole(t.Context(), m.ID); err == nil || !strings.Contains(err.Error(), "someone outside Lanvoy holds PS-0001's console") {
		t.Errorf("held: %v", err)
	}
	_ = held.Close()

	i.SwitchConsoleOff()
	f.clock.Advance(HardwareInterval)
	f.observe(t)
	m = f.ipmiMachine(t, i)
	if c := m.Management.Console; c == nil || c.Note != "serial-over-LAN is off on the interface" {
		t.Fatalf("console: %+v", c)
	}
	if _, err := f.machines.OpenConsole(t.Context(), m.ID); err == nil || err.Error() != "PS-0001 has no console: serial-over-LAN is off on the interface" {
		t.Errorf("off: %v", err)
	}
}

func TestTheConsoleOfAMachineConnectedOverRedfishOpensOverIPMIWithTheSameAccount(t *testing.T) {
	f := interfaceFixture(t)
	uuid := newHandle()
	r := newInterface(t, uuid, "B51QN12")
	f.connectInterface(t, r)
	f.observe(t)
	m := f.interfaceMachine(t, r)
	if c := m.Management.Console; c == nil || c.Note != "the interface's serial console is not reached over IPMI" {
		t.Fatalf("a console over SSH alone: %+v", c)
	}

	// The interface also speaks IPMI, sharing its accounts, on a port of its
	// own here.
	i := newIPMI(t, guidOf(t, uuid, "IPMI"))
	password, _, _ := r.Password(AccountName)
	i.AddAccount(AccountName, password)
	i.ForbidConsole(AccountName)
	_, port, _ := strings.Cut(i.Address(), ":")
	n, _ := strconv.Atoi(port)
	r.Update(func(s *redfishtest.System) { s.SerialOverIPMI, s.IPMIPort = true, n })
	f.clock.Advance(HardwareInterval)
	f.observe(t)
	m = f.interfaceMachine(t, r)
	if c := m.Management.Console; c == nil || c.Address != i.Address() || c.Note != "" {
		t.Fatalf("console: %+v", c)
	}
	k, err := f.machines.OpenConsole(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = k.Close() }()
	if !i.ConsoleAllowed(AccountName) {
		t.Error("Lanvoy did not let its account use serial-over-LAN")
	}
	within(t, "a console attached", i.Attached)
	i.Print("login: ")
	readConsole(t, k, "login: ")
}
