package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestSettingsChangesRefuseWhatTheyCannotTake(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	lab1 := f.adoptedMachine(t, "lab-1")
	for _, c := range []struct {
		name, path, body, want string
	}{
		{"time servers that are neither names nor addresses", "/time-servers", fmt.Sprintf(`{"servers": ["a b"], "machines": [%d]}`, lab1), "neither a host name nor an IP address"},
		{"too many time servers", "/time-servers", fmt.Sprintf(`{"servers": ["1", "2", "3", "4", "5", "6", "7", "8", "9"], "machines": [%d]}`, lab1), "at most 8"},
		{"time servers on no machine", "/time-servers", `{"servers": ["ntp1"], "machines": []}`, "at least one machine"},
		{"the console of no machine", "/console", `{"on": true, "machines": []}`, "at least one machine"},
		{"DNS servers on no machine", "/resolvers", `{"on": true, "machines": []}`, "at least one machine"},
		{"a package name with a space", "/packages/install", fmt.Sprintf(`{"packages": ["a b"], "machines": [%d]}`, lab1), "not a package name"},
		{"no package", "/packages/remove", fmt.Sprintf(`{"packages": [], "machines": [%d]}`, lab1), "name at least one package"},
		{"packages on no machine", "/packages/install", `{"packages": ["htop"], "machines": []}`, "at least one machine"},
		{"updates on no machine", "/machine-updates", `{"machines": [], "securityOnly": true, "restart": false}`, "at least one machine"},
		{"a restart of no machine", "/restart", `{"machines": []}`, "at least one machine"},
	} {
		resp, body := f.do(t, http.MethodPost, c.path, c.body)
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d %s, want 422 saying %q", c.name, resp.StatusCode, body, c.want)
		}
	}
	if resp, body := f.do(t, http.MethodPost, "/machines/999999/name", `{"name": "web-1"}`); resp.StatusCode != http.StatusNotFound {
		t.Errorf("renaming an unknown machine: %d %s, want 404", resp.StatusCode, body)
	}
}
