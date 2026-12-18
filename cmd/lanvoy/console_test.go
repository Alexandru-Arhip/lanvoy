package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/certificate"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/recovery"
	"github.com/Alexandru-Arhip/lanvoy/internal/secrets"
)

// screen is the console as a person sees it, typed into as they would.
type screen struct {
	t      *testing.T
	in     *io.PipeWriter
	mu     sync.Mutex
	shown  strings.Builder
	offset int // Where the last wait ended.
	done   chan error
	stop   func() // Stops the console as systemd does.
}

// consoleTime is what the console's clock reads in tests, set over the
// network; the codes follow the real time.
var consoleTime = time.Date(2026, 12, 18, 19, 42, 7, 0, time.UTC)

// newScreen runs a console for a machine with dir as its state folder.
func newScreen(t *testing.T, db *recordtest.DB, dataKey []byte, dir string) *screen {
	t.Helper()
	box, err := secrets.New(dataKey)
	if err != nil {
		t.Fatalf("new box: %v", err)
	}
	inReader, inWriter := io.Pipe()
	outReader, outWriter := io.Pipe()
	ctx, stop := context.WithCancel(t.Context())
	term := &terminal{in: bufio.NewReader(inReader), out: outWriter, warn: io.Discard, stopped: ctx.Done()}
	term.readHidden = term.readLineNow
	c := &console{
		t:        term,
		pool:     db.Core,
		access:   access.New(db.Core, box),
		dataKey:  dataKey,
		listen:   ":443",
		stateDir: dir,
		clock:    func() (time.Time, bool) { return consoleTime, true },

		restoreDir:  filepath.Join(dir, "restore"),
		setupSocket: filepath.Join(dir, "setup.sock"),
		interfaces:  func() ([]net.Interface, error) { return testInterfaces, nil },
	}
	s := &screen{t: t, in: inWriter, done: make(chan error, 1), stop: stop}
	go func() {
		s.done <- c.run(ctx)
		_ = outWriter.Close()
	}()
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := outReader.Read(buf)
			s.mu.Lock()
			s.shown.Write(buf[:n])
			s.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { _ = inWriter.Close() })
	return s
}

