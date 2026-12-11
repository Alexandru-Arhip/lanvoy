package machines

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/pbs"
	"github.com/Alexandru-Arhip/lanvoy/internal/pbs/pbstest"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox/proxmoxtest"
)

// backupsFixture is the guests' cluster office, with lab-metal, a backup
// server of its own, attached to it as the storage lab-metal, whose members
// send their backups to it.
type backupsFixture struct {
	*guestFixture
	server int64
	srv    *pbstest.Server
}

func newBackupsFixture(t *testing.T) *backupsFixture {
	t.Helper()
	g := newGuestFixture(t)
	metal := g.addMachine(t, "192.168.150.13", "lab-metal")
	srv := g.withBackupServer(t, metal, g.pc)
	g.pc.Update(func(s *proxmoxtest.State) {
		s.BackupTo = func(w proxmoxtest.BackupWrite) error {
			return srv.Backup(w.Username, w.Password, w.Fingerprint, w.Datastore, w.Kind, w.ID, w.Notes, w.KeyFingerprint, w.Size, w.At)
		}
	})
	g.pc.SetClock(g.clock.Now)
	if report := g.connectAt(t, metal.address, g.debianKey()); report.State != changes.Succeeded {
		t.Fatalf("connect lab-metal: %s", report.State)
	}
	m, err := g.machines.machineAt(t.Context(), metal.address)
	if err != nil {
		t.Fatal(err)
	}
	b := &backupsFixture{guestFixture: g, server: m.ID, srv: srv}
	if _, report := b.previewAndRun(t, ConnectBackupServerKind, ConnectBackupServerParameters{Machine: b.server, RequestedBy: b.grace}); report.State != changes.Succeeded {
		t.Fatalf("connect the backup server: %+v", report.Steps)
	}
	params, err := b.machines.AttachBackupServerParametersFor(t.Context(), b.server, g.cluster.ID, "", 7, 4, 6)
	if err != nil {
		t.Fatal(err)
	}
	params.RequestedBy = b.grace
	if _, report := b.previewAndRun(t, AttachBackupServerKind, params); report.State != changes.Succeeded {
		t.Fatalf("attach: %+v", report.Steps)
	}
	return b
}

// setUp previews setting up or changing a job, as Grace asks, and runs it.
func (b *backupsFixture) setUp(t *testing.T, job int64, in BackupJobInput) (changes.Preview, changes.Report) {
	t.Helper()
	p, err := b.machines.BackupJobParametersFor(t.Context(), b.cluster.ID, job, in)
	if err != nil {
		t.Fatalf("the job %s: %v", in.Name, err)
	}
	p.RequestedBy = b.grace
	return b.previewAndRun(t, SetBackupJobKind, p)
}

// job returns the cluster's job called name.
func (b *backupsFixture) job(t *testing.T, name string) BackupJob {
	t.Helper()
	jobs, err := b.machines.backupJobs(t.Context(), "j.cluster_id = $1 AND j.name = $2", b.cluster.ID, name)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("the job %s: %+v %v", name, jobs, err)
	}
	return jobs[0]
}

// choice returns the parameters that name a job, as Grace asks.
func (b *backupsFixture) jobChoice(t *testing.T, job int64) BackupJobChoice {
	t.Helper()
	c, err := b.machines.BackupJobChoiceFor(t.Context(), b.cluster.ID, job)
	if err != nil {
		t.Fatal(err)
	}
	c.RequestedBy = b.grace
	return c
}

