package main

import (
	"bufio"
	"os"
	"strings"
)

// settingsFile holds the Lanvoy machine's settings. The service reads it
// through systemd; the command line reads it too, for any setting its
// environment lacks, so both act on the same installation.
const settingsFile = "/etc/lanvoy/lanvoy.env"

// readSettings reads NAME=value lines, skipping blank lines and comments. A
// file that is missing, or that this user may not read, holds nothing.
func readSettings(path string) map[string]string {
	settings := map[string]string{}
	f, err := os.Open(path) //nolint:gosec // The path is a constant, or a test's own file.
	if err != nil {
		return settings
	}
	defer func() { _ = f.Close() }()
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		settings[strings.TrimSpace(name)] = value
	}
	return settings
}

// withSettings returns a getenv that falls back on settings.
func withSettings(getenv func(string) string, settings map[string]string) func(string) string {
	return func(name string) string {
		if value := getenv(name); value != "" {
			return value
		}
		return settings[name]
	}
}
