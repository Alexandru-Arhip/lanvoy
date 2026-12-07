package proxmox_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox/proxmoxtest"
)

// withBackupStorage is a member with a virtual machine and a container, and
// the storage backups, a backup server's datastore, whose writes land in
// sent.
func withBackupStorage(t *testing.T, sent *[]proxmoxtest.BackupWrite) (*proxmoxtest.Cluster, *proxmox.Client) {
	t.Helper()
	state := twoMembers()
	state.Members[0].Online = true
	state.BackupScan = func(string, int, string, string, string) ([]string, error) { return []string{"office"}, nil }
	state.BackupTo = func(b proxmoxtest.BackupWrite) error {
		*sent = append(*sent, b)
		return nil
	}
	c := proxmoxtest.New(t, state)
	cl := client(t, c)
	cl.SetTaskPoll(time.Millisecond)
	if err := cl.AddBackupStorage(t.Context(), proxmox.BackupStorage{Name: "backups", Server: "192.168.150.30", Datastore: "office",
		Username: "lanvoy-office@pbs!backup", Password: "secret", Fingerprint: strings.Repeat("ab:", 31) + "ab"}); err != nil {
		t.Fatal(err)
	}
	return c, cl
}

func TestABackupJobIsCreatedChangedAndDeleted(t *testing.T) {
	var sent []proxmoxtest.BackupWrite
	c, cl := withBackupStorage(t, &sent)
	ctx := t.Context()
	job := proxmox.BackupJob{ID: "lanvoy-3", Schedule: "mon..fri 01:00", Storage: "backups", Mode: proxmox.SnapshotMode,
		Notes: "{{guestname}}, Lanvoy backup job 3", Comment: "Lanvoy: nightly", Guests: []int{100, 101}, Enabled: true, RepeatMissed: true}
	if err := cl.CreateBackupJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	jobs, err := cl.BackupJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].ID != job.ID || jobs[0].Schedule != job.Schedule || jobs[0].Storage != "backups" || jobs[0].Notes != job.Notes ||
		!slices.Equal(jobs[0].Guests, []int{100, 101}) || jobs[0].All || !jobs[0].Enabled || jobs[0].Prune || !jobs[0].RepeatMissed {
		t.Fatalf("the job as read: %+v", jobs)
	}

	// Every guest on one member, in place of the two chosen.
	job.Guests, job.All, job.Node = nil, true, "pve-1"
	if err := cl.SetBackupJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	jobs, err = cl.BackupJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || !jobs[0].All || jobs[0].Node != "pve-1" || len(jobs[0].Guests) != 0 {
		t.Fatalf("the job changed: %+v", jobs)
	}
	if err := cl.DeleteBackupJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := cl.DeleteBackupJob(ctx, job.ID); err != nil {
		t.Errorf("a job deleted already: %v", err)
	}
	if len(c.State().BackupJobs) != 0 {
		t.Errorf("jobs left: %+v", c.State().BackupJobs)
	}
}

