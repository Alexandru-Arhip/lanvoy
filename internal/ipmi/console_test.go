package ipmi_test

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/ipmi"
	"github.com/Alexandru-Arhip/lanvoy/internal/ipmi/ipmitest"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
)

// readUntil reads a console until what it read holds want, or fails after
// a few seconds.
func readUntil(t *testing.T, r io.Reader, want string) {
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

// eventually waits until ok holds, for a few seconds.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTheConsoleCarriesTheSerialPortBothWays(t *testing.T) {
	f := server(t)
	c, err := ipmi.Dial(t.Context(), f.Address(), "admin", "secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ConsoleState(t.Context()); err != nil {
		t.Fatalf("serial-over-LAN: %v", err)
	}
	k, err := c.OpenConsole(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "a console attached", f.Attached)
	f.Print("UEFI Interactive Shell v2.2\r\nShell> ")
	readUntil(t, k, "Shell> ")
	if _, err := k.Write([]byte("ver\r")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "ver typed", func() bool { return f.Typed() == "ver\r" })
	_ = k.Close()
	eventually(t, "the console detached", func() bool { return !f.Attached() })
	select {
	case <-k.Done():
	default:
		t.Error("a closed console is not done")
	}
}

func TestAConsoleStaysOpenWhileNothingPasses(t *testing.T) {
	f := ipmitest.NewEndingSilentSessions(t, "admin", "secret", time.Second)
	saved := ipmi.KeepAlive
	ipmi.KeepAlive = 200 * time.Millisecond
	t.Cleanup(func() { ipmi.KeepAlive = saved })
	c, err := ipmi.Dial(t.Context(), f.Address(), "admin", "secret")
	if err != nil {
		t.Fatal(err)
	}
	k, err := c.OpenConsole(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = k.Close() }()
	// The interface looks for silent sessions every 3 seconds, and allows
	// 3 more.
	time.Sleep(8 * time.Second)
	if _, err := k.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "typed after a silence", func() bool { return f.Typed() == "x" })
	if !f.Print("still here") {
		t.Fatal("the console detached during the silence")
	}
	readUntil(t, k, "still here")
}

func TestAConsoleAnotherSessionHoldsIsRefused(t *testing.T) {
	f := server(t)
	other, err := ipmi.Dial(t.Context(), f.Address(), "admin", "secret")
	if err != nil {
		t.Fatal(err)
	}
	held, err := other.OpenConsole(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	c := dial(t, f)
	if _, err := c.OpenConsole(t.Context()); !errors.Is(err, ipmi.ErrConsoleHeld) {
		t.Fatalf("got %v", err)
	}
}

func TestAConsoleSwitchedOffDoesNotOpen(t *testing.T) {
	f := server(t)
	f.SwitchConsoleOff()
	c := dial(t, f)
	if err := c.ConsoleState(t.Context()); !errors.Is(err, ipmi.ErrConsoleOff) {
		t.Errorf("state: %v", err)
	}
	if _, err := c.OpenConsole(t.Context()); !errors.Is(err, ipmi.ErrConsoleOff) {
		t.Errorf("open: %v", err)
	}
}

func TestLanvoysAccountMayUseTheConsoleAndIsLetAgainWhereItMayNot(t *testing.T) {
	f := server(t)
	admin := dial(t, f)
	ctx := t.Context()
	// An account by Lanvoy's name, which may not use serial-over-LAN, gets
	// Lanvoy's password, and serial-over-LAN.
	f.AddAccount("lanvoy", "an-old-password")
	f.ForbidConsole("lanvoy")
	password := management.NewPassword(ipmi.PasswordLength)
	if err := admin.SetAccount(ctx, "lanvoy", password); err != nil {
		t.Fatal(err)
	}
	if !f.ConsoleAllowed("lanvoy") {
		t.Fatal("Lanvoy's account may not use serial-over-LAN")
	}
	f.ForbidConsole("lanvoy")
	lanvoy, err := ipmi.Dial(ctx, f.Address(), "lanvoy", password)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lanvoy.OpenConsole(ctx); !errors.Is(err, ipmi.ErrConsoleNotAllowed) {
		t.Fatalf("got %v", err)
	}
	if err := lanvoy.AllowConsole(ctx, "lanvoy"); err != nil {
		t.Fatal(err)
	}
	lanvoy.Close()
	if !f.ConsoleAllowed("lanvoy") {
		t.Fatal("Lanvoy's account was not let use serial-over-LAN")
	}
	// The access applies from the next session on.
	again, err := ipmi.Dial(ctx, f.Address(), "lanvoy", password)
	if err != nil {
		t.Fatal(err)
	}
	k, err := again.OpenConsole(ctx)
	if err != nil {
		t.Fatalf("once allowed: %v", err)
	}
	_ = k.Close()
}
