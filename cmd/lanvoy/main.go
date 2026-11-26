// Command lanvoy runs the Lanvoy core.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/term"
)

// version is set at build time by the Makefile.
var version = "dev"

// Settings come from the environment.
const (
	// databaseURLVariable names the database URL of the core's own role.
	databaseURLVariable = "LANVOY_DATABASE_URL"

	// migrationURLVariable names the database URL that migrations use,
	// which must belong to a superuser.
	migrationURLVariable = "LANVOY_MIGRATION_DATABASE_URL"
)

const usage = `usage:
  lanvoy version        print the version
  lanvoy migrate        bring the database up to date (` + migrationURLVariable + `)
  lanvoy console        set the Lanvoy machine up, and recover access (` + databaseURLVariable + `)
  lanvoy create-admin   create the first admin, in development builds only (` + databaseURLVariable + `)
  lanvoy setup-helper   restore a fresh Lanvoy machine or set its address for its console, as root; systemd starts it
  lanvoy update-helper  check for updates and install them for Lanvoy, as root; systemd starts it
  lanvoy serve          serve Lanvoy over HTTPS (` + databaseURLVariable + `, ` + listenVariable + `; in
                        development builds, ` + certVariable + ` and ` + tlsKeyVariable + `)`

var errUsage = errors.New(usage)

// errStopped means a signal stopped the command while it waited for an
// answer, as when systemd restarts the console.
var errStopped = errors.New("stopped")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	t := newTerminal()
	t.stopped = ctx.Done()
	err := run(ctx, os.Args[1:], withSettings(os.Getenv, readSettings(settingsFile)), t)
	stop()
	switch {
	case errors.Is(err, errStopped):
		// Stopped while waiting for an answer: nothing was under way.
	case errors.Is(err, errUsage):
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	case err != nil:
		fmt.Fprintln(os.Stderr, "lanvoy:", err)
		os.Exit(1)
	}
}

// run carries out the command named in args, with settings from getenv.
func run(ctx context.Context, args []string, getenv func(string) string, t *terminal) error {
	if len(args) != 1 {
		return errUsage
	}
	switch args[0] {
	case "version":
		_, err := fmt.Fprintln(t.out, version)
		return err
	case "migrate":
		return migrateCommand(ctx, getenv, t)
	case "console":
		return consoleCommand(ctx, getenv, t)
	case "create-admin":
		return createAdminCommand(ctx, getenv, t)
	case "setup-helper":
		return setupHelperCommand(ctx, getenv, t)
	case "update-helper":
		return updateHelperCommand(ctx, getenv, t)
	case "serve":
		return serveCommand(ctx, getenv, t)
	}
	return errUsage
}

// terminal asks questions and shows answers.
type terminal struct {
	in   *bufio.Reader
	out  io.Writer
	warn io.Writer
	// readHidden reads a line without showing it as it is typed.
	readHidden func() (string, error)
	// stopped closes when a signal stops the command; a question waiting
	// for its answer then fails with errStopped.
	stopped <-chan struct{}
}

func newTerminal() *terminal {
	t := &terminal{in: bufio.NewReader(os.Stdin), out: os.Stdout, warn: os.Stderr}
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		t.readHidden = func() (string, error) {
			line, err := term.ReadPassword(fd)
			return string(line), err
		}
	} else {
		t.readHidden = t.readLineNow
	}
	return t
}

// show writes to the terminal. A terminal that cannot be written to fails
// the next question, which reports it.
func (t *terminal) show(format string, args ...any) {
	_, _ = fmt.Fprintf(t.out, format, args...)
}

// ask shows question and returns the line typed in answer.
func (t *terminal) ask(question string) (string, error) {
	t.show("%s: ", question)
	return t.readLine()
}

// askHidden is ask for an answer that must not show, such as a password.
func (t *terminal) askHidden(question string) (string, error) {
	t.show("%s: ", question)
	answer, err := t.wait(t.readHidden)
	t.show("\n")
	return answer, err
}

// readLine reads a line, unless the command is stopped first.
func (t *terminal) readLine() (string, error) {
	return t.wait(t.readLineNow)
}

// wait returns what read returns, or errStopped once the command is
// stopped: the read is left behind, since the process ends.
func (t *terminal) wait(read func() (string, error)) (string, error) {
	if t.stopped == nil {
		return read()
	}
	type answer struct {
		line string
		err  error
	}
	got := make(chan answer, 1)
	go func() {
		line, err := read()
		got <- answer{line, err}
	}()
	select {
	case a := <-got:
		return a.line, a.err
	case <-t.stopped:
		return "", errStopped
	}
}

func (t *terminal) readLineNow() (string, error) {
	line, err := t.in.ReadString('\n')
	if errors.Is(err, io.EOF) && line != "" {
		err = nil // The last line may lack its line break.
	}
	if err != nil {
		return "", fmt.Errorf("read the answer: %w", err)
	}
	return strings.TrimRight(line, "\r\n"), nil
}
