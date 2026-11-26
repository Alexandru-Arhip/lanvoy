package api

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
)

// newStorage returns S3-compatible storage in memory, over TLS, with a
// bucket named lanvoy, and its certificate in PEM.
func newStorage(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	backend := s3mem.New()
	if err := backend.CreateBucket("lanvoy"); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	server := httptest.NewTLSServer(gofakes3.New(backend).Server())
	t.Cleanup(server.Close)
	return server, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
}

func (f *fixture) flags(t *testing.T) []Flag {
	t.Helper()
	_, body := f.do(t, http.MethodGet, "/flags", "")
	return decode[[]Flag](t, body)
}

func TestAnAdminSetsWhereBackupsGoAndBacksUp(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	recovery, _ := age.GenerateX25519Identity()
	if _, err := f.db.Core.Exec(t.Context(),
		"INSERT INTO facts.recovery_key (recipient, data_key, created_at) VALUES ($1, '\\x00', now())", recovery.Recipient().String()); err != nil {
		t.Fatalf("save the recovery key: %v", err)
	}
	storage, authority := newStorage(t)

	if resp, body := f.do(t, http.MethodPost, "/backups", ""); resp.StatusCode != http.StatusConflict {
		t.Errorf("backing up without a destination: %d %s, want 409", resp.StatusCode, body)
	}
	bad, _ := json.Marshal(NewDestination{Endpoint: storage.URL, Bucket: "lanvoy", AccessKey: "lanvoy", SecretKey: "s"})
	if resp, body := f.do(t, http.MethodPost, "/backups/destination", string(bad)); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("storage whose certificate no trusted authority signed: %d %s, want 422", resp.StatusCode, body)
	}

	prefix := "lanvoy/"
	good, _ := json.Marshal(NewDestination{Endpoint: storage.URL, Bucket: "lanvoy", Prefix: &prefix, AccessKey: "lanvoy", SecretKey: "correct horse battery", Authority: &authority})
	resp, body := f.do(t, http.MethodPost, "/backups/destination", string(good))
	if resp.StatusCode != http.StatusCreated || strings.Contains(body, "correct horse battery") {
		t.Fatalf("preview: %d %s", resp.StatusCode, body)
	}
	p := decode[Preview](t, body)
	path := fmt.Sprintf("/changes/%d", p.Change)
	if resp, body := f.do(t, http.MethodPost, path+"/approval", fmt.Sprintf(`{"code": %q, "reason": "the company's storage"}`, f.code())); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("approve: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, path+"/start", ""); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start: %d %s", resp.StatusCode, body)
	}
	f.waitFor(t, p.Change, ReportStateSucceeded)
	if list := f.flags(t); len(list) != 1 || list[0].Message != "No backup has succeeded yet." {
		t.Errorf("the flags once a destination is set are %+v", list)
	}

	if resp, body := f.do(t, http.MethodPost, "/backups", ""); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("back up: %d %s", resp.StatusCode, body)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, body := f.do(t, http.MethodGet, "/backups", "")
		b := decode[Backups](t, body)
		if len(b.Backups) == 1 {
			if !b.Backups[0].Succeeded || b.Backups[0].StartedBy == nil || *b.Backups[0].StartedBy != "Grace Example" ||
				b.Destination == nil || b.Destination.Bucket != "lanvoy" || !b.Destination.HasAuthority {
				t.Errorf("the backups are %s", body)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no backup is listed after 5 seconds: %s", body)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The flag follows the backup's entry in the history, a moment later.
	for list := f.flags(t); len(list) != 0; list = f.flags(t) {
		if time.Now().After(deadline) {
			t.Fatalf("the flags after a backup that succeeded are %+v, want none", list)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestOnlyAnAdminSetsWhereBackupsGo(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	ctx := contextWith(t.Context(), access.Session{PersonID: f.grace, Role: access.Engineer}, "127.0.0.1")
	if _, err := f.server.PreviewBackupDestination(ctx, PreviewBackupDestinationRequestObject{Body: &NewDestination{}}); err == nil ||
		!strings.Contains(err.Error(), "only admins") {
		t.Errorf("an engineer's destination: %v, want a refusal", err)
	}
	if _, err := f.server.BackUp(ctx, BackUpRequestObject{}); err == nil || !strings.Contains(err.Error(), "only admins") {
		t.Errorf("an engineer's backup: %v, want a refusal", err)
	}
}