// waitFor waits until the console shows text, and returns what it showed
// since the last wait.
func (s *screen) waitFor(text string) string {
	s.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.mu.Lock()
		all := s.shown.String()
		s.mu.Unlock()
		if i := strings.Index(all[s.offset:], text); i >= 0 {
			seen := all[s.offset : s.offset+i+len(text)]
			s.offset += i + len(text)
			return seen
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("the console did not show %q; it shows:\n%s", text, all[s.offset:])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// typeIn types lines, each followed by Enter.
func (s *screen) typeIn(lines ...string) {
	s.t.Helper()
	for _, line := range lines {
		if _, err := io.WriteString(s.in, line+"\n"); err != nil {
			s.t.Fatalf("type %q: %v", line, err)
		}
	}
}

// close ends the console, as when its terminal closes.
func (s *screen) close() {
	s.t.Helper()
	_ = s.in.Close()
	if err := <-s.done; err != nil {
		s.t.Errorf("the console ended with %v", err)
	}
}

// enrollFromScreen answers the authenticator's question with a code for the
// secret the console showed.
func (s *screen) enrollFromScreen() {
	s.t.Helper()
	shown := s.waitFor("Code from the app: ")
	link := regexp.MustCompile(`otpauth://\S+`).FindString(shown)
	s.typeIn(totpCodeFromLink(s.t, link))
}

func newDataKey() []byte {
	key := make([]byte, secrets.KeySize)
	_, _ = rand.Read(key)
	return key
}

func TestTheConsoleSetsTheMachineUp(t *testing.T) {
	t.Parallel()
	db, key, dir := recordtest.New(t), newDataKey(), t.TempDir()
	s := newScreen(t, db, key, dir)

	s.waitFor("This Lanvoy machine is not set up.")
	s.waitFor("- booting from the internal disk alone, every other medium turned off;")
	s.waitFor("Choose 1, 2 or 3: ")
	s.typeIn("1")
	shown := s.waitFor("Type the recovery key back, to show it was copied correctly: ")
	secret := regexp.MustCompile(`AGE-SECRET-KEY-1\n(?:    [0-9A-Z ]+\n)+`).FindString(shown)
	if secret == "" {
		t.Fatalf("the console showed no recovery key:\n%s", shown)
	}
	s.typeIn("AGE-SECRET-KEY-1WRONG")
	s.waitFor("That differs from the recovery key")
	s.typeIn(strings.ReplaceAll(secret, "\n", " "))
	s.waitFor(clearScreen + "2. The first admin")
	s.typeIn("Grace Example", "grace", "correct horse battery", "correct horse battery")
	s.enrollFromScreen()
	s.waitFor("This Lanvoy machine is set up, and grace is its first admin.")
	shown = s.waitFor("To recover access with the recovery key, press Enter.")
	s.close()

	if _, err := os.Stat(filepath.Join(dir, setUpFile)); err != nil {
		t.Errorf("the machine is not marked as set up: %v", err)
	}
	served, err := certificate.Served(t.Context(), db.Core)
	if err != nil {
		t.Fatalf("read the certificate: %v", err)
	}
	fp := served.Fingerprint
	if !strings.Contains(shown, fp[:47]) || !strings.Contains(shown, fp[48:]) || !strings.Contains(shown, "https://") {
		t.Errorf("the console shows no address or not the certificate's fingerprint %s:\n%s", fp, shown)
	}
	if _, err := recovery.Check(t.Context(), db.Core, key, secret); err != nil {
		t.Errorf("the recovery key shown does not check: %v", err)
	}
}

func TestAWrongCodeAtSetupAsksForTheCodeAgain(t *testing.T) {
	t.Parallel()
	db, key, dir := recordtest.New(t), newDataKey(), t.TempDir()
	s := newScreen(t, db, key, dir)

	s.waitFor("Choose 1, 2 or 3: ")
	s.typeIn("1")
	shown := s.waitFor("Type the recovery key back, to show it was copied correctly: ")
	secret := regexp.MustCompile(`AGE-SECRET-KEY-1\n(?:    [0-9A-Z ]+\n)+`).FindString(shown)
	s.typeIn(strings.ReplaceAll(secret, "\n", " "))
	s.waitFor(clearScreen + "2. The first admin")
	s.typeIn("Grace Example", "grace", "correct horse battery", "correct horse battery")
	shown = s.waitFor("Code from the app: ")
	link := regexp.MustCompile(`otpauth://\S+`).FindString(shown)
	if !strings.Contains(shown, "Codes follow the time. This machine's clock reads 2026-12-18 19:42:07 UTC, set over the network.") {
		t.Errorf("setup does not show the machine's clock:\n%s", shown)
	}
	// More wrong codes than setup once took: each asks for the code again,
	// pointing at both clocks.
	for range 4 {
		s.typeIn(wrongCodeFromLink(t, link))
		s.waitFor("That code is wrong. The app's device and this machine must agree on the time; " +
			"this machine's clock reads 2026-12-18 19:42:07 UTC, set over the network. Check both clocks, then try again.")
		s.waitFor("Code from the app: ")
	}
	s.typeIn(totpCodeFromLink(t, link))
	shown = s.waitFor("This Lanvoy machine is set up, and grace is its first admin.")
	s.close()

	if strings.Contains(shown, "AGE-SECRET-KEY-1") {
		t.Errorf("setup showed a new recovery key:\n%s", shown)
	}
	if _, err := recovery.Check(t.Context(), db.Core, key, secret); err != nil {
		t.Errorf("the recovery key shown first does not check: %v", err)
	}
}

func TestTheClockSaysHowItWasSet(t *testing.T) {
	t.Parallel()
	local := time.FixedZone("EET", 2*60*60)
	for want, overNetwork := range map[string]bool{
		"2026-12-18 19:42:07 UTC, set over the network":     true,
		"2026-12-18 19:42:07 UTC, not set over the network": false,
	} {
		if got := clockText(consoleTime.In(local), overNetwork); got != want {
			t.Errorf("%q, not %q", got, want)
		}
	}
}

func TestACodeTypedAsTheAppShowsItIsTaken(t *testing.T) {
	t.Parallel()
	db, key, dir := recordtest.New(t), newDataKey(), t.TempDir()
	s := newScreen(t, db, key, dir)

	s.waitFor("Choose 1, 2 or 3: ")
	s.typeIn("1")
	shown := s.waitFor("Type the recovery key back, to show it was copied correctly: ")
	secret := regexp.MustCompile(`AGE-SECRET-KEY-1\n(?:    [0-9A-Z ]+\n)+`).FindString(shown)
	s.typeIn(strings.ReplaceAll(secret, "\n", " "))
	s.waitFor(clearScreen + "2. The first admin")
	s.typeIn("Grace Example", "grace", "correct horse battery", "correct horse battery")
	link := regexp.MustCompile(`otpauth://\S+`).FindString(s.waitFor("Code from the app: "))
	code := totpCodeFromLink(t, link)
	// "123 456", as authenticator apps show a code, with a space after it.
	s.typeIn(code[:3] + " " + code[3:] + " ")
	s.waitFor("This Lanvoy machine is set up, and grace is its first admin.")
	s.close()
}

func TestTheConsoleEndsAtOnceWhenStopped(t *testing.T) {
	t.Parallel()
	db, key, dir := recordtest.New(t), newDataKey(), t.TempDir()
	s := newScreen(t, db, key, dir)
	s.waitFor("Choose 1, 2 or 3")
	// systemd stops the console while it waits, as when Lanvoy is updated.
	s.stop()
	select {
	case err := <-s.done:
		if err != nil {
			t.Errorf("the console stopped with %v, want nothing", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("the console still waits for an answer after it was stopped")
	}
}

func TestASetupCutShortSavesNothing(t *testing.T) {
	t.Parallel()
	db, key, dir := recordtest.New(t), newDataKey(), t.TempDir()
	s := newScreen(t, db, key, dir)
	s.waitFor("Choose 1, 2 or 3: ")
	s.typeIn("1")
	shown := s.waitFor("Type the recovery key back, to show it was copied correctly: ")
	secret := regexp.MustCompile(`AGE-SECRET-KEY-1\n(?:    [0-9A-Z ]+\n)+`).FindString(shown)
	s.typeIn(strings.ReplaceAll(secret, "\n", " "), "Grace Example", "grace", "correct horse battery", "correct horse batterz")
	s.waitFor("That stopped: the two passwords differ. Nothing was saved; start again.")
	// Setup starts again, with a new recovery key.
	s.waitFor("Choose 1, 2 or 3: ")
	s.typeIn("1")
	again := s.waitFor("Type the recovery key back")
	if strings.Contains(again, recovery.Normalize(secret)[16:28]) {
		t.Error("setup started again with the same recovery key")
	}
	s.close()
	if _, err := os.Stat(filepath.Join(dir, setUpFile)); err == nil {
		t.Error("a setup cut short marked the machine as set up")
	}
	var n int
	_ = db.Superuser.QueryRow(t.Context(), "SELECT count(*) FROM facts.recovery_key").Scan(&n)
	if n != 0 {
		t.Errorf("a setup cut short saved %d recovery keys", n)
	}
}

// setUpMachine sets a machine up as the console does, and returns the
// recovery key.
func setUpMachine(t *testing.T, db *recordtest.DB, dataKey []byte) string {
	t.Helper()
	box, _ := secrets.New(dataKey)
	svc := access.New(db.Core, box)
	key, err := recovery.NewKey(dataKey)
	if err != nil {
		t.Fatalf("new recovery key: %v", err)
	}
	admin, err := svc.StartFirstAdmin(t.Context(), "Grace Example", "grace", "correct horse battery")
	if err != nil {
		t.Fatalf("start the first admin: %v", err)
	}
	cert, err := certificate.Generate([]string{"lab-2"}, time.Now())
	if err != nil {
		t.Fatalf("make the certificate: %v", err)
	}
	if err := svc.FinishSetup(t.Context(), admin, totpCodeFromLink(t, admin.AuthenticatorURI()), key, cert); err != nil {
		t.Fatalf("finish setup: %v", err)
	}
	return key.Secret()
}

func TestTheConsoleRecoversAccessWithTheRecoveryKey(t *testing.T) {
	t.Parallel()
	db, key, dir := recordtest.New(t), newDataKey(), t.TempDir()
	secret := setUpMachine(t, db, key)
	s := newScreen(t, db, key, dir)

	// Another key is refused.
	other, _ := recovery.NewKey(key)
	s.waitFor("press Enter.")
	s.typeIn("", other.Secret())
	s.waitFor("That stopped: that is not this Lanvoy machine's recovery key.")

	// Grace's access, restored.
	s.waitFor("press Enter.")
	s.typeIn("", strings.ToLower(secret), "1")
	s.waitFor("1. Grace Example (grace)")
	s.typeIn("1", "staple battery horse correct", "staple battery horse correct")
	s.enrollFromScreen()
	s.waitFor("Grace Example's access is restored")

	// A new admin, Ada.
	s.waitFor("press Enter.")
	s.typeIn("", secret, "2", "Ada Example", "ada", "staple battery horse correct", "staple battery horse correct")
	s.enrollFromScreen()
	s.waitFor("Admin ada is created")
	s.waitFor("press Enter.")
	s.close()

	rows, err := db.Superuser.Query(t.Context(), "SELECT kind FROM history.recoveries ORDER BY id")
	if err != nil {
		t.Fatalf("read the recoveries: %v", err)
	}
	defer rows.Close()
	var kinds []string
	for rows.Next() {
		var kind string
		_ = rows.Scan(&kind)
		kinds = append(kinds, kind)
	}
	if strings.Join(kinds, " ") != "restored created" {
		t.Errorf("the recoveries are %q, want Grace restored, then Ada created", kinds)
	}
}