// view returns the cluster's backups as Lanvoy shows them.
func (b *backupsFixture) view(t *testing.T) BackupsView {
	t.Helper()
	v, err := b.machines.ClusterBackups(t.Context(), b.cluster.ID)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// runAt has the cluster run the jobs due at a time, then reads it and the
// backup server.
func (b *backupsFixture) runAt(t *testing.T, at time.Time) {
	t.Helper()
	b.pc.RunScheduled(at)
	b.observeOnce(t)
}

func TestABackupJobRunsOnItsScheduleAndAtOnceWithEachGuestsResult(t *testing.T) {
	t.Parallel()
	b := newBackupsFixture(t)
	ctx := t.Context()
	db, web := b.guest(t, 100), b.guest(t, 101)

	p, report := b.setUp(t, 0, BackupJobInput{Name: "nightly", Days: []string{"fri", "mon", "tue", "wed", "thu"}, Covers: CoversAll})
	want := "Set up the backup job nightly on office: back up every guest of office to the storage lab-metal, on lab-metal, " +
		"on Monday to Friday at 01:00 (Etc/UTC), encrypted with the cluster's key, while the guests run; each backup's notes name the job, " +
		"a run missed while a member was off runs once it is back, and the cluster prunes nothing, since lab-metal keeps 7 daily, 4 weekly and 6 monthly backups of each guest"
	if names := stepNames(p.Steps); len(names) != 1 || names[0] != want {
		t.Fatalf("steps: %q", names)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("set up: %+v", report.Steps)
	}
	job := b.job(t, "nightly")
	held := b.pc.State().BackupJobs
	if len(held) != 1 || held[0].ID != job.clusterJobID() || held[0].Schedule != "mon..fri 01:00" || held[0].Storage != "lab-metal" || !held[0].All ||
		held[0].Notes != jobNotes(job.ID) || held[0].Prune || !held[0].RepeatMissed || held[0].Mode != proxmox.SnapshotMode {
		t.Fatalf("the cluster's job: %+v", held)
	}

	// Thursday 26 November, at 01:00: the container's backup fails.
	b.pc.Update(func(s *proxmoxtest.State) { s.FailBackups = map[int]string{101: "guest is locked"} })
	due := time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC)
	b.clock.Advance(due.Sub(b.clock.Now()) + 5*time.Minute)
	b.runAt(t, due)
	v := b.view(t)
	if len(v.Runs) != 1 || v.Runs[0].ByLanvoy || !v.Runs[0].StartedAt.Equal(due) || v.Runs[0].Member != "lab-1" || v.Runs[0].JobName != "nightly" ||
		v.Runs[0].Status != "job errors" {
		t.Fatalf("runs: %+v", v.Runs)
	}
	results := v.Runs[0].Guests
	if len(results) != 2 || results[0] != (RunGuest{GuestID: 100, Machine: db.ID, Name: "db", OK: true}) ||
		results[1] != (RunGuest{GuestID: 101, Machine: web.ID, Name: "web", Reason: "guest is locked"}) {
		t.Errorf("each guest's result: %+v", results)
	}
	if level, text := b.flag(t, backupJobFailedFlag(job.ID)); level != flags.ActNow ||
		text != "The backup job nightly of office could not back up web (guest is locked). It runs again at its next time, 27 November 2026, 01:00." {
		t.Errorf("the job's flag: %s %q", level, text)
	}
	if level, text := b.flag(t, backupFailedFlag(b.cluster.ID, web.ID)); level != flags.ActNow ||
		text != "The last backup of web, by the job nightly at 26 November 2026, 01:00, failed: guest is locked." {
		t.Errorf("web's flag: %s %q", level, text)
	}

	// The backup server holds db's, encrypted, named after its job.
	backups, err := b.machines.GuestBackups(ctx, b.cluster.ID, db.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(backups) != 1 || !backups[0].TakenAt.Equal(due) || backups[0].GuestName != "db" || backups[0].Job != job.ID || !backups[0].Encrypted ||
		backups[0].Kind != proxmox.VirtualMachine || backups[0].Volume() != "lab-metal:backup/vm/100/2026-11-26T01:00:00Z" {
		t.Fatalf("db's backups: %+v", backups)
	}
	a, _, _ := b.machines.pendingAttachment(ctx, b.server, b.cluster.ID)
	if backups[0].KeyFingerprint != a.KeyFingerprint {
		t.Errorf("db's backup is encrypted with %s, not the cluster's key %s", backups[0].KeyFingerprint, a.KeyFingerprint)
	}

	// At once, once the lock is gone: web is backed up, and the flags clear.
	b.pc.Update(func(s *proxmoxtest.State) { s.FailBackups = nil })
	p, report = b.previewAndRun(t, BackUpNowKind, b.jobChoice(t, job.ID))
	if names := stepNames(p.Steps); len(names) != 1 ||
		names[0] != "Back up db and web on lab-1 now, as the job nightly does, to the storage lab-metal on lab-metal, encrypted with the cluster's key, while the guests run" {
		t.Errorf("steps: %q", names)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("back up now: %+v", report.Steps)
	}
	b.observeOnce(t)
	v = b.view(t)
	if len(v.Runs) != 2 || !v.Runs[0].ByLanvoy || v.Runs[0].Status != "OK" {
		t.Errorf("runs: %+v", v.Runs)
	}
	for _, subject := range []string{backupJobFailedFlag(job.ID), backupFailedFlag(b.cluster.ID, web.ID)} {
		if level, text := b.flag(t, subject); level != "" {
			t.Errorf("%s stays: %q", subject, text)
		}
	}
	if len(v.Jobs) != 1 || !slices.Equal(v.Jobs[0].Covered, []string{"db", "web"}) || v.Jobs[0].ScheduleText() != "on Monday to Friday at 01:00 (Etc/UTC)" ||
		!v.Jobs[0].NextRun.Equal(time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)) {
		t.Errorf("the job as shown: %+v", v.Jobs)
	}
	if len(v.Guests) != 2 || v.Guests[0].Name != "db" || v.Guests[0].Count != 2 || v.Guests[1].Name != "web" || v.Guests[1].Count != 1 {
		t.Errorf("the guests with backups: %+v", v.Guests)
	}
}

