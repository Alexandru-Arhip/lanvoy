package api

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Grace writes a note on a guest and Ada, an engineer, edits it; Grace's
// save from the older version is refused with Ada's; a note that looks like
// it holds a secret is saved only once confirmed; the history keeps each
// version, which opens with the one before.
func TestANoteIsWrittenAndEditedThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	_, _, guest := f.addCluster(t)
	ada, _ := f.newPerson(t, "Ada Example", "ada", "engineer")
	path := "/note?thing=" + url.QueryEscape(fmt.Sprintf("machine:%d", guest))

	resp, body := f.do(t, http.MethodGet, path, "")
	if n := decode[Note](t, body); resp.StatusCode != http.StatusOK || n.Version != 0 || n.Text != "" || n.Name != "db" || n.EditedBy != nil {
		t.Fatalf("before any note: %d %s", resp.StatusCode, body)
	}
	resp, body = f.do(t, http.MethodPut, path, `{"text": "Holds the shop's orders.\n- backed up nightly", "from": 0}`)
	if n := decode[Note](t, body); resp.StatusCode != http.StatusOK || n.Version != 1 || value(n.EditedBy) != "Grace Example" {
		t.Fatalf("Grace's note: %d %s", resp.StatusCode, body)
	}
	resp, body = ada.do(t, http.MethodPut, path, `{"text": "Holds the shop's orders.\n- backed up nightly\n- restored monthly", "from": 1}`)
	if n := decode[Note](t, body); resp.StatusCode != http.StatusOK || n.Version != 2 || value(n.EditedBy) != "Ada Example" {
		t.Fatalf("Ada's edit: %d %s", resp.StatusCode, body)
	}
	resp, body = f.do(t, http.MethodPut, path, `{"text": "Something else", "from": 1}`)
	if c := decode[NoteConflict](t, body); resp.StatusCode != http.StatusConflict || c.Current.Version != 2 ||
		!strings.HasSuffix(c.Current.Text, "restored monthly") || c.Message != "Ada Example saved this note since, as version 2" {
		t.Errorf("a save from version 1: %d %s", resp.StatusCode, body)
	}
	secret := `{"text": "Holds the shop's orders.\nroot password: Summer2026", "from": 2}` //nolint:gosec // A fake secret, which the warning must catch.
	resp, body = f.do(t, http.MethodPut, path, secret)
	if s := decode[NoteSecrets](t, body); resp.StatusCode != http.StatusUnprocessableEntity || len(s.Findings) != 1 ||
		s.Findings[0].Line != 2 || s.Findings[0].What != "a value given to “password”" {
		t.Errorf("a secret: %d %s", resp.StatusCode, body)
	}
	resp, body = f.do(t, http.MethodPut, path, strings.Replace(secret, `"from": 2}`, `"from": 2, "confirmed": true}`, 1))
	if resp.StatusCode != http.StatusOK || decode[Note](t, body).Version != 3 {
		t.Errorf("a secret, confirmed: %d %s", resp.StatusCode, body)
	}

	_, body = f.do(t, http.MethodGet, fmt.Sprintf("/history?thing=machine%%3A%d&kind=note+edit", guest), "")
	entries := decode[[]Entry](t, body)
	if len(entries) != 3 || entries[0].Summary != "Edited the note on db: 2 lines, was 3, saved past a warning of a secret" ||
		entries[1].Who != "Ada Example" || entries[2].Summary != "Wrote a note on db: 2 lines" || entries[1].NoteVersion == nil {
		t.Fatalf("the history: %s", body)
	}
	resp, body = f.do(t, http.MethodGet, fmt.Sprintf("/note-versions/%d", *entries[1].NoteVersion), "")
	if v := decode[NoteVersion](t, body); resp.StatusCode != http.StatusOK || v.Version != 2 || v.Who != "Ada Example" ||
		v.Previous != "Holds the shop's orders.\n- backed up nightly" || v.ThingName != "db" || v.Warned {
		t.Errorf("version 2: %d %s", resp.StatusCode, body)
	}

	// Saved again without the secret, the version that held it is redacted;
	// the current one is refused, and a redacted one too.
	resp, body = f.do(t, http.MethodPut, path, `{"text": "Holds the shop's orders.\nIts password is in the vault.", "from": 3}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("saved without the secret: %d %s", resp.StatusCode, body)
	}
	_, body = f.do(t, http.MethodGet, fmt.Sprintf("/history?thing=machine%%3A%d&kind=note+edit", guest), "")
	entries = decode[[]Entry](t, body)
	current, held := *entries[0].NoteVersion, *entries[1].NoteVersion
	if resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/note-versions/%d/redact", current), ""); resp.StatusCode != http.StatusConflict ||
		!strings.Contains(body, "save the note without the secret first") {
		t.Errorf("redacting the current version: %d %s", resp.StatusCode, body)
	}
	f.runChange(t, fmt.Sprintf("/note-versions/%d/redact", held), "")
	resp, body = f.do(t, http.MethodGet, fmt.Sprintf("/note-versions/%d", held), "")
	if v := decode[NoteVersion](t, body); resp.StatusCode != http.StatusOK || v.Text != "" || v.RedactedBy == nil || v.Current ||
		v.Version != 3 || v.Who != "Grace Example" || !v.Warned || strings.Contains(body, "Summer2026") {
		t.Errorf("the redacted version: %d %s", resp.StatusCode, body)
	}
	resp, body = f.do(t, http.MethodGet, fmt.Sprintf("/note-versions/%d", current), "")
	if v := decode[NoteVersion](t, body); !v.Current || v.PreviousRedactedBy == nil || v.Previous != "" {
		t.Errorf("the version after it: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/note-versions/%d/redact", held), ""); resp.StatusCode != http.StatusConflict {
		t.Errorf("redacting it again: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, "/note-versions/999/redact", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("redacting a version the history lacks: %d %s", resp.StatusCode, body)
	}

	// The company's note, and the notes listed with their things.
	if resp, body := f.do(t, http.MethodPut, "/note?thing=company", `{"text": "Escalate to Grace.", "from": 0}`); resp.StatusCode != http.StatusOK {
		t.Fatalf("the company's note: %d %s", resp.StatusCode, body)
	}
	_, body = f.do(t, http.MethodGet, "/notes", "")
	list := decode[[]NoteListing](t, body)
	if len(list) != 2 || list[0].Name != "the company" || list[1].Name != "db" || list[1].Kind != "virtual machine" || list[1].Level != ThingLevelOk {
		t.Errorf("the notes: %s", body)
	}

	for thing, want := range map[string]int{"machine:999": http.StatusNotFound, "nonsense": http.StatusBadRequest, "company:1": http.StatusBadRequest} {
		if resp, body := f.do(t, http.MethodPut, "/note?thing="+url.QueryEscape(thing), `{"text": "x", "from": 0}`); resp.StatusCode != want {
			t.Errorf("a note on %s: %d %s, want %d", thing, resp.StatusCode, body, want)
		}
	}
	if resp, body := f.do(t, http.MethodPut, path, fmt.Sprintf(`{"text": %q, "from": 3}`, strings.Repeat("x", 20001))); resp.StatusCode != http.StatusBadRequest ||
		!strings.Contains(body, "more than the 20000 a note holds") {
		t.Errorf("a note too long: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodGet, "/note-versions/999", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a version the history lacks: %d %s", resp.StatusCode, body)
	}
}
