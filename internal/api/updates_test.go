package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
)

func TestAnAdminSetsTheUpdateWindow(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	_, body := f.do(t, http.MethodGet, "/updates", "")
	u := decode[Updates](t, body)
	if u.Window.StartHour != 3 || len(u.Window.Days) != 7 || u.Updating || len(u.Updates) != 0 {
		t.Fatalf("the updates are %s, want the window daily at 03:00 and nothing yet", body)
	}

	if resp, body := f.do(t, http.MethodPost, "/updates/window", `{"days": [], "startHour": 3}`); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("a window that never opens: %d %s, want 422", resp.StatusCode, body)
	}
	resp, body := f.do(t, http.MethodPost, "/updates/window", `{"days": ["saturday", "sunday"], "startHour": 22}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("preview: %d %s", resp.StatusCode, body)
	}
	p := decode[Preview](t, body)
	if len(p.ApprovalReasons) != 0 || !strings.Contains(p.Steps[0].Name, "Saturday, Sunday, from 22:00 to 00:00 UTC") {
		t.Errorf("the preview is %s, want a plain change to the weekend at 22:00", body)
	}
	if resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/changes/%d/start", p.Change), ""); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start: %d %s", resp.StatusCode, body)
	}
	f.waitFor(t, p.Change, ReportStateSucceeded)
	_, body = f.do(t, http.MethodGet, "/updates", "")
	if w := decode[Updates](t, body).Window; w.StartHour != 22 || !slices.Equal(w.Days, []UpdateWindowDays{Saturday, Sunday}) {
		t.Errorf("the window is %+v, want the weekend at 22:00", w)
	}

	// Without the helper there is nothing to check with.
	if resp, body := f.do(t, http.MethodPost, "/updates/check", ""); resp.StatusCode != http.StatusConflict || !strings.Contains(body, "update helper") {
		t.Errorf("checking without the helper: %d %s, want 409 naming it", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, "/updates/apply", `{"version": ""}`); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("applying no version: %d %s, want 400", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, "/updates/apply", `{"version": "0.2.0"}`); resp.StatusCode != http.StatusConflict || !strings.Contains(body, "update helper") {
		t.Errorf("applying without the helper: %d %s, want 409 naming it", resp.StatusCode, body)
	}
}

func TestOnlyAnAdminSetsTheWindowOrChecks(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	ctx := contextWith(t.Context(), access.Session{PersonID: f.grace, Role: access.Engineer}, "127.0.0.1")
	if _, err := f.server.PreviewUpdateWindow(ctx, PreviewUpdateWindowRequestObject{Body: &UpdateWindow{Days: []UpdateWindowDays{Monday}}}); err == nil ||
		!strings.Contains(err.Error(), "only admins") {
		t.Errorf("an engineer's window: %v, want a refusal", err)
	}
	if _, err := f.server.CheckUpdates(ctx, CheckUpdatesRequestObject{}); err == nil || !strings.Contains(err.Error(), "only admins") {
		t.Errorf("an engineer's check: %v, want a refusal", err)
	}
	if _, err := f.server.ApplyUpdate(ctx, ApplyUpdateRequestObject{Body: &ApplyUpdate{Version: "0.2.0"}}); err == nil || !strings.Contains(err.Error(), "only admins") {
		t.Errorf("an engineer's apply: %v, want a refusal", err)
	}
}