// A backup read while the server still writes it has no notes yet, and so
// no job; once its notes come, a later read gives it its job.
func TestABackupReadBeforeItsNotesTakesItsJobOnceTheyCome(t *testing.T) {
	t.Parallel()
	b := newBackupsFixture(t)
	if _, report := b.setUp(t, 0, BackupJobInput{Name: "nightly", Days: []string{"mon"}, Covers: CoversAll}); report.State != changes.Succeeded {
		t.Fatalf("set up: %+v", report.Steps)
	}
	job := b.job(t, "nightly")
	// The server lists each backup before its notes are written.
	written := map[string]proxmoxtest.BackupWrite{}
	b.pc.Update(func(s *proxmoxtest.State) {
		s.BackupTo = func(w proxmoxtest.BackupWrite) error {
			written[w.ID] = w
			return b.srv.Backup(w.Username, w.Password, w.Fingerprint, w.Datastore, w.Kind, w.ID, "", w.KeyFingerprint, w.Size, w.At)
		}
	})
	if _, report := b.previewAndRun(t, BackUpNowKind, b.jobChoice(t, job.ID)); report.State != changes.Succeeded {
		t.Fatalf("back up now: %+v", report.Steps)
	}
	b.observeOnce(t)
	db := b.guest(t, 100)
	backups, err := b.machines.GuestBackups(t.Context(), b.cluster.ID, db.ID)
	if err != nil || len(backups) != 1 || backups[0].Job != 0 || backups[0].Notes != "" {
		t.Fatalf("db's backup while it is written: %+v %v", backups, err)
	}

	// The backup done, the server lists its notes.
	b.srv.Update(func(s *pbstest.State) {
		for i, sn := range s.Snapshots {
			if w, ok := written[sn.ID]; ok {
				s.Snapshots[i].Notes = w.Notes
			}
		}
	})
	b.observeOnce(t)
	backups, err = b.machines.GuestBackups(t.Context(), b.cluster.ID, db.ID)
	if err != nil || len(backups) != 1 || backups[0].Job != job.ID || backups[0].JobName != "nightly" ||
		backups[0].Notes != strings.Replace(jobNotes(job.ID), "{{guestname}}", "db", 1) || backups[0].Size != written["100"].Size || backups[0].GuestName != "db" {
		t.Errorf("db's backup once written: %+v %v", backups, err)
	}
}

func TestABackupAtOnceThatFailsNamesEachGuest(t *testing.T) {
	t.Parallel()
	b := newBackupsFixture(t)
	if _, report := b.setUp(t, 0, BackupJobInput{Name: "web", Covers: CoversGuests, Guests: []int64{b.guest(t, 101).ID}}); report.State != changes.Succeeded {
		t.Fatalf("set up: %+v", report.Steps)
	}
	b.pc.Update(func(s *proxmoxtest.State) { s.FailBackups = map[int]string{101: "guest is locked"} })
	_, report := b.previewAndRun(t, BackUpNowKind, b.jobChoice(t, b.job(t, "web").ID))
	if report.State != changes.Failed || len(report.Steps) != 1 || report.Steps[0].Reason != "not every guest was backed up: web: guest is locked" {
		t.Fatalf("the report: %s %+v", report.State, report.Steps)
	}
	if v := b.view(t); len(v.Runs) != 1 || v.Runs[0].Guests[0].OK {
		t.Errorf("the run: %+v", v.Runs)
	}
}

