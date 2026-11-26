package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestAPersonAddsTheirOwnKeyWithAFreshCodeAndAnAdminRemovesIt(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	ada, adaID := f.newPerson(t, "Ada Example", "ada", "engineer")
	public, _, _ := ed25519.GenerateKey(rand.Reader)
	key, _ := ssh.NewPublicKey(public)
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))) + " ada@laptop"

	add := func(code string) (reply, string) {
		b, _ := json.Marshal(NewKey{Key: line, Code: code})
		return ada.do(t, http.MethodPost, "/profile/keys", string(b))
	}
	if resp, body := add("000000"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a wrong code: %d %s, want 403", resp.StatusCode, body)
	}
	resp, body := add(ada.code())
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("preview: %d %s", resp.StatusCode, body)
	}
	p := decode[Preview](t, body)
	if len(p.ApprovalReasons) != 0 {
		t.Errorf("Ada's own key needs approval for %q", p.ApprovalReasons)
	}
	if resp, body := ada.do(t, http.MethodPost, fmt.Sprintf("/changes/%d/start", p.Change), ""); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start: %d %s", resp.StatusCode, body)
	}
	f.waitFor(t, p.Change, ReportStateSucceeded)
	_, body = ada.do(t, http.MethodGet, "/profile/keys", "")
	keys := decode[[]SSHKey](t, body)
	if len(keys) != 1 || keys[0].Comment != "ada@laptop" || keys[0].Fingerprint != ssh.FingerprintSHA256(key) {
		t.Fatalf("Ada's keys are %s", body)
	}
	if resp, _ := add(ada.code()); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("the same key again: %d, want 422", resp.StatusCode)
	}

	// The people list shows it; Grace removing it is an access change.
	_, body = f.do(t, http.MethodGet, "/people", "")
	people := decode[[]Account](t, body)
	i := slices.IndexFunc(people, func(a Account) bool { return a.Person == adaID })
	if i < 0 || len(people[i].Keys) != 1 {
		t.Errorf("the people are %s, want Ada with her key", body)
	}
	resp, body = f.do(t, http.MethodPost, fmt.Sprintf("/people/%d/keys/remove", adaID), fmt.Sprintf(`{"fingerprint": %q}`, keys[0].Fingerprint))
	if resp.StatusCode != http.StatusCreated || !slices.Contains(decode[Preview](t, body).ApprovalReasons, "it changes access") {
		t.Errorf("Grace removing Ada's key: %d %s, want an access change", resp.StatusCode, body)
	}
	if resp, _ := ada.do(t, http.MethodPost, fmt.Sprintf("/people/%d/keys/remove", adaID), fmt.Sprintf(`{"fingerprint": %q}`, keys[0].Fingerprint)); resp.StatusCode != http.StatusForbidden {
		t.Errorf("an engineer removing keys through the admins' way: %d, want 403", resp.StatusCode)
	}
}
