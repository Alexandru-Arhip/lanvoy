package notes

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/history"
	"github.com/Alexandru-Arhip/lanvoy/internal/record/recordtest"
)

type world struct {
	s          *Service
	db         *recordtest.DB
	grace, ada int64
	lab1       int64
}

func newWorld(t *testing.T) *world {
	t.Helper()
	db := recordtest.New(t)
	ctx := t.Context()
	w := &world{s: New(db.Core), db: db}
	for name, id := range map[string]*int64{"Grace Example": &w.grace, "Ada Example": &w.ada} {
		if err := db.Superuser.QueryRow(ctx, "INSERT INTO accounts.people (name) VALUES ($1) RETURNING id", name).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Superuser.QueryRow(ctx, `INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, host_name,
		distribution, version, kernel, started_at, time_zone, virtualization, network)
		VALUES (gen_random_uuid(), '192.168.150.11', 'adopted', now(), now(), 'lab-1', 'debian', '13', '6.12', now(), 'Etc/UTC', 'kvm',
		'{"tool": "netplan", "interfaces": [], "routes": [], "neighbors": []}') RETURNING id`).Scan(&w.lab1); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *world) history(t *testing.T, f history.Filter) []string {
	t.Helper()
	f.Kinds = []string{history.NoteEdit}
	entries, err := history.List(t.Context(), w.db.Core, f)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Who()+": "+e.Summary)
	}
	slices.Reverse(out)
	return out
}

