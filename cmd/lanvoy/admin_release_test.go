//go:build !dev

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestAReleaseBuildCreatesTheFirstAdminOnlyAtTheConsole(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	err := run(t.Context(), []string{"create-admin"}, noSettings, newTestTerminal("", &out))
	if err == nil || !strings.Contains(err.Error(), "console") {
		t.Errorf("returned %v, want a refusal that points to the console", err)
	}
}
