package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

func TestAFlagIsAcknowledgedWithANoteAndWithdrawn(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	ctx := t.Context()
	_ = f.server.Flags.Raise(ctx, "backups", flags.ActNow, "Lanvoy is not backed up: no backup destination is set.")
	_ = f.server.Flags.Raise(ctx, "warranty:7", flags.Attention, "The warranty of r1 ends in 20 days.")

	list := f.flags(t)
	if len(list) != 2 || list[0].Subject != "backups" || list[0].Kind != "backups" || list[0].Thing == nil ||
		list[0].Thing.Kind != FlagThingKindBackups || list[0].Thing.Name != "Lanvoy's backups" || list[0].Thing.Id != nil ||
		list[0].Acknowledgment != nil || list[1].Kind != "warranty" || list[1].Thing != nil {
		t.Fatalf("the flags are %+v", list)
	}

	for body, want := range map[string]int{
		`{"subject": "backups", "note": "  "}`:          http.StatusUnprocessableEntity,
		`{"subject": "gone", "note": "Being handled."}`: http.StatusNotFound,
	} {
		if resp, out := f.do(t, http.MethodPost, "/flags/acknowledgments", body); resp.StatusCode != want {
			t.Errorf("acknowledging %s: %d %s, want %d", body, resp.StatusCode, out, want)
		}
	}
	body, _ := json.Marshal(NewAcknowledgment{Subject: "backups", Note: "Storage is ordered, arrives Friday."})
	if resp, out := f.do(t, http.MethodPost, "/flags/acknowledgments", string(body)); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("acknowledge: %d %s", resp.StatusCode, out)
	}
	if resp, out := f.do(t, http.MethodPost, "/flags/acknowledgments", string(body)); resp.StatusCode != http.StatusConflict {
		t.Errorf("acknowledging twice: %d %s, want 409", resp.StatusCode, out)
	}
	a := f.flags(t)[0].Acknowledgment
	if a == nil || a.Person != f.grace || a.Name != "Grace Example" || a.Note != "Storage is ordered, arrives Friday." ||
		a.Level != AcknowledgmentLevelActNow || a.At.IsZero() {
		t.Errorf("the acknowledgment is %+v", a)
	}
	_, out := f.do(t, http.MethodGet, "/history", "")
	if !strings.Contains(out, `"kind":"flag acknowledged"`) || !strings.Contains(out, "Note: Storage is ordered, arrives Friday.") {
		t.Errorf("the history lacks the acknowledgment: %s", out)
	}

	// An engineer withdraws only their own; an admin withdraws anyone's.
	var alan int64
	if err := f.db.Superuser.QueryRow(ctx, "INSERT INTO accounts.people (name) VALUES ('Alan Example') RETURNING id").Scan(&alan); err != nil {
		t.Fatal(err)
	}
	engineer := contextWith(ctx, access.Session{PersonID: alan, Role: access.Engineer}, "127.0.0.1")
	if _, err := f.server.WithdrawAcknowledgment(engineer, WithdrawAcknowledgmentRequestObject{Params: WithdrawAcknowledgmentParams{Subject: "backups"}}); err == nil ||
		!strings.Contains(err.Error(), "only whoever acknowledged") {
		t.Errorf("an engineer withdrawing someone else's: %v, want a refusal", err)
	}
	path := "/flags/acknowledgments?subject=" + url.QueryEscape("backups")
	if resp, out := f.do(t, http.MethodDelete, path, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("withdraw: %d %s", resp.StatusCode, out)
	}
	if resp, out := f.do(t, http.MethodDelete, path, ""); resp.StatusCode != http.StatusConflict {
		t.Errorf("withdrawing twice: %d %s, want 409", resp.StatusCode, out)
	}
	if a := f.flags(t)[0].Acknowledgment; a != nil {
		t.Errorf("the withdrawn acknowledgment stays: %+v", a)
	}
}

func TestAFlagShowsWhatItIsOn(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	ctx := t.Context()
	var machine int64
	if err := f.db.Superuser.QueryRow(ctx, `
		INSERT INTO live.machines (system_uuid, address, state, connected_at, host_name, distribution, version, kernel, time_zone)
		VALUES (gen_random_uuid(), '192.168.150.11', 'adopted', now(), 'lab-1', 'debian', '13', '6.12', 'Etc/UTC') RETURNING id`).Scan(&machine); err != nil {
		t.Fatal(err)
	}
	_ = f.server.Flags.Raise(ctx, fmt.Sprintf("service:%d:ssh.service", machine), flags.ActNow, "ssh.service on lab-1 failed.")
	list := f.flags(t)
	if len(list) != 1 || list[0].Kind != "service" || list[0].Thing == nil || list[0].Thing.Kind != FlagThingKindMachine ||
		list[0].Thing.Id == nil || *list[0].Thing.Id != machine || list[0].Thing.Name != "lab-1" {
		t.Errorf("the flags are %+v", list)
	}
}