func TestANoteIsWrittenEditedAndKeptInTheHistory(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	thing := "machine:" + itoa(w.lab1)
	if n, err := w.s.Note(ctx, thing); err != nil || n.Version != 0 || n.Text != "" {
		t.Fatalf("before any note: %+v %v", n, err)
	}
	first, err := w.s.Save(ctx, Save{Thing: thing, Name: "lab-1", Text: "Runs the shop's web.  \r\nAsk Grace before restarting it.\n\n", Person: w.grace})
	if err != nil {
		t.Fatal(err)
	}
	if first.Text != "Runs the shop's web.\nAsk Grace before restarting it." || first.Version != 1 || first.EditedByName != "Grace Example" {
		t.Errorf("the first version: %+v", first)
	}
	// Saving the same text again saves nothing.
	if same, err := w.s.Save(ctx, Save{Thing: thing, Name: "lab-1", Text: first.Text + "\n", From: 1, Person: w.ada}); err != nil || same.Version != 1 {
		t.Errorf("the same text again: %+v %v", same, err)
	}
	second, err := w.s.Save(ctx, Save{Thing: thing, Name: "lab-1", Text: first.Text + "\nBacked up nightly.\nIts disk is on local.", From: 1, Person: w.ada})
	if err != nil || second.Version != 2 || second.EditedByName != "Ada Example" {
		t.Fatalf("the second version: %+v %v", second, err)
	}
	// Grace, still on version 1, is refused, and told who saved since.
	_, err = w.s.Save(ctx, Save{Thing: thing, Name: "lab-1", Text: "Something else.", From: 1, Person: w.grace})
	var stale StaleError
	if !errors.As(err, &stale) || stale.Current.Version != 2 || stale.Current.Text != second.Text ||
		err.Error() != "Ada Example saved this note since, as version 2" {
		t.Errorf("a save from version 1: %v", err)
	}
	// A note on lab-1's service shows in lab-1's history too.
	if _, err := w.s.Save(ctx, Save{Thing: "service:" + itoa(w.lab1) + ":nginx.service", Name: "nginx.service on lab-1",
		Text: "Serves the shop.", Person: w.grace}); err != nil {
		t.Fatal(err)
	}
	// Emptied, the note goes, and its next version counts on.
	if _, err := w.s.Save(ctx, Save{Thing: thing, Name: "lab-1", Text: "  \n", From: 2, Person: w.grace}); err != nil {
		t.Fatal(err)
	}
	noted, err := Noted(ctx, w.db.Core)
	if err != nil || noted[thing] || !noted["service:"+itoa(w.lab1)+":nginx.service"] {
		t.Errorf("the things with notes: %v %v", noted, err)
	}
	if third, err := w.s.Save(ctx, Save{Thing: thing, Name: "lab-1", Text: "Back.", From: 3, Person: w.ada}); err != nil || third.Version != 4 {
		t.Errorf("after emptying: %+v %v", third, err)
	}
	want := []string{
		"Grace Example: Wrote a note on lab-1: 2 lines",
		"Ada Example: Edited the note on lab-1: 4 lines, was 2",
		"Grace Example: Wrote a note on nginx.service on lab-1: 1 line",
		"Grace Example: Removed the note on lab-1",
		"Ada Example: Wrote a note on lab-1: 1 line",
	}
	if got := w.history(t, history.Filter{Thing: history.Thing{Kind: history.MachineThing, ID: w.lab1}}); !slices.Equal(got, want) {
		t.Errorf("lab-1's history:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Each entry opens its version, with the one before.
	entries, err := history.List(ctx, w.db.Core, history.Filter{Kinds: []string{history.NoteEdit}})
	if err != nil || len(entries) != 5 || entries[3].NoteVersion == 0 {
		t.Fatalf("the entries: %+v %v", entries, err)
	}
	v, err := w.s.Version(ctx, entries[3].NoteVersion)
	if err != nil || v.Version != 2 || v.Text != second.Text || v.Previous != first.Text || v.PersonName != "Ada Example" || v.ThingName != "lab-1" {
		t.Errorf("version 2: %+v %v", v, err)
	}
	if _, err := w.s.Version(ctx, 999); !errors.Is(err, ErrNoVersion) {
		t.Errorf("a version the history lacks: %v", err)
	}
	list, err := w.s.Notes(ctx)
	if err != nil || len(list) != 2 || list[0].Thing != thing {
		t.Errorf("the notes, latest first: %+v %v", list, err)
	}
}

func TestANoteThatLooksLikeItHoldsASecretNeedsConfirming(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	text := "Database: postgres://shop:Hunter2@db.lab/shop\nThe vault holds the rest." //nolint:gosec // A fake secret, which the warning must catch.
	_, err := w.s.Save(ctx, Save{Thing: Company, Name: "the company", Text: text, Person: w.grace})
	var secret SecretError
	if !errors.As(err, &secret) || len(secret.Findings) != 1 || secret.Findings[0] != (Finding{Line: 1, What: "a password in an address"}) {
		t.Fatalf("an unconfirmed save: %v", err)
	}
	if n, _ := w.s.Note(ctx, Company); n.Version != 0 {
		t.Errorf("an unconfirmed save saved version %d", n.Version)
	}
	if _, err := w.s.Save(ctx, Save{Thing: Company, Name: "the company", Text: text, Person: w.grace, Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	if got := w.history(t, history.Filter{}); !slices.Equal(got, []string{"Grace Example: Wrote a note on the company: 2 lines, saved past a warning of a secret"}) {
		t.Errorf("the history: %q", got)
	}
	if _, err := w.s.Save(ctx, Save{Thing: Company, Name: "the company", Text: strings.Repeat("x", MaxLength+1), From: 1, Person: w.grace}); !errors.As(err, new(InvalidError)) {
		t.Errorf("a note too long: %v", err)
	}
	if _, err := w.s.Save(ctx, Save{Thing: Company, Name: "the company", Text: "a\x00b", From: 1, Person: w.grace}); !errors.As(err, new(InvalidError)) {
		t.Errorf("a note with a control character: %v", err)
	}
}

func TestFindingsSpotSecretsAndLeaveTheRest(t *testing.T) {
	t.Parallel()
	for text, want := range map[string][]Finding{
		"-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----": {{1, "a private key"}},
		"-----BEGIN PGP PRIVATE KEY BLOCK-----": {{1, "a private key"}},
		"root password=Summer2026":              {{1, "a value given to “password”"}},
		"DB_PASSWORD: s3cret":                   {{1, "a value given to “password”"}},
		"Its API_KEY = abc123":                  {{1, "a value given to “api_key”"}},
		"    client-key-data: LS0tLS1CRUdJTi":   {{1, "a value given to “client-key-data”"}},
		"token: eyJhbGciOiJSUzI1NiIsImtpZCI6.eyJpc3MiOiJrdWJlcm5ldGVz.c2lnbmF0dXJlLXZhbHVl": {{1, "a value given to “token”"}, {1, "a JSON Web Token"}},
		"https://admin:hunter2@192.168.150.5:8006":                                          {{1, "a password in an address"}},
		"key AKIAIOSFODNN7EXAMPLE":                                                          {{1, "an AWS access key"}},
		"ghp_" + strings.Repeat("a1", 18):                                                   {{1, "a GitHub token"}},
		"xoxb-123456789012-abcdefghij":                                                      {{1, "a Slack token"}},
		"lanvoy@pve!backup=3f2b1c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d":                            {{1, "a Proxmox VE API token"}},
		"First line\nsecret = 42":                                                           {{2, "a value given to “secret”"}},
		// What notes hold without a secret.
		"Host key SHA256:UBO3SuidZmImCrpADZi0fPVviwSqZnL4gYeMDrPFu2A": nil,
		"UUID bfe4ca35-f41f-45f2-8107-4d58fe2dfa0b":                   nil,
		"The password is in the vault, under lab-1.":                  nil,
		"Ask for the token from Grace.":                               nil,
		"https://pve.lab:8006/#v1:0:18":                               nil,
		"Uses ssh://ada@lab-1":                                        nil,
	} {
		if got := Findings(text); !slices.Equal(got, want) {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
