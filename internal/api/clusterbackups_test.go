package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// addBackups records a job of the cluster's, nightly, covering db, with a
// run in which db's backup failed, and a backup of db that failed
// verification, as reading the cluster and its backup server would.
func (f *fixture) addBackups(t *testing.T, cluster, guest int64) int64 {
	t.Helper()
	ctx := t.Context()
	var job, run int64
	if err := f.db.Superuser.QueryRow(ctx, `
		INSERT INTO live.backup_jobs (cluster_id, attachment_id, name, days, at, time_zone, covers, guests, created_at, written_at)
		SELECT $1, id, 'nightly', '{mon,tue,wed,thu,fri}', '01:00', 'Etc/UTC', 'guests', '{100}', now(), now()
		FROM live.backup_attachments WHERE cluster_id = $1 RETURNING id`, cluster).Scan(&job); err != nil {
		t.Fatalf("add the job: %v", err)
	}
	if err := f.db.Superuser.QueryRow(ctx, `
		INSERT INTO live.backup_runs (cluster_id, job_id, member, upid, started_by, started_at, ended_at, status)
		VALUES ($1, $2, 'lab-pve', 'UPID:lab-pve:0001:0002:6B15B9D4:vzdump:100:root@pam:', 'root@pam', '2026-12-04T01:00:00Z', '2026-12-04T01:02:00Z', 'job errors')
		RETURNING id`, cluster, job).Scan(&run); err != nil {
		t.Fatalf("add the run: %v", err)
	}
	if _, err := f.db.Superuser.Exec(ctx, "INSERT INTO live.backup_run_guests (run_id, guest_id, machine_id, ok, reason) VALUES ($1, 100, $2, false, 'guest is locked')",
		run, guest); err != nil {
		t.Fatalf("add the result: %v", err)
	}
	if _, err := f.db.Superuser.Exec(ctx, `
		INSERT INTO live.backups (attachment_id, kind, guest_id, taken_at, machine_id, guest_name, built, job_id, notes, size, encrypted, key_fingerprint, verified, verified_at)
		SELECT id, 'qemu', 100, '2026-12-03T01:00:05Z', $2, 'db', false, $3, 'db, Lanvoy backup job 1', 3221225472, true, key_fingerprint, 'failed', '2026-12-03T05:00:00Z'
		FROM live.backup_attachments WHERE cluster_id = $1`, cluster, guest, job); err != nil {
		t.Fatalf("add the backup: %v", err)
	}
	return job
}

func TestAClustersBackupsShowThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	cluster, _, guest := f.addCluster(t)
	server, key := f.addBackupServer(t, cluster)
	job := f.addBackups(t, cluster, guest)

	_, body := f.do(t, http.MethodGet, fmt.Sprintf("/clusters/%d/backups", cluster), "")
	v := decode[ClusterBackups](t, body)
	if len(v.Retention) != 1 || v.Retention[0].Server != server || v.Retention[0].ServerName != "lab-metal" || v.Retention[0].Storage != "lab-metal" ||
		v.Retention[0].KeepDaily != 7 || v.Retention[0].KeepWeekly != 4 || v.Retention[0].KeepMonthly != 6 {
		t.Errorf("the retention: %s", body)
	}
	if len(v.Jobs) != 1 {
		t.Fatalf("the jobs: %s", body)
	}
	j := v.Jobs[0]
	if j.Id != job || j.Name != "nightly" || j.Schedule != "on Monday to Friday at 01:00 (Etc/UTC)" || j.Covers != "guests" || len(j.Guests) != 1 ||
		j.CoverText != "db" || len(j.Covered) != 1 || j.Covered[0] != "db" || j.NextRun == nil || j.WrittenAt == nil || len(j.Days) != 5 {
		t.Errorf("the job: %+v", j)
	}
	if len(v.Runs) != 1 || v.Runs[0].ByLanvoy || v.Runs[0].Status != "job errors" || len(v.Runs[0].Guests) != 1 || v.Runs[0].Guests[0].Ok ||
		value(v.Runs[0].Guests[0].Reason) != "guest is locked" || value(v.Runs[0].Guests[0].Machine) != guest {
		t.Errorf("the runs: %+v", v.Runs)
	}
	if len(v.Unprotected) != 0 || len(v.OutsideJobs) != 0 {
		t.Errorf("guests in no job and outside jobs: %+v %+v", v.Unprotected, v.OutsideJobs)
	}
	if len(v.Guests) != 1 || v.Guests[0].Machine != guest || v.Guests[0].Count != 1 || v.Guests[0].FailedVerification != 1 || !v.Guests[0].Exists {
		t.Errorf("the guests with backups: %+v", v.Guests)
	}

	_, body = f.do(t, http.MethodGet, fmt.Sprintf("/clusters/%d/backups/guests/%d", cluster, guest), "")
	backups := decode[[]GuestBackup](t, body)
	if len(backups) != 1 || backups[0].Server != server || backups[0].Kind != "qemu" || backups[0].Verified != "failed" || backups[0].VerifiedAt == nil ||
		value(backups[0].JobName) != "nightly" || value(backups[0].KeyFingerprint) != key.Fingerprint || !backups[0].Encrypted {
		t.Errorf("db's backups: %s", body)
	}
	if resp, body := f.do(t, http.MethodGet, "/clusters/999999/backups", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("the backups of a cluster that does not exist: %d %s", resp.StatusCode, body)
	}
}

func TestBackupChangesArePreviewedThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	cluster, _, guest := f.addCluster(t)
	server, _ := f.addBackupServer(t, cluster)
	job := f.addBackups(t, cluster, guest)
	base := fmt.Sprintf("/clusters/%d/backups", cluster)
	// Lanvoy reaches no cluster here, so a preview that must ask it says why
	// it cannot go further; what is none is not found.
	for _, c := range []struct {
		path, body string
		status     int
		says       string
	}{
		{base + "/jobs", `{"name": "nightly", "covers": "all"}`, http.StatusUnprocessableEntity, "a backup job called nightly already"},
		{base + "/jobs", `{"name": "x"}`, http.StatusUnprocessableEntity, "a job covers all guests, those on a member, or the guests chosen"},
		{base + "/jobs/999999", `{"name": "x", "covers": "all"}`, http.StatusNotFound, ""},
		{base + fmt.Sprintf("/jobs/%d/delete", job), "", http.StatusCreated, "Delete the backup job nightly from lab-pve"},
		{base + "/jobs/999999/run", "", http.StatusNotFound, ""},
		{base + "/retention", fmt.Sprintf(`{"server": %d, "keepDaily": 0, "keepWeekly": 0, "keepMonthly": 0}`, server), http.StatusUnprocessableEntity,
			"keeps some daily, weekly or monthly backups"},
		{base + "/retention", `{"server": 999999, "keepDaily": 7, "keepWeekly": 4, "keepMonthly": 6}`, http.StatusNotFound, ""},
		{base + fmt.Sprintf("/guests/%d/restore", guest), `{"server": 999999, "takenAt": "2026-12-03T01:00:05Z"}`, http.StatusNotFound, ""},
		{base + fmt.Sprintf("/guests/%d/restore", guest), fmt.Sprintf(`{"server": %d, "takenAt": "2026-12-03T01:00:05Z", "asNew": true, "name": "db2", "subnet": 1}`, server),
			http.StatusUnprocessableEntity, "restores as new only the guests it built"},
		{"/clusters/999999/backups/jobs", `{"name": "x", "covers": "all"}`, http.StatusNotFound, ""},
	} {
		resp, body := f.do(t, http.MethodPost, c.path, c.body)
		if resp.StatusCode != c.status || !strings.Contains(body, c.says) {
			t.Errorf("POST %s %s: %d %s", c.path, c.body, resp.StatusCode, body)
		}
	}
}
