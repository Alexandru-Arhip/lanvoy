//go:build lab

// Package labtest holds what the lab tests share: Lanvoy's console, driven as
// a person would drive it; an admin who signs in over HTTPS; and the lab's
// machines in libvirt. See CONTRIBUTING.md.
package labtest

import (
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/recovery"
)

// Console is Lanvoy's console, read and typed into through a stream: a
// command run over SSH, or a machine's serial port.
type Console struct {
	t      *testing.T
	in     io.Writer
	enter  string // What the Enter key sends.
	end    func() error
	mu     sync.Mutex
	shown  strings.Builder
	offset int // Where the last wait ended.
}

// NewConsole reads what the console shows from out and types into in,
// pressing Enter as enter; end ends the session.
func NewConsole(t *testing.T, out io.Reader, in io.Writer, enter string, end func() error) *Console {
	c := &Console{t: t, in: in, enter: enter, end: end}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := out.Read(buf)
			c.mu.Lock()
			// A terminal ends its lines with a carriage return too.
			c.shown.WriteString(strings.ReplaceAll(string(buf[:n]), "\r", ""))
			c.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return c
}

// WaitFor waits up to a minute until the console shows text, and returns what
// it showed since the last wait.
func (c *Console) WaitFor(text string) string {
	c.t.Helper()
	return c.WaitForWithin(text, time.Minute)
}

// WaitForWithin waits up to limit until the console shows text, and returns
// what it showed since the last wait.
func (c *Console) WaitForWithin(text string, limit time.Duration) string {
	c.t.Helper()
	deadline := time.Now().Add(limit)
	for {
		all := c.Shown()
		if i := strings.Index(all[c.offset:], text); i >= 0 {
			seen := all[c.offset : c.offset+i+len(text)]
			c.offset += i + len(text)
			return seen
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("the console did not show %q within %s; it shows:\n%s", text, limit, hideKeys(all[c.offset:]))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Forget skips what the console showed so far: the next wait finds only what
// it shows from now on.
func (c *Console) Forget() {
	c.offset = len(c.Shown())
}

// Shown returns all the console showed.
func (c *Console) Shown() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.shown.String()
}

// TypeIn types lines, each followed by Enter.
func (c *Console) TypeIn(lines ...string) {
	c.t.Helper()
	for _, line := range lines {
		if _, err := io.WriteString(c.in, line+c.enter); err != nil {
			c.t.Fatalf("type into the console: %v", err)
		}
	}
}

// End ends the session.
func (c *Console) End() {
	c.t.Helper()
	if err := c.end(); err != nil {
		c.t.Errorf("the console session ended with %v", err)
	}
}

var (
	recoveryKeyShown = regexp.MustCompile(`AGE-SECRET-KEY-1\n(?:    [0-9A-Z ]+\n)+`)
	fingerprintLine  = regexp.MustCompile(`[0-9A-F]{2}(?::[0-9A-F]{2}){15}`)
	keyLine          = regexp.MustCompile(`(?m)^    [0-9A-Z]{4}( [0-9A-Z]{2,4}){3,}$`)
)

// hideKeys keeps recovery keys out of a test's failure messages.
func hideKeys(text string) string {
	return keyLine.ReplaceAllString(text, "    [a line of the recovery key]")
}

// SetUp sets the machine up at the console, with a as its first admin, and
// returns the recovery key and the certificate's fingerprint the console
// showed.
func (c *Console) SetUp(a *Admin) (string, string) {
	c.t.Helper()
	c.WaitForWithin("Choose 1, 2 or 3: ", 3*time.Minute)
	c.TypeIn("1")
	shown := c.WaitFor("Type the recovery key back, to show it was copied correctly: ")
	key := recovery.Normalize(recoveryKeyShown.FindString(shown))
	if key == "" {
		c.t.Fatalf("the console showed no recovery key:\n%s", hideKeys(shown))
	}
	c.TypeIn(key)
	c.WaitFor("2. The first admin")
	c.TypeIn("Grace Example", a.Username, a.Password, a.Password)
	a.Enroll(c)
	c.WaitFor("is its first admin.")
	shown = c.WaitFor("To recover access with the recovery key, press Enter.")
	return key, strings.Join(fingerprintLine.FindAllString(shown, -1), ":")
}

// SetAddress sets a fresh machine's address by hand at the console, before
// setup, and returns what the console showed of it.
func (c *Console) SetAddress(address, gateway string, dns ...string) string {
	c.t.Helper()
	c.WaitForWithin("Choose 1, 2 or 3: ", 3*time.Minute)
	c.TypeIn("3", address, gateway, strings.Join(dns, " "))
	return c.WaitForWithin(" now, and the certificate setup makes names it.", time.Minute)
}

// RestoreFromBackup restores a fresh machine from the latest backup in
// storage, trusting the storage's certificate by its fingerprint, with the
// recovery key.
func (c *Console) RestoreFromBackup(s *Storage, prefix, key string) {
	c.t.Helper()
	c.WaitForWithin("Choose 1, 2 or 3: ", 3*time.Minute)
	c.TypeIn("2", s.Endpoint, s.Bucket, prefix, s.AccessKey, s.SecretKey)
	c.WaitFor("Type yes to trust this certificate for the restore: ")
	c.TypeIn("yes")
	c.WaitFor("Choose a backup: ")
	c.TypeIn("1", key)
	c.WaitForWithin("This Lanvoy machine is restored", 3*time.Minute)
}

// Restore restores a's access with the recovery key, with a new password and
// authenticator.
func (c *Console) Restore(key string, a *Admin, password string) {
	c.t.Helper()
	c.WaitFor("press Enter.")
	c.TypeIn("", key, "1")
	shown := c.WaitFor("Choose an admin: ")
	choice := regexp.MustCompile(`(\d+)\. [^\n]* \(` + a.Username + `\)`).FindStringSubmatch(shown)
	if choice == nil {
		c.t.Fatalf("the console does not list %s:\n%s", a.Username, shown)
	}
	c.TypeIn(choice[1], password, password)
	a.Password = password
	a.Enroll(c)
	c.WaitFor("access is restored")
	c.WaitFor("press Enter.")
}

// CreateAdmin creates a, named name, as a new admin with the recovery key.
func (c *Console) CreateAdmin(key string, a *Admin, name string) {
	c.t.Helper()
	c.WaitFor("press Enter.")
	c.TypeIn("", key, "2", name, a.Username, a.Password, a.Password)
	a.Enroll(c)
	c.WaitFor("Admin " + a.Username + " is created")
	c.WaitFor("press Enter.")
}
