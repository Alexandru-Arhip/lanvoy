package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// newTestTerminal returns a terminal that reads input and writes to out.
func newTestTerminal(input string, out *bytes.Buffer) *terminal {
	t := &terminal{in: bufio.NewReader(strings.NewReader(input)), out: out, warn: out}
	t.readHidden = t.readLine
	return t
}

func noSettings(string) string { return "" }

func TestRunPrintsVersion(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	if err := run(t.Context(), []string{"version"}, noSettings, newTestTerminal("", &out)); err != nil {
		t.Fatalf("run(version) returned %v", err)
	}
	if got, want := out.String(), version+"\n"; got != want {
		t.Errorf("run(version) wrote %q, want %q", got, want)
	}
}

func TestRunRejectsOtherArguments(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"start"}, {"version", "extra"}} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
			var out bytes.Buffer
			if err := run(t.Context(), args, noSettings, newTestTerminal("", &out)); !errors.Is(err, errUsage) {
				t.Errorf("run(%q) returned %v, want the usage", args, err)
			}
			if out.Len() != 0 {
				t.Errorf("run(%q) wrote %q, want nothing", args, out.String())
			}
		})
	}
}

func TestCommandsNeedTheirSettings(t *testing.T) {
	t.Parallel()
	for command, variable := range map[string]string{
		"migrate":      migrationURLVariable,
		"create-admin": databaseURLVariable,
	} {
		t.Run(command, func(t *testing.T) {
			var out bytes.Buffer
			err := run(t.Context(), []string{command}, noSettings, newTestTerminal("", &out))
			if err == nil || !strings.Contains(err.Error(), variable) {
				t.Errorf("returned %v, want it to name %s", err, variable)
			}
		})
	}
}