func TestAJobChangedOrRemovedOutsideLanvoyIsFlaggedUntilSetUpAgain(t *testing.T) {
	t.Parallel()
	b := newBackupsFixture(t)
	in := BackupJobInput{Name: "nightly", Covers: CoversMember, Member: "lab-1"}
	if _, report := b.setUp(t, 0, in); report.State != changes.Succeeded {
		t.Fatalf("set up: %+v", report.Steps)
	}
	job := b.job(t, "nightly")
	if held := b.pc.State().BackupJobs; len(held) != 1 || !held[0].All || held[0].Node != "lab-1" || held[0].Schedule != "01:00" {
		t.Fatalf("the cluster's job: %+v", held)
	}
	b.pc.Update(func(s *proxmoxtest.State) { s.BackupJobs[0].Enabled, s.BackupJobs[0].Prune = false, true })
	b.observeOnce(t)
	if level, text := b.flag(t, backupJobChangedFlag(job.ID)); level != flags.ActNow || text != "The backup job nightly of office was changed outside Lanvoy: "+
		"it is switched off and it prunes backups, which the cluster's token may not. Set it up again to put it back as Lanvoy wrote it." {
		t.Errorf("the flag: %s %q", level, text)
	}
	if _, report := b.setUp(t, job.ID, in); report.State != changes.Succeeded {
		t.Fatalf("set up again: %+v", report.Steps)
	}
	if level, _ := b.flag(t, backupJobChangedFlag(job.ID)); level != "" {
		t.Error("the flag stays once the job is set up again")
	}

	// The members moved to another time zone: setting the job up again,
	// unchanged, keeps its time in theirs.
	b.pc.Update(func(s *proxmoxtest.State) {
		for i := range s.Members {
			s.Members[i].TimeZone = "Europe/Bucharest"
		}
	})
	if _, report := b.setUp(t, job.ID, in); report.State != changes.Succeeded {
		t.Fatalf("set up in the members' new time zone: %+v", report.Steps)
	}
	if j := b.job(t, "nightly"); j.TimeZone != "Europe/Bucharest" || j.ScheduleText() != "every day at 01:00 (Europe/Bucharest)" {
		t.Errorf("the job's time: %s, %s", j.TimeZone, j.ScheduleText())
	}
	b.pc.Update(func(s *proxmoxtest.State) { s.BackupJobs = nil })
	b.observeOnce(t)
	if _, text := b.flag(t, backupJobChangedFlag(job.ID)); text != "The backup job nightly of office was removed from the cluster outside Lanvoy, so it no longer runs. "+
		"Set it up again, or delete it." {
		t.Errorf("the flag: %q", text)
	}

	// Deleting it takes its flags along.
	if _, report := b.previewAndRun(t, DeleteBackupJobKind, b.jobChoice(t, job.ID)); report.State != changes.Succeeded {
		t.Fatalf("delete: %+v", report.Steps)
	}
	if level, _ := b.flag(t, backupJobChangedFlag(job.ID)); level != "" || len(b.view(t).Jobs) != 0 {
		t.Error("the job or its flag stays once deleted")
	}
}

func TestAGuestInNoJobIsShownAndOneWhoseBackupIsStaleIsFlagged(t *testing.T) {
	t.Parallel()
	b := newBackupsFixture(t)
	db, web := b.guest(t, 100), b.guest(t, 101)
	if _, report := b.setUp(t, 0, BackupJobInput{Name: "db", Covers: CoversGuests, Guests: []int64{db.ID}}); report.State != changes.Succeeded {
		t.Fatalf("set up: %+v", report.Steps)
	}
	b.pc.Update(func(s *proxmoxtest.State) {
		s.BackupJobs = append(s.BackupJobs, proxmox.BackupJob{ID: "backup-7f3a", Schedule: "sun 03:00", Storage: "local", Mode: "snapshot", Guests: []int{101}, Enabled: true})
	})
	b.observeOnce(t)
	v := b.view(t)
	if len(v.Unprotected) != 1 || v.Unprotected[0].Machine != web.ID || !slices.Equal(v.Unprotected[0].OutsideJobs, []string{"backup-7f3a"}) {
		t.Errorf("the guests in no job: %+v", v.Unprotected)
	}
	if len(v.OutsideJobs) != 1 || v.OutsideJobs[0] != (OutsideJob{ID: "backup-7f3a", Schedule: "sun 03:00", Storage: "local", Covers: "web", Enabled: true}) {
		t.Errorf("the jobs made outside Lanvoy: %+v", v.OutsideJobs)
	}

	// Measured from when it joined the job, db, with no backup, is stale once
	// a day and 6 hours have passed.
	var since time.Time
	if err := b.db.Superuser.QueryRow(t.Context(), "SELECT since FROM live.backup_coverage WHERE machine_id = $1", db.ID).Scan(&since); err != nil {
		t.Fatal(err)
	}
	b.clock.Advance(since.Add(30*time.Hour - time.Minute - ReadInterval).Sub(b.clock.Now()))
	b.observeOnce(t)
	if level, _ := b.flag(t, backupStaleFlag(b.cluster.ID, db.ID)); level != "" {
		t.Error("db is stale before its job allows")
	}
	b.clock.Advance(2 * time.Minute)
	b.observeOnce(t)
	if level, text := b.flag(t, backupStaleFlag(b.cluster.ID, db.ID)); level != flags.ActNow ||
		text != "db has no backup yet, though the job db, every day at 01:00 (Etc/UTC), should have backed it up by now." {
		t.Errorf("db's flag: %s %q", level, text)
	}
	if _, report := b.previewAndRun(t, BackUpNowKind, b.jobChoice(t, b.job(t, "db").ID)); report.State != changes.Succeeded {
		t.Fatalf("back up now: %+v", report.Steps)
	}
	b.observeOnce(t)
	if level, _ := b.flag(t, backupStaleFlag(b.cluster.ID, db.ID)); level != "" {
		t.Error("db stays stale once backed up")
	}
	backups, err := b.machines.GuestBackups(t.Context(), b.cluster.ID, db.ID)
	if err != nil || len(backups) != 1 {
		t.Fatalf("db's backups: %+v %v", backups, err)
	}
	taken := backups[0].TakenAt
	b.clock.Advance(30*time.Hour + time.Minute)
	b.observeOnce(t)
	if _, text := b.flag(t, backupStaleFlag(b.cluster.ID, db.ID)); !strings.HasPrefix(text, "The last backup of db is from "+whenText(taken, time.UTC)+", older than the job db allows") {
		t.Errorf("db's flag: %q", text)
	}
	if level, _ := b.flag(t, backupStaleFlag(b.cluster.ID, web.ID)); level != "" {
		t.Error("web, in no job of Lanvoy's, is stale")
	}
}

