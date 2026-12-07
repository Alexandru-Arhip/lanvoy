package proxmox

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// BackupServerType is how the storage configuration names a Proxmox Backup
// Server's datastore.
const BackupServerType = "pbs"

// BackupServerPort is where a backup server answers unless told otherwise.
const BackupServerPort = 8007

// BackupStorage is a backup server's datastore as a storage of the cluster:
// the server, by host name or address, and port, the datastore, the API
// token every member signs in with and its secret, the fingerprint of the
// certificate the server shows, and the key that encrypts backups before
// they leave the cluster, as Proxmox Backup Server's key file holds it.
type BackupStorage struct {
	Name          string
	Server        string
	Port          int
	Datastore     string
	Username      string
	Password      string
	Fingerprint   string
	EncryptionKey []byte
}

// ScanBackupServer has a member list the datastores a backup server lets
// the token username back up to, which proves the member reaches the
// server, trusts its certificate by fingerprint, and the server takes the
// token.
func (c *Client) ScanBackupServer(ctx context.Context, node, server string, port int, username, password, fingerprint string) ([]string, error) {
	q := url.Values{"server": {server}, "username": {username}, "password": {password}, "fingerprint": {fingerprint}}
	if port != 0 && port != BackupServerPort {
		q.Set("port", strconv.Itoa(port))
	}
	var entries []struct {
		Store string `json:"store"`
	}
	if err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/scan/pbs?"+q.Encode(), &entries); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Store)
	}
	return out, nil
}

// AddBackupStorage adds a backup server's datastore to the cluster as a
// storage for backups, on every member, encrypted with its key.
func (c *Client) AddBackupStorage(ctx context.Context, b BackupStorage) error {
	form := url.Values{
		"storage": {b.Name}, "type": {BackupServerType}, "server": {b.Server}, "datastore": {b.Datastore},
		"username": {b.Username}, "password": {b.Password}, "fingerprint": {b.Fingerprint},
		"encryption-key": {string(b.EncryptionKey)}, "content": {"backup"},
	}
	if b.Port != 0 && b.Port != BackupServerPort {
		form.Set("port", strconv.Itoa(b.Port))
	}
	return c.send(ctx, http.MethodPost, "/storage", form, nil)
}

// SnapshotMode backs a guest up while it runs: a virtual machine through
// QEMU, a container through a snapshot of its storage, or else, on storage
// that takes none, suspended for a moment, as Proxmox VE falls back to.
const SnapshotMode = "snapshot"

// BackupJob is one backup job of the cluster, which each member's scheduler
// runs at its schedule, a calendar event, for its own guests: every guest
// when All, only those on Node when Node is set, or else the Guests listed,
// by ID, or those of a resource pool. Its backups go to Storage, with Notes,
// a template of the notes each takes. Prune says whether it prunes backups
// after a run, which Proxmox VE does by the storage's retention;
// RepeatMissed, whether a run missed while its member was off runs once it
// is back. NextRun is when it runs next, as the cluster lists it.
type BackupJob struct {
	ID           string
	Schedule     string
	Storage      string
	Mode         string
	Notes        string
	Comment      string
	All          bool
	Node         string
	Guests       []int
	Pool         string
	Enabled      bool
	Prune        bool
	RepeatMissed bool
	NextRun      time.Time
}

// BackupJobs reads the cluster's backup jobs.
func (c *Client) BackupJobs(ctx context.Context) ([]BackupJob, error) {
	var entries []struct {
		ID           string `json:"id"`
		Schedule     string `json:"schedule"`
		Storage      string `json:"storage"`
		Mode         string `json:"mode"`
		Notes        string `json:"notes-template"`
		Comment      string `json:"comment"`
		All          int    `json:"all"`
		Node         string `json:"node"`
		VMID         string `json:"vmid"`
		Pool         string `json:"pool"`
		Enabled      *int   `json:"enabled"`
		Remove       *int   `json:"remove"`
		RepeatMissed int    `json:"repeat-missed"`
		NextRun      int64  `json:"next-run"`
	}
	if err := c.get(ctx, "/cluster/backup", &entries); err != nil {
		return nil, err
	}
	jobs := make([]BackupJob, 0, len(entries))
	for _, e := range entries {
		j := BackupJob{
			ID: e.ID, Schedule: e.Schedule, Storage: e.Storage, Mode: e.Mode, Notes: e.Notes, Comment: e.Comment, All: e.All == 1,
			Node: e.Node, Pool: e.Pool, Enabled: e.Enabled == nil || *e.Enabled == 1, Prune: e.Remove == nil || *e.Remove == 1,
			RepeatMissed: e.RepeatMissed == 1,
		}
		for _, id := range strings.Split(e.VMID, ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(id)); err == nil {
				j.Guests = append(j.Guests, n)
			}
		}
		if e.NextRun > 0 {
			j.NextRun = time.Unix(e.NextRun, 0)
		}
		jobs = append(jobs, j)
	}
	slices.SortFunc(jobs, func(a, b BackupJob) int { return strings.Compare(a.ID, b.ID) })
	return jobs, nil
}

