package main

import (
	"bytes"
	"fmt"
	"testing"
)

func TestRunPrintsVersion(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"version"}, &out); err != nil {
		t.Fatalf("run(version) returned %v", err)
	}
	if got, want := out.String(), version+"\n"; got != want {
		t.Errorf("run(version) wrote %q, want %q", got, want)
	}
}

func TestRunRejectsOtherArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"start"}, {"version", "extra"}} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
			var out bytes.Buffer
			if err := run(args, &out); err == nil {
				t.Errorf("run(%q) succeeded, want an error", args)
			}
			if out.Len() != 0 {
				t.Errorf("run(%q) wrote %q, want nothing", args, out.String())
			}
		})
	}
}