func TestAJobIsFlaggedAsNotRunWhenNoMemberStartsItOrItsServerCannotBeReached(t *testing.T) {
	t.Parallel()
	b := newBackupsFixture(t)
	if _, report := b.setUp(t, 0, BackupJobInput{Name: "nightly", Covers: CoversAll}); report.State != changes.Succeeded {
		t.Fatalf("set up: %+v", report.Steps)
	}
	job := b.job(t, "nightly")
	due := time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC)
	b.clock.Advance(due.Add(59 * time.Minute).Sub(b.clock.Now()))
	b.observeOnce(t)
	if level, _ := b.flag(t, backupJobMissedFlag(job.ID)); level != "" {
		t.Error("flagged before an hour passed")
	}
	b.clock.Advance(time.Minute)
	b.observeOnce(t)
	if level, text := b.flag(t, backupJobMissedFlag(job.ID)); level != flags.ActNow ||
		text != "The backup job nightly of office did not run at 26 November 2026, 01:00: no member started it within an hour." {
		t.Errorf("the flag: %s %q", level, text)
	}
	// A run at once that backs up every guest clears it.
	if _, report := b.previewAndRun(t, BackUpNowKind, b.jobChoice(t, job.ID)); report.State != changes.Succeeded {
		t.Fatalf("back up now: %+v", report.Steps)
	}
	b.observeOnce(t)
	if level, _ := b.flag(t, backupJobMissedFlag(job.ID)); level != "" {
		t.Error("the flag stays once every guest is backed up")
	}

	// The next night, the backup server does not answer when the job's time
	// comes.
	b.srv.Update(func(s *pbstest.State) { s.Down = true })
	b.pc.Update(func(s *proxmoxtest.State) { s.BackupTo = func(proxmoxtest.BackupWrite) error { return pbsDown } })
	next := due.Add(24 * time.Hour)
	b.clock.Advance(next.Add(time.Minute).Sub(b.clock.Now()))
	b.runAt(t, next)
	if _, text := b.flag(t, backupJobMissedFlag(job.ID)); !strings.HasPrefix(text, "The backup job nightly of office did not run at 27 November 2026, 01:00: "+
		"Lanvoy could not reach the backup server lab-metal then: ") {
		t.Errorf("the flag: %q", text)
	}
	if _, text := b.flag(t, backupFailedFlag(b.cluster.ID, b.guest(t, 100).ID)); !strings.HasSuffix(text, "failed: "+pbsDown.Error()+".") {
		t.Errorf("db's flag: %q", text)
	}
}

// pbsDown is what a member says when the backup server does not answer.
var pbsDown = errorText("connect to 192.168.150.13:8007 failed: No route to host")

type errorText string

func (e errorText) Error() string { return string(e) }

