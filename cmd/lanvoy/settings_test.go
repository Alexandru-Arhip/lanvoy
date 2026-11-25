package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTheSettingsFileFillsWhatTheEnvironmentLacks(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "lanvoy.env")
	content := `# Lanvoy's settings.

LANVOY_LISTEN=:443
LANVOY_DATABASE_URL="postgres:///lanvoy?host=/run/postgresql"
LANVOY_TLS_CERT = '/etc/lanvoy/tls/cert.pem'
not a setting
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write the settings: %v", err)
	}
	environment := map[string]string{"LANVOY_LISTEN": "127.0.0.1:8443"}
	getenv := withSettings(func(name string) string { return environment[name] }, readSettings(path))

	for name, want := range map[string]string{
		"LANVOY_LISTEN":       "127.0.0.1:8443", // The environment wins.
		"LANVOY_DATABASE_URL": "postgres:///lanvoy?host=/run/postgresql",
		"LANVOY_TLS_CERT":     "/etc/lanvoy/tls/cert.pem",
		"LANVOY_TLS_KEY":      "",
	} {
		if got := getenv(name); got != want {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
}

func TestAMissingSettingsFileHoldsNothing(t *testing.T) {
	t.Parallel()
	if settings := readSettings(filepath.Join(t.TempDir(), "absent.env")); len(settings) != 0 {
		t.Errorf("a missing file gave %v, want nothing", settings)
	}
}
