package api

import (
	"fmt"
	"net/http"
	"testing"
)

func TestARecoveryIsShownUntilDismissed(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	if _, body := f.do(t, http.MethodGet, "/session", ""); len(decode[Session](t, body).Notices) != 0 {
		t.Fatalf("the session before any recovery: %s, want no notices", body)
	}

	// A recovery at the console, as access.FinishRecovery records it.
	var recovery int64
	if err := f.db.Core.QueryRow(t.Context(),
		"INSERT INTO history.recoveries (person_id, kind) VALUES ($1, 'restored') RETURNING id", f.grace).Scan(&recovery); err != nil {
		t.Fatalf("record a recovery: %v", err)
	}
	if _, err := f.db.Core.Exec(t.Context(),
		"INSERT INTO accounts.recovery_notices (account_id, recovery_id) SELECT id, $1 FROM accounts.accounts", recovery); err != nil {
		t.Fatalf("add the notices: %v", err)
	}

	_, body := f.do(t, http.MethodGet, "/session", "")
	notices := decode[Session](t, body).Notices
	if len(notices) != 1 || notices[0].Id != recovery || notices[0].Kind != NoticeKindRestored || notices[0].Person.Name != "Grace Example" {
		t.Fatalf("the notices are %+v, want Grace's access restored", notices)
	}
	path := fmt.Sprintf("/session/notices/%d", recovery)
	if resp, body := f.do(t, http.MethodDelete, path, ""); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("dismiss: %d %s", resp.StatusCode, body)
	}
	if _, body := f.do(t, http.MethodGet, "/session", ""); len(decode[Session](t, body).Notices) != 0 {
		t.Errorf("the session after dismissing: %s, want no notices", body)
	}
	if resp, body := f.do(t, http.MethodDelete, path, ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("dismissing again: %d %s, want 404", resp.StatusCode, body)
	}
}