func TestABackupThatFailsVerificationIsFlaggedOnItsGuest(t *testing.T) {
	t.Parallel()
	b := newBackupsFixture(t)
	db := b.guest(t, 100)
	if _, report := b.setUp(t, 0, BackupJobInput{Name: "db", Covers: CoversGuests, Guests: []int64{db.ID}}); report.State != changes.Succeeded {
		t.Fatalf("set up: %+v", report.Steps)
	}
	if _, report := b.previewAndRun(t, BackUpNowKind, b.jobChoice(t, b.job(t, "db").ID)); report.State != changes.Succeeded {
		t.Fatalf("back up now: %+v", report.Steps)
	}
	b.srv.Update(func(s *pbstest.State) { s.VerifyFails = map[string]bool{s.Snapshots[0].Key(): true} })
	client, err := b.machines.backupClient(t.Context(), b.server)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.RunVerifyJob(t.Context(), "office"); err != nil {
		t.Fatal(err)
	}
	b.observeOnce(t)
	backups, err := b.machines.GuestBackups(t.Context(), b.cluster.ID, db.ID)
	if err != nil || len(backups) != 1 || backups[0].Verified != "failed" || backups[0].VerifiedAt.IsZero() {
		t.Fatalf("db's backups: %+v %v", backups, err)
	}
	if level, text := b.flag(t, backupVerificationFlag(b.cluster.ID, db.ID)); level != flags.ActNow ||
		text != "1 backup of db failed verification, taken "+backups[0].TakenText()+": it cannot be restored." {
		t.Errorf("db's flag: %s %q", level, text)
	}
}

func TestTheRetentionIsSetOnTheBackupServer(t *testing.T) {
	t.Parallel()
	b := newBackupsFixture(t)
	if got := b.srv.State().PruneJobs; len(got) != 1 || got[0] != (pbs.PruneJob{ID: "office", Store: "office", Schedule: "daily", KeepDaily: 7, KeepWeekly: 4,
		KeepMonthly: 6, Comment: "Lanvoy: keeps the backups of the cluster office"}) {
		t.Fatalf("the prune job attaching made: %+v", got)
	}
	if _, err := b.machines.RetentionParametersFor(t.Context(), b.server, b.cluster.ID, 0, 0, 0); err == nil {
		t.Error("a retention that keeps nothing was taken")
	}
	p, err := b.machines.RetentionParametersFor(t.Context(), b.server, b.cluster.ID, 14, 0, 12)
	if err != nil {
		t.Fatal(err)
	}
	preview, report := b.previewAndRun(t, SetRetentionKind, p)
	if names := stepNames(preview.Steps); len(names) != 1 || names[0] != "Have lab-metal prune the datastore office daily, keeping 14 daily and 12 monthly backups "+
		"of each guest of office; the cluster's own token cannot delete backups" {
		t.Errorf("steps: %q", names)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("set the retention: %+v", report.Steps)
	}
	if got := b.srv.State().PruneJobs; len(got) != 1 || got[0].KeepDaily != 14 || got[0].KeepWeekly != 0 || got[0].KeepMonthly != 12 {
		t.Errorf("the prune job: %+v", got)
	}
	if v := b.view(t); len(v.Retention) != 1 || v.Retention[0].KeepDaily != 14 || v.Retention[0].KeepWeekly != 0 || v.Retention[0].KeepMonthly != 12 {
		t.Errorf("the retention shown: %+v", v.Retention)
	}
}

