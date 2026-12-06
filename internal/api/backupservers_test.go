package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/pbs"
)

// addBackupServer records lab-metal as a backup server attached to the
// cluster, with a datastore for it and one of its own, as connecting,
// attaching and reading it would; the key's printable copy is Grace's, and
// waits to be opened. It returns the machine and the key.
func (f *fixture) addBackupServer(t *testing.T, cluster int64) (int64, pbs.Key) {
	t.Helper()
	ctx := t.Context()
	var server, attachment int64
	if err := f.db.Superuser.QueryRow(ctx, `
		INSERT INTO live.machines (system_uuid, address, state, connected_at, read_at, host_name, distribution, version, kernel, started_at, time_zone,
		                           products)
		VALUES (gen_random_uuid(), '192.168.150.13', 'built', now(), now(), 'lab-metal', 'debian', '13', '6.17', now(), 'Etc/UTC',
		        '[{"name": "Proxmox Backup Server", "version": "4.2.15-1"}]')
		RETURNING id`).Scan(&server); err != nil {
		t.Fatalf("add the machine: %v", err)
	}
	if _, err := f.db.Superuser.Exec(ctx, `
		INSERT INTO live.backup_servers (machine_id, fingerprint, token_id, connected_at, read_at, status)
		VALUES ($1, 'aa:bb', 'lanvoy@pam!lanvoy', now(), now(),
		        '{"datastores": [{"name": "archive", "path": "/mnt/datastore/archive", "total": 200, "used": 50, "available": 150},
		                         {"name": "lab-pve", "path": "/mnt/datastore/lab-pve", "total": 100, "used": 10, "available": 90}]}')`,
		server); err != nil {
		t.Fatalf("add the backup server: %v", err)
	}
	key, err := pbs.NewKey(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Superuser.QueryRow(ctx, `
		INSERT INTO live.backup_attachments (server_id, cluster_id, datastore, storage, encryption_key, key_fingerprint, key_created_at, key_for, attached_at)
		VALUES ($1, $2, 'lab-pve', 'lab-metal', '\x', $3, $4, $5, now()) RETURNING id`,
		server, cluster, key.Fingerprint, key.Created, f.grace).Scan(&attachment); err != nil {
		t.Fatalf("add the attachment: %v", err)
	}
	if _, err := f.db.Superuser.Exec(ctx, "UPDATE live.backup_attachments SET encryption_key = $2 WHERE id = $1",
		attachment, f.box.Seal(key.JSON, fmt.Sprintf("the key that encrypts backups, attachment %d", attachment))); err != nil {
		t.Fatal(err)
	}
	return server, key
}

func TestABackupServerShowsThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	cluster, member, _ := f.addCluster(t)
	server, key := f.addBackupServer(t, cluster)

	_, body := f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d/backup-server", server), "")
	b := decode[BackupServer](t, body)
	if b.Name != "lab-metal" || b.Fingerprint != "aa:bb" || b.ReadAt == nil || b.ReadError != nil || len(b.Datastores) != 2 || len(b.Attachments) != 1 {
		t.Fatalf("the backup server: %s", body)
	}
	if d := b.Datastores[0]; d.Name != "archive" || d.Total != 200 || d.Used != 50 || d.Cluster != nil {
		t.Fatalf("a datastore of its own: %+v", d)
	}
	if d := b.Datastores[1]; d.Name != "lab-pve" || value(d.Cluster) != "lab-pve" {
		t.Fatalf("the cluster's datastore: %+v", d)
	}
	a := b.Attachments[0]
	if a.Cluster != cluster || a.ClusterName != "lab-pve" || a.Storage != "lab-metal" || a.KeyFingerprint != key.Fingerprint ||
		value(a.KeyFor) != "Grace Example" || !a.Attached || !a.KeyWaiting || !a.KeyYours || a.KeyShownAt != nil {
		t.Fatalf("the attachment: %+v", a)
	}
	if resp, body := f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d/backup-server", member), ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a machine that is no backup server: %d %s", resp.StatusCode, body)
	}
}

