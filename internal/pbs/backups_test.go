package pbs_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/pbs"
	"github.com/Alexandru-Arhip/lanvoy/internal/pbs/pbstest"
)

func TestADatastoresBackupsAreReadWithTheirEncryptionAndVerification(t *testing.T) {
	t.Parallel()
	taken := time.Date(2026, 12, 6, 1, 0, 3, 0, time.UTC)
	skip := true
	srv, c := newServer(t, pbstest.State{
		Datastores: []pbstest.Datastore{{Name: "office", Path: "/mnt/datastore/office"}},
		VerifyJobs: []pbs.VerifyJob{{ID: "office", Store: "office", Schedule: "daily", IgnoreVerified: &skip}},
	})
	backupToken := "lanvoy-office@pbs!backup" //nolint:gosec // A token's ID, which names it; its secret is made at each run.
	secret := srv.AddToken(backupToken)
	srv.Grant("/datastore/office", pbs.BackupRole, "lanvoy-office@pbs")
	srv.Grant("/datastore/office", pbs.BackupRole, backupToken)
	key := strings.Repeat("5c:", 31) + "5c"
	ctx := t.Context()

	if err := srv.Backup(backupToken, secret, srv.Fingerprint(), "office", pbs.VirtualMachineBackup, "100", "db, Lanvoy backup job 3", key, 32<<30, taken); err != nil {
		t.Fatal(err)
	}
	if err := srv.Backup(backupToken, secret, srv.Fingerprint(), "office", pbs.ContainerBackup, "101", "web", "", 8<<30, taken.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := srv.Backup(backupToken, "wrong", srv.Fingerprint(), "office", pbs.ContainerBackup, "101", "web", "", 8<<30, taken); err == nil {
		t.Error("a backup with the wrong secret was taken")
	}
	got, err := c.Snapshots(ctx, "office")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("snapshots: %+v", got)
	}
	vm, ct := got[1], got[0]
	if vm.Kind != "vm" || vm.ID != "100" || !vm.Taken.Equal(taken) || vm.Notes != "db, Lanvoy backup job 3" || vm.Size != 32<<30 ||
		!vm.Encrypted || vm.Fingerprint != key || vm.Owner != backupToken || vm.Verification != nil {
		t.Errorf("the virtual machine's backup: %+v", vm)
	}
	if ct.Kind != "ct" || ct.ID != "101" || ct.Encrypted {
		t.Errorf("the container's backup, not encrypted: %+v", ct)
	}

	// A verification reads each; the one it finds damaged fails.
	srv.Update(func(s *pbstest.State) { s.VerifyFails = map[string]bool{s.Snapshots[1].Key(): true} })
	before := time.Now().Add(-time.Second)
	if err := c.RunVerifyJob(ctx, "office"); err != nil {
		t.Fatal(err)
	}
	got, err = c.Snapshots(ctx, "office")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range got {
		want := "ok"
		if s.Kind == "ct" {
			want = "failed"
		}
		if s.Verification == nil || s.Verification.State != want || s.Verification.At.Before(before) || !strings.HasPrefix(s.Verification.UPID, "UPID:") {
			t.Errorf("%s/%s verified: %+v", s.Kind, s.ID, s.Verification)
		}
	}
}

func TestAPruneJobIsCreatedAndChanged(t *testing.T) {
	t.Parallel()
	srv, c := newServer(t, pbstest.State{Datastores: []pbstest.Datastore{{Name: "office", Path: "/mnt/datastore/office"}}})
	ctx := t.Context()
	job := pbs.PruneJob{ID: "office", Store: "office", Schedule: "daily", KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 6, Comment: "Lanvoy"}
	if err := c.CreatePruneJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if err := c.CreatePruneJob(ctx, job); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("a second job of the same ID: %v", err)
	}
	job.KeepDaily, job.KeepWeekly, job.KeepMonthly = 14, 0, 12
	if err := c.UpdatePruneJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	jobs, err := c.PruneJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0] != job {
		t.Errorf("prune jobs: %+v, want %+v", jobs, job)
	}
	if got := srv.State().PruneJobs; len(got) != 1 || got[0].KeepWeekly != 0 {
		t.Errorf("the weekly backups kept were not deleted: %+v", got)
	}
}