// guestList writes guests' IDs as the API takes them.
func guestList(guests []int) string {
	ids := make([]string, len(guests))
	for i, id := range guests {
		ids[i] = strconv.Itoa(id)
	}
	return strings.Join(ids, ",")
}

// jobForm is the form a job is created or changed with: what it covers,
// with what it leaves out deleted, when changing it.
func jobForm(j BackupJob, changing bool) url.Values {
	form := url.Values{
		"schedule": {j.Schedule}, "storage": {j.Storage}, "mode": {j.Mode}, "notes-template": {j.Notes},
		"enabled": {strconv.Itoa(flag(j.Enabled))}, "remove": {strconv.Itoa(flag(j.Prune))}, "repeat-missed": {strconv.Itoa(flag(j.RepeatMissed))},
	}
	if j.Comment != "" {
		form.Set("comment", j.Comment)
	}
	var deleted []string
	switch {
	case j.All:
		form.Set("all", "1")
		deleted = append(deleted, "vmid", "pool")
	default:
		form.Set("vmid", guestList(j.Guests))
		deleted = append(deleted, "all", "pool")
	}
	if j.Node != "" {
		form.Set("node", j.Node)
	} else {
		deleted = append(deleted, "node")
	}
	if changing {
		form.Set("delete", strings.Join(deleted, ","))
	}
	return form
}

// CreateBackupJob creates a backup job with the ID it is given.
func (c *Client) CreateBackupJob(ctx context.Context, j BackupJob) error {
	form := jobForm(j, false)
	form.Set("id", j.ID)
	return c.send(ctx, http.MethodPost, "/cluster/backup", form, nil)
}

// SetBackupJob changes a backup job to what it is given.
func (c *Client) SetBackupJob(ctx context.Context, j BackupJob) error {
	return c.send(ctx, http.MethodPut, "/cluster/backup/"+url.PathEscape(j.ID), jobForm(j, true), nil)
}

// DeleteBackupJob deletes a backup job; one already gone, which Proxmox VE
// answers with "No such job", is no error.
func (c *Client) DeleteBackupJob(ctx context.Context, id string) error {
	err := c.send(ctx, http.MethodDelete, "/cluster/backup/"+url.PathEscape(id), url.Values{}, nil)
	var refused *Error
	if errors.As(err, &refused) && strings.Contains(refused.Message, "No such job") {
		return nil
	}
	return err
}

// BackUp backs up guests of a member at once, with a job's storage, mode
// and notes, without pruning, and waits until the task ends. It returns the
// task's UPID, as does a TaskError when the task ends in failure.
func (c *Client) BackUp(ctx context.Context, node string, j BackupJob, guests []int) (string, error) {
	form := url.Values{
		"vmid": {guestList(guests)}, "storage": {j.Storage}, "mode": {j.Mode}, "notes-template": {j.Notes}, "remove": {"0"},
	}
	var upid string
	err := c.send(ctx, http.MethodPost, "/nodes/"+url.PathEscape(node)+"/vzdump", form, &upid)
	var failed *TaskError
	if errors.As(err, &failed) {
		upid = failed.UPID
	}
	return upid, err
}

// Task is one task a member ran or runs: its kind, such as vzdump, the ID
// it names, such as a guest's, who started it, when, and, once it ended,
// when, with its exit status.
type Task struct {
	UPID   string
	Node   string
	Type   string
	ID     string
	User   string
	Start  time.Time
	End    time.Time
	Status string
}

// Running reports whether the task has not ended.
func (t Task) Running() bool { return t.End.IsZero() }

// Tasks lists a member's tasks of a kind started since a time, running or
// ended, the most recent first.
func (c *Client) Tasks(ctx context.Context, node, kind string, since time.Time) ([]Task, error) {
	var entries []struct {
		UPID      string `json:"upid"`
		Node      string `json:"node"`
		Type      string `json:"type"`
		ID        string `json:"id"`
		User      string `json:"user"`
		StartTime int64  `json:"starttime"`
		EndTime   int64  `json:"endtime"`
		Status    string `json:"status"`
	}
	q := url.Values{"typefilter": {kind}, "source": {"all"}, "limit": {"1000"}, "since": {strconv.FormatInt(since.Unix(), 10)}}
	if err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/tasks?"+q.Encode(), &entries); err != nil {
		return nil, err
	}
	tasks := make([]Task, 0, len(entries))
	for _, e := range entries {
		t := Task{UPID: e.UPID, Node: e.Node, Type: e.Type, ID: e.ID, User: e.User, Start: time.Unix(e.StartTime, 0)}
		if e.EndTime > 0 {
			t.End, t.Status = time.Unix(e.EndTime, 0), e.Status
		}
		tasks = append(tasks, t)
	}
	slices.SortFunc(tasks, func(a, b Task) int { return b.Start.Compare(a.Start) })
	return tasks, nil
}

