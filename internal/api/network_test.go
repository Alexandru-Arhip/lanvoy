package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestNetworkChangesRefuseWhatTheyCannotTake(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	lab1 := f.adoptedMachine(t, "lab-1")
	for _, c := range []struct {
		name, path, body, want string
	}{
		{"no interface to set up", fmt.Sprintf("/machines/%d/network", lab1), `{"interfaces": []}`, "name at least one interface to set up"},
		{"no interface to remove", fmt.Sprintf("/machines/%d/network/remove", lab1), `{"names": []}`, "name at least one interface to remove"},
	} {
		resp, body := f.do(t, http.MethodPost, c.path, c.body)
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d %s, want 422 saying %q", c.name, resp.StatusCode, body, c.want)
		}
	}
	if resp, body := f.do(t, http.MethodPost, "/machines/999999/network", `{"interfaces": [{"kind": "bond", "name": "bond0"}]}`); resp.StatusCode != http.StatusNotFound {
		t.Errorf("setting up interfaces on an unknown machine: %d %s, want 404", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, "/machines/999999/network/remove", `{"names": ["bond0"]}`); resp.StatusCode != http.StatusNotFound {
		t.Errorf("removing interfaces of an unknown machine: %d %s, want 404", resp.StatusCode, body)
	}
}
