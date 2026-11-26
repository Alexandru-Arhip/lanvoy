package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestALocalUserIsAskedForWithAStrongKeyOnMachines(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	if resp, body := f.do(t, http.MethodGet, "/local-users", ""); resp.StatusCode != http.StatusOK || strings.TrimSpace(body) != "[]" {
		t.Errorf("the local users before any: %d %s, want none", resp.StatusCode, body)
	}
	public, _, _ := ed25519.GenerateKey(rand.Reader)
	key, _ := ssh.NewPublicKey(public)
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))) + " backup@vault"
	for _, c := range []struct {
		name string
		body NewLocalUser
		want string
	}{
		{"no key", NewLocalUser{Name: "svc", Keys: []string{}, Machines: []int64{1}}, "at least one SSH key"},
		{"a weak key", NewLocalUser{Name: "svc", Keys: []string{"ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAAAgQC svc"}, Machines: []int64{1}}, "not an SSH public key"},
		{"no machine", NewLocalUser{Name: "svc", Keys: []string{line}, Machines: []int64{}}, "at least one machine"},
		{"Lanvoy's own name", NewLocalUser{Name: "lanvoy", Keys: []string{line}, Machines: []int64{1}}, "Lanvoy's own account"},
	} {
		b, _ := json.Marshal(c.body)
		resp, body := f.do(t, http.MethodPost, "/local-users", string(b))
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d %s, want 422 saying %q", c.name, resp.StatusCode, body, c.want)
		}
	}
	if resp, body := f.do(t, http.MethodPost, "/local-users", `{"name": "svc", "comment": "", "keys": [`+jsonString(line)+`], "machines": [999]}`); resp.StatusCode != http.StatusUnprocessableEntity && resp.StatusCode != http.StatusNotFound {
		t.Errorf("a machine that does not exist: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, "/local-users/svc/keys", `{"keys": [`+jsonString(line)+`], "machines": [999]}`); resp.StatusCode < 400 {
		t.Errorf("the keys of a user Lanvoy did not create: %d %s", resp.StatusCode, body)
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