// logPage is how many lines of a task's log one request reads.
const logPage = 1000

// TaskLog reads a task's log, at most limit lines from its start.
func (c *Client) TaskLog(ctx context.Context, node, upid string, limit int) ([]string, error) {
	var out []string
	for len(out) < limit {
		var lines []struct {
			N int    `json:"n"`
			T string `json:"t"`
		}
		n := min(logPage, limit-len(out))
		q := url.Values{"start": {strconv.Itoa(len(out))}, "limit": {strconv.Itoa(n)}}
		if err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/tasks/"+url.PathEscape(upid)+"/log?"+q.Encode(), &lines); err != nil {
			return nil, err
		}
		for _, l := range lines {
			out = append(out, l.T)
		}
		if len(lines) < n {
			break
		}
	}
	return out, nil
}

// GuestBackup is one guest's result in a backup task: its ID, its kind,
// once the task started it, and whether its backup finished, or why it
// failed.
type GuestBackup struct {
	ID     int
	Kind   string
	OK     bool
	Reason string
}

// BackupLog is what a backup task's log says: the vzdump command it ran,
// which names the job's settings, each guest's result, and the task's own
// error when it failed outside any guest.
type BackupLog struct {
	Command string
	Guests  []GuestBackup
	Error   string
}

var (
	backupStarted  = regexp.MustCompile(`^INFO: Starting Backup of VM (\d+) \((qemu|lxc)\)`)
	backupFinished = regexp.MustCompile(`^INFO: Finished Backup of VM (\d+) `)
	backupFailed   = regexp.MustCompile(`^ERROR: Backup of VM (\d+) failed - (.*)$`)
)

// ParseBackupLog reads a backup task's log, as vzdump writes it.
func ParseBackupLog(lines []string) BackupLog {
	var b BackupLog
	guest := func(id string) *GuestBackup {
		n, _ := strconv.Atoi(id)
		for i := range b.Guests {
			if b.Guests[i].ID == n {
				return &b.Guests[i]
			}
		}
		b.Guests = append(b.Guests, GuestBackup{ID: n})
		return &b.Guests[len(b.Guests)-1]
	}
	for _, line := range lines {
		line = strings.TrimRight(line, " ")
		if cmd, ok := strings.CutPrefix(line, "INFO: starting new backup job: "); ok && b.Command == "" {
			b.Command = cmd
			continue
		}
		if m := backupStarted.FindStringSubmatch(line); m != nil {
			guest(m[1]).Kind = m[2]
			continue
		}
		if m := backupFinished.FindStringSubmatch(line); m != nil {
			guest(m[1]).OK = true
			continue
		}
		if m := backupFailed.FindStringSubmatch(line); m != nil {
			g := guest(m[1])
			g.OK, g.Reason = false, m[2]
			continue
		}
		if why, ok := strings.CutPrefix(line, "TASK ERROR: "); ok && why != "job errors" {
			b.Error = why
		}
	}
	return b
}

// BackupVolume names a backup of a guest on a backup server's storage, as
// Proxmox VE lists it: vm or ct, its ID, and when it was taken, in UTC.
func BackupVolume(storage, kind string, id int, taken time.Time) string {
	kindName := "vm"
	if kind == Container {
		kindName = "ct"
	}
	return storage + ":backup/" + kindName + "/" + strconv.Itoa(id) + "/" + taken.UTC().Format("2006-01-02T15:04:05Z")
}

// Restore restores a backup volume as the guest id of a kind on a member,
// its disks on storage, and waits until it has: over that guest, which
// Proxmox VE requires to be stopped, or as a new guest, whose cards take new
// MAC addresses.
func (c *Client) Restore(ctx context.Context, node, kind string, id int, volume, storage string, over bool) error {
	form := url.Values{"vmid": {strconv.Itoa(id)}, "storage": {storage}}
	if kind == Container {
		form.Set("ostemplate", volume)
		form.Set("restore", "1")
	} else {
		form.Set("archive", volume)
	}
	if over {
		form.Set("force", "1")
	} else {
		form.Set("unique", "1")
	}
	return c.send(ctx, http.MethodPost, "/nodes/"+url.PathEscape(node)+"/"+kind, form, nil)
}