func TestTheKeysPrintableCopyOpensOnceThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	cluster, _, _ := f.addCluster(t)
	server, key := f.addBackupServer(t, cluster)
	path := fmt.Sprintf("/machines/%d/backup-server/attachments/%d/key", server, cluster)

	if resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/backup-server/attachments/%d/key", server, cluster+1), ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a cluster it is not attached to: %d %s", resp.StatusCode, body)
	}
	if _, err := f.db.Superuser.Exec(t.Context(), "UPDATE live.backup_attachments SET attached_at = NULL"); err != nil {
		t.Fatal(err)
	}
	if resp, body := f.do(t, http.MethodPost, path, ""); resp.StatusCode != http.StatusConflict {
		t.Fatalf("an attach that has not finished: %d %s", resp.StatusCode, body)
	}
	if _, err := f.db.Superuser.Exec(t.Context(), "UPDATE live.backup_attachments SET attached_at = now(), key_for = NULL"); err != nil {
		t.Fatal(err)
	}
	if resp, body := f.do(t, http.MethodPost, path, ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("someone else's copy: %d %s", resp.StatusCode, body)
	}
	if _, err := f.db.Superuser.Exec(t.Context(), "UPDATE live.backup_attachments SET key_for = $1", f.grace); err != nil {
		t.Fatal(err)
	}

	resp, body := f.do(t, http.MethodPost, path, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("open the copy: %d %s", resp.StatusCode, body)
	}
	k := decode[BackupKey](t, body)
	if k.Server != "lab-metal" || k.Cluster != "lab-pve" || k.Datastore != "lab-pve" || k.Storage != "lab-metal" || k.Fingerprint != key.Fingerprint ||
		k.Text != strings.TrimSpace(string(key.JSON)) || len(k.Qr) == 0 || len(k.Qr[0]) != len(k.Qr) {
		t.Fatalf("the copy: %s", body)
	}
	if resp, body := f.do(t, http.MethodPost, path, ""); resp.StatusCode != http.StatusGone || strings.Contains(body, string(key.JSON)) {
		t.Fatalf("a second time: %d %s", resp.StatusCode, body)
	}
	_, body = f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d/backup-server", server), "")
	if a := decode[BackupServer](t, body).Attachments[0]; a.KeyWaiting || a.KeyYours || a.KeyShownAt == nil {
		t.Fatalf("the attachment once the copy is open: %+v", a)
	}
	_, body = f.do(t, http.MethodGet, fmt.Sprintf("/history?machine=%d", server), "")
	if !strings.Contains(body, `"kind":"encryption key shown"`) || !strings.Contains(body, key.Fingerprint) {
		t.Fatalf("the history: %s", body)
	}
}

func TestBackupServerChangesArePreviewedThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	cluster, member, _ := f.addCluster(t)
	server, _ := f.addBackupServer(t, cluster)
	// Lanvoy reaches no machine here, so each preview says why it cannot
	// go further.
	if resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/backup-server", member), ""); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("connect: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, "/machines/999999/backup-server", ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("connect a machine that does not exist: %d %s", resp.StatusCode, body)
	}
	attach := fmt.Sprintf("/machines/%d/backup-server/attachments", server)
	if resp, body := f.do(t, http.MethodPost, attach, `{"cluster": 999999}`); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("attach to a cluster that does not exist: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/backup-server/attachments", member), fmt.Sprintf(`{"cluster": %d}`, cluster)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("attach a machine that is no backup server: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodPost, attach, fmt.Sprintf(`{"cluster": %d}`, cluster)); resp.StatusCode != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "attached to the cluster lab-pve already") {
		t.Fatalf("attach twice: %d %s", resp.StatusCode, body)
	}
	if resp, body := f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d/backup-server/pools", member), ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("the pools of a machine that is no backup server: %d %s", resp.StatusCode, body)
	}
}