func TestAGuestIsRestoredOverItselfAndARestoreThatFailsLeavesItStopped(t *testing.T) {
	t.Parallel()
	b := newBackupsFixture(t)
	db := b.guest(t, 100)
	if _, report := b.setUp(t, 0, BackupJobInput{Name: "db", Covers: CoversGuests, Guests: []int64{db.ID}}); report.State != changes.Succeeded {
		t.Fatalf("set up: %+v", report.Steps)
	}
	if _, report := b.previewAndRun(t, BackUpNowKind, b.jobChoice(t, b.job(t, "db").ID)); report.State != changes.Succeeded {
		t.Fatalf("back up now: %+v", report.Steps)
	}
	b.observeOnce(t)
	backups, _ := b.machines.GuestBackups(t.Context(), b.cluster.ID, db.ID)
	if len(backups) != 1 {
		t.Fatalf("db's backups: %+v", backups)
	}
	// db grows a disk since its backup, which the restore loses.
	b.pc.Update(func(s *proxmoxtest.State) {
		s.Guests[0].Disks = append(s.Guests[0].Disks, proxmox.Disk{Name: "scsi1", Storage: "local-lvm", Volume: "vm-100-disk-9", Size: 1 << 30})
		s.FailTasks = map[string]string{"/nodes/lab-1/qemu": "restore failed: broken pipe"}
	})
	params, err := b.machines.RestoreParametersFor(t.Context(), b.cluster.ID, db.ID, backups[0].Attachment, backups[0].TakenAt)
	if err != nil {
		t.Fatal(err)
	}
	params.RequestedBy = b.grace
	p, err := b.engine.Preview(t.Context(), b.grace, RestoreGuestKind, params)
	if err != nil {
		t.Fatal(err)
	}
	taken := backups[0].TakenText()
	want := []string{
		"Shut down the virtual machine db through its cluster to restore it from its backup of " + taken + ", asking its operating system, " +
			"and wait up to 2 seconds until it stops; Lanvoy never stops it by force on its own",
		"Restore the virtual machine db over itself from its backup of " + taken + " on lab-metal, its disks onto local-lvm: everything returns to that moment; " +
			"if the restore fails, db stays stopped, and a retry restores it again",
		"Start the virtual machine db through its cluster from its backup of " + taken + ", and wait until its cluster reports it running",
	}
	if got := stepNames(p.Steps); !slices.Equal(got, want) {
		t.Errorf("steps:\n got %q\nwant %q", got, want)
	}
	if len(p.ApprovalReasons) == 0 {
		t.Error("a restore over a guest needs no approval")
	}
	report := b.approveAndStart(t, p)
	if report.State != changes.Failed || report.Steps[1].Result != changes.StepFailed {
		t.Fatalf("the failed restore: %s %+v", report.State, report.Steps)
	}
	if g, _ := b.pc.Guest(100); g.State != "stopped" || len(g.Disks) != 2 {
		t.Errorf("db after the failed restore: %+v", g)
	}
	b.pc.Update(func(s *proxmoxtest.State) { s.FailTasks = nil })
	retried, err := b.engine.Retry(t.Context(), report.ChangeID, b.grace)
	if err != nil {
		t.Fatal(err)
	}
	if retried.State != changes.Succeeded {
		t.Fatalf("the retry: %+v", retried.Steps)
	}
	if g, _ := b.pc.Guest(100); g.State != "running" || len(g.Disks) != 1 || g.Cards[0].MAC != "bc:24:11:00:00:01" {
		t.Errorf("db restored: %+v", g)
	}

	// A backup server that does not answer starts no restore.
	b.srv.Update(func(s *pbstest.State) { s.Down = true })
	if _, err := b.machines.RestoreParametersFor(t.Context(), b.cluster.ID, db.ID, backups[0].Attachment, backups[0].TakenAt); err == nil ||
		!strings.HasPrefix(err.Error(), "the backup server lab-metal cannot be reached, so no restore starts from it") {
		t.Errorf("a restore from a server down: %v", err)
	}
}