func TestAJobRunsOnItsScheduleAndItsTaskLogsEachGuestsResult(t *testing.T) {
	var sent []proxmoxtest.BackupWrite
	c, cl := withBackupStorage(t, &sent)
	c.Update(func(s *proxmoxtest.State) { s.FailBackups = map[int]string{101: "guest is locked"} })
	ctx := t.Context()
	job := proxmox.BackupJob{ID: "lanvoy-3", Schedule: "mon..fri 01:00", Storage: "backups", Mode: proxmox.SnapshotMode,
		Notes: "{{guestname}}, Lanvoy backup job 3", All: true, Enabled: true}
	if err := cl.CreateBackupJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	monday := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	c.RunScheduled(monday.Add(-24 * time.Hour)) // A Sunday: not due.
	c.RunScheduled(monday)
	tasks, err := cl.Tasks(ctx, "pve-1", "vzdump", monday.Add(-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks: %+v", tasks)
	}
	task := tasks[0]
	if task.User != "root@pam" || !task.Start.Equal(monday) || task.Running() || task.Status != "job errors" || task.Type != "vzdump" {
		t.Errorf("the scheduled run: %+v", task)
	}
	lines, err := cl.TaskLog(ctx, "pve-1", task.UPID, 10000)
	if err != nil {
		t.Fatal(err)
	}
	log := proxmox.ParseBackupLog(lines)
	if !strings.Contains(log.Command, "--notes-template '{{guestname}}, Lanvoy backup job 3'") {
		t.Errorf("the command: %q", log.Command)
	}
	want := []proxmox.GuestBackup{{ID: 100, Kind: proxmox.VirtualMachine, OK: true}, {ID: 101, Kind: proxmox.Container, Reason: "guest is locked"}}
	if !slices.Equal(log.Guests, want) {
		t.Errorf("guests: %+v, want %+v", log.Guests, want)
	}
	if len(sent) != 1 || sent[0].ID != "100" || sent[0].Kind != "vm" || sent[0].Notes != "db, Lanvoy backup job 3" || sent[0].Datastore != "office" ||
		sent[0].Username != "lanvoy-office@pbs!backup" || !sent[0].At.Equal(monday) {
		t.Errorf("sent to the server: %+v", sent)
	}

	// At once, for one guest: the task's UPID comes back either way.
	upid, err := cl.BackUp(ctx, "pve-1", job, []int{100})
	if err != nil || !strings.Contains(upid, ":vzdump:100:") {
		t.Errorf("a backup at once: %q, %v", upid, err)
	}
	upid, err = cl.BackUp(ctx, "pve-1", job, []int{101})
	var failed *proxmox.TaskError
	if !errors.As(err, &failed) || upid == "" || upid != failed.UPID || !strings.Contains(err.Error(), "guest is locked") {
		t.Errorf("a failed backup at once: %q, %v", upid, err)
	}
}

func TestABackupIsRestoredAsANewGuestAndOverItsGuest(t *testing.T) {
	var sent []proxmoxtest.BackupWrite
	c, cl := withBackupStorage(t, &sent)
	ctx := t.Context()
	at := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	c.SetClock(func() time.Time { return at })
	job := proxmox.BackupJob{Storage: "backups", Mode: proxmox.SnapshotMode, Notes: "{{guestname}}"}
	if _, err := cl.BackUp(ctx, "pve-1", job, []int{101}); err != nil {
		t.Fatal(err)
	}
	volume := proxmox.BackupVolume("backups", proxmox.Container, 101, at)
	if volume != "backups:backup/ct/101/2026-12-07T01:00:00Z" {
		t.Fatalf("volume: %s", volume)
	}
	original, _ := c.Guest(101)
	if err := cl.Restore(ctx, "pve-1", proxmox.Container, 102, volume, "local-lvm", false); err != nil {
		t.Fatal(err)
	}
	restored, ok := c.Guest(102)
	if !ok || restored.Name != "web" || restored.State != "stopped" || restored.Cards[0].MAC == original.Cards[0].MAC || restored.UID == original.UID ||
		restored.Disks[0].Storage != "local-lvm" {
		t.Errorf("restored as new: %+v", restored)
	}

	// Over the guest: refused while it runs, then done once it is stopped.
	if err := cl.Restore(ctx, "pve-1", proxmox.Container, 101, volume, "local-lvm", true); err == nil || !strings.Contains(err.Error(), "running") {
		t.Errorf("a restore over a running guest: %v", err)
	}
	if err := cl.Power(ctx, "pve-1", proxmox.Container, 101, proxmox.Stop, nil); err != nil {
		t.Fatal(err)
	}
	if err := cl.Restore(ctx, "pve-1", proxmox.Container, 101, volume, "local-lvm", true); err != nil {
		t.Fatal(err)
	}
	over, _ := c.Guest(101)
	if over.Cards[0].MAC != original.Cards[0].MAC || over.UID != original.UID || over.State != "stopped" || over.Disks[0].Volume == original.Disks[0].Volume {
		t.Errorf("restored over: %+v", over)
	}
}

func TestABackupLogIsReadAsVzdumpWritesIt(t *testing.T) {
	// The end of a run on lab-pve that backed up 9000 and could not find 9999.
	lines := []string{
		"INFO: starting new backup job: vzdump 9000 9999 --mode snapshot --node lab-pve --storage lab-pve --remove 0 --notes-template '{{guestname}}, Lanvoy backup job 1'",
		"INFO: Starting Backup of VM 9000 (lxc)",
		"INFO: Backup started at 2026-12-06 19:39:53",
		"INFO: Starting backup: ct/9000/2026-12-06T19:39:53Z    ",
		"INFO: Duration: 1.63s    ",
		"INFO: adding notes to backup",
		"INFO: Finished Backup of VM 9000 (00:00:05)",
		"INFO: Backup finished at 2026-12-06 19:39:58",
		"ERROR: Backup of VM 9999 failed - unable to find VM '9999'",
		"INFO: Failed at 2026-12-06 19:39:58",
		"INFO: Backup job finished with errors",
		"",
		"TASK ERROR: job errors",
	}
	got := proxmox.ParseBackupLog(lines)
	want := []proxmox.GuestBackup{{ID: 9000, Kind: proxmox.Container, OK: true}, {ID: 9999, Reason: "unable to find VM '9999'"}}
	if !slices.Equal(got.Guests, want) || got.Error != "" || !strings.HasPrefix(got.Command, "vzdump 9000 9999 ") {
		t.Errorf("read: %+v", got)
	}
	// A run that fails before any guest says why.
	got = proxmox.ParseBackupLog([]string{"TASK ERROR: could not activate storage 'backups': pbs-error"})
	if got.Error != "could not activate storage 'backups': pbs-error" || len(got.Guests) != 0 {
		t.Errorf("a run that failed outright: %+v", got)
	}
}