func TestADeletedGuestIsRestoredAsANewGuestWithAnIdentityOfItsOwn(t *testing.T) {
	t.Parallel()
	b := newBackupsFixture(t)
	app := b.createGuest(t, proxmox.VirtualMachine, "app", "lab-2")
	if _, report := b.setUp(t, 0, BackupJobInput{Name: "app", Covers: CoversGuests, Guests: []int64{app.ID}}); report.State != changes.Succeeded {
		t.Fatalf("set up: %+v", report.Steps)
	}
	if _, report := b.previewAndRun(t, BackUpNowKind, b.jobChoice(t, b.job(t, "app").ID)); report.State != changes.Succeeded {
		t.Fatalf("back up now: %+v", report.Steps)
	}
	b.observeOnce(t)
	backups, _ := b.machines.GuestBackups(t.Context(), b.cluster.ID, app.ID)
	if len(backups) != 1 || !backups[0].Built {
		t.Fatalf("app's backups: %+v", backups)
	}
	original, _ := b.pc.Guest(102)

	// Deleting app takes it out of its job, which named it alone.
	if _, report := b.previewAndRun(t, DeleteGuestKind, DeleteGuestParameters{Machine: app.ID, RequestedBy: b.grace}); report.State != changes.Succeeded {
		t.Fatalf("delete app: %+v", report.Steps)
	}
	if len(b.view(t).Jobs) != 0 || len(b.pc.State().BackupJobs) != 0 {
		t.Errorf("app's job stays: %+v %+v", b.view(t).Jobs, b.pc.State().BackupJobs)
	}
	b.observeOnce(t)
	if v := b.view(t); len(v.Guests) != 1 || v.Guests[0].Exists || !v.Guests[0].Built {
		t.Errorf("the guests with backups: %+v", v.Guests)
	}

	p, err := b.machines.RestoreAsNewParametersFor(t.Context(), b.grace, b.cluster.ID, app.ID, backups[0].Attachment, backups[0].TakenAt, "app2", 1, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Member != "lab-2" || p.Storage != "local-lvm" || !p.Address.IsValid() {
		t.Errorf("the parameters: %+v", p)
	}
	preview, report := b.previewAndRun(t, RestoreAsNewKind, p)
	want := []string{
		"Restore the virtual machine app from its backup of " + backups[0].TakenText() + " on lab-metal as app2 on lab-2, its disks onto local-lvm; " +
			"the new guest's card, on vmbr0 in VLAN 20, gets a new MAC address and " + p.Address.String() + "/24",
		"Give app2 a new identity through cloud-init, from a seed Lanvoy makes: its name, " + p.Address.String() + "/24, Lanvoy's own key, a host key Lanvoy makes and a new machine ID; " +
			"start it, holding its console, and wait up to 2 seconds until Lanvoy signs in with that host key and cloud-init has finished",
		"Take app2's seed out of it and delete it from lab-2, since it holds the private half of app2's host key",
		"Add the company's 1 emergency key to the account emergency, with administrator rights, on app2",
		"Read the cluster office again, with its members",
	}
	if got := stepNames(preview.Steps); !slices.Equal(got, want) {
		t.Errorf("steps:\n got %q\nwant %q", got, want)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("restore as new: %+v", report.Steps)
	}
	id, err := b.machines.guestNamed(t.Context(), b.cluster.ID, "app2")
	if err != nil || id == 0 {
		t.Fatalf("the restored guest is not recorded: %v", err)
	}
	restored, err := b.machines.Machine(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	g, _ := b.pc.Guest(restored.Cluster.Guest.ID)
	if restored.ID == app.ID || restored.State != Built || restored.Address != p.Address.String() || g.UUID == original.UUID || g.Cards[0].MAC == original.Cards[0].MAC {
		t.Errorf("the restored guest: %+v, on the cluster %+v", restored, g)
	}
	restore := slices.IndexFunc(b.pc.Sent(), func(s proxmoxtest.Sent) bool { return s.Path == "/nodes/lab-2/qemu" && s.Form.Get("archive") != "" })
	if restore < 0 || b.pc.Sent()[restore].Form.Get("unique") != "1" || b.pc.Sent()[restore].Form.Get("archive") != backups[0].Volume() {
		t.Errorf("the restore asked: %+v", b.pc.Sent())
	}
}

func TestOnlyAGuestLanvoyBuiltIsRestoredAsNew(t *testing.T) {
	t.Parallel()
	b := newBackupsFixture(t)
	db := b.guest(t, 100)
	if _, report := b.setUp(t, 0, BackupJobInput{Name: "db", Covers: CoversGuests, Guests: []int64{db.ID}}); report.State != changes.Succeeded {
		t.Fatalf("set up: %+v", report.Steps)
	}
	if _, report := b.previewAndRun(t, BackUpNowKind, b.jobChoice(t, b.job(t, "db").ID)); report.State != changes.Succeeded {
		t.Fatalf("back up now: %+v", report.Steps)
	}
	b.observeOnce(t)
	backups, _ := b.machines.GuestBackups(t.Context(), b.cluster.ID, db.ID)
	if len(backups) != 1 {
		t.Fatalf("db's backups: %+v", backups)
	}
	if _, err := b.machines.RestoreAsNewParametersFor(t.Context(), b.grace, b.cluster.ID, db.ID, backups[0].Attachment, backups[0].TakenAt, "db2", 1, "", ""); err == nil ||
		err.Error() != "Lanvoy restores as new only the guests it built, whose systems take a new identity from it; db is not one" {
		t.Errorf("db, adopted: %v", err)
	}
}

func TestASchedulesRunsAndGapsFollowItsDays(t *testing.T) {
	t.Parallel()
	j := BackupJob{Days: []string{"mon", "wed", "fri"}, At: "01:30", TimeZone: "Europe/Bucharest"}
	if got := j.calendar(); got != "mon,wed,fri 01:30" {
		t.Errorf("calendar: %q", got)
	}
	if got := j.ScheduleText(); got != "on Monday, Wednesday and Friday at 01:30 (Europe/Bucharest)" {
		t.Errorf("text: %q", got)
	}
	if got := j.LongestGap(); got != 72*time.Hour {
		t.Errorf("gap: %s", got)
	}
	loc, _ := time.LoadLocation("Europe/Bucharest")
	// Tuesday 1 December 2026, noon in Bucharest.
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, loc)
	if got := j.LastRun(now); !got.Equal(time.Date(2026, 11, 30, 1, 30, 0, 0, loc)) {
		t.Errorf("last run: %s", got)
	}
	if got := j.NextRun(now); !got.Equal(time.Date(2026, 12, 2, 1, 30, 0, 0, loc)) {
		t.Errorf("next run: %s", got)
	}
	j.Days = []string{"mon", "tue", "wed", "sat"}
	if got := j.calendar(); got != "mon..wed,sat 01:30" {
		t.Errorf("calendar: %q", got)
	}
	j.Days = slices.Clone(Weekdays)
	if got := j.calendar(); got != "01:30" || j.LongestGap() != 24*time.Hour {
		t.Errorf("every day: %q, %s", got, j.LongestGap())
	}
}
