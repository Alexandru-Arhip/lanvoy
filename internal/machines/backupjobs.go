package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/pbs"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// The actions of backups, as design/features/storage-and-backups.md
// describes them, each a change.
const (
	SetBackupJobKind    = "set-backup-job"
	DeleteBackupJobKind = "delete-backup-job"
	BackUpNowKind       = "back-up-now"
	SetRetentionKind    = "set-backup-retention"
)

// What a backup job covers: every guest of its cluster, every guest on one
// member, or the guests chosen.
const (
	CoversAll    = "all"
	CoversMember = "member"
	CoversGuests = "guests"
)

const (
	// DefaultBackupAt is when a job runs unless told otherwise.
	DefaultBackupAt = "01:00"
	// pruneSchedule is when a datastore's prune job runs.
	pruneSchedule = "daily"
	// maxJobName bounds a job's name.
	maxJobName = 64
)

// The retention Lanvoy suggests, as design/features/storage-and-backups.md
// gives it.
const (
	SuggestedDaily   = 7
	SuggestedWeekly  = 4
	SuggestedMonthly = 6
)

// Weekdays are the days of the week as Proxmox VE's calendar events name
// them, from Monday.
var Weekdays = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

var dayWords = map[string]string{
	"mon": "Monday", "tue": "Tuesday", "wed": "Wednesday", "thu": "Thursday", "fri": "Friday", "sat": "Saturday", "sun": "Sunday",
}

// timeOfDay is a time a job may run at.
var timeOfDay = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// BackupJob is a backup job Lanvoy keeps on a cluster: its name, the
// backup server's storage it backs up to, its schedule, on the days of the
// week named, at a time of day in its members' time zone, and the guests it
// covers. WrittenAt is when Lanvoy last wrote it to the cluster, zero until
// it has; MissedAt, a run no member started, or that came while Lanvoy could
// not reach the backup server, with why, zero once a run backed up every
// guest it covers.
type BackupJob struct {
	ID          int64
	Cluster     int64
	ClusterName string
	Attachment  int64
	Server      int64
	ServerName  string
	Storage     string
	Name        string
	Days        []string
	At          string
	TimeZone    string
	Covers      string
	Member      string
	Guests      []int
	CreatedAt   time.Time
	WrittenAt   time.Time
	MissedAt    time.Time
	MissedWhy   string
}

// clusterJobID is the job's ID on its cluster.
func (j BackupJob) clusterJobID() string { return backupJobID(j.ID) }

func backupJobID(id int64) string { return fmt.Sprintf("lanvoy-%d", id) }

// notes is the template of the notes each of the job's backups takes, which
// names the job, so its backups and its runs' logs tell it.
func (j BackupJob) notes() string { return jobNotes(j.ID) }

func jobNotes(id int64) string { return fmt.Sprintf("{{guestname}}, Lanvoy backup job %d", id) }

// jobNamed finds the job a backup's notes, or a backup task's command,
// name; zero for none.
var jobNamed = regexp.MustCompile(`Lanvoy backup job (\d+)`)

func namedJob(text string) int64 {
	m := jobNamed.FindStringSubmatch(text)
	if m == nil {
		return 0
	}
	id, _ := strconv.ParseInt(m[1], 10, 64)
	return id
}

// dayIndex is a day's place in the week, from Monday; -1 for none.
func dayIndex(day string) int { return slices.Index(Weekdays, day) }

// dayRuns groups days, in the week's order, into runs of days that follow
// each other.
func dayRuns(days []string) [][]string {
	var sorted []string
	for _, d := range Weekdays {
		if slices.Contains(days, d) {
			sorted = append(sorted, d)
		}
	}
	var runs [][]string
	for _, d := range sorted {
		if n := len(runs); n > 0 && dayIndex(runs[n-1][len(runs[n-1])-1]) == dayIndex(d)-1 {
			runs[n-1] = append(runs[n-1], d)
			continue
		}
		runs = append(runs, []string{d})
	}
	return runs
}

// calendar is the job's schedule as Proxmox VE's calendar event: its days,
// with three or more that follow each other as a range, then its time; the
// time alone for every day.
func (j BackupJob) calendar() string {
	if len(j.Days) == len(Weekdays) {
		return j.At
	}
	var parts []string
	for _, run := range dayRuns(j.Days) {
		if len(run) >= 3 {
			parts = append(parts, run[0]+".."+run[len(run)-1])
			continue
		}
		parts = append(parts, run...)
	}
	return strings.Join(parts, ",") + " " + j.At
}

// ScheduleText says when the job runs, as people say it.
func (j BackupJob) ScheduleText() string {
	zone := ""
	if j.TimeZone != "" {
		zone = " (" + j.TimeZone + ")"
	}
	if len(j.Days) == len(Weekdays) {
		return "every day at " + j.At + zone
	}
	var parts []string
	for _, run := range dayRuns(j.Days) {
		if len(run) >= 3 {
			parts = append(parts, dayWords[run[0]]+" to "+dayWords[run[len(run)-1]])
			continue
		}
		for _, d := range run {
			parts = append(parts, dayWords[d])
		}
	}
	return "on " + joinNames(parts) + " at " + j.At + zone
}

// location is the job's time zone; UTC for one Lanvoy cannot load.
func (j BackupJob) location() *time.Location {
	if loc, err := time.LoadLocation(j.TimeZone); err == nil {
		return loc
	}
	return time.UTC
}

// LastRun is when the job last ran by its schedule at or before a time.
func (j BackupJob) LastRun(before time.Time) time.Time {
	loc := j.location()
	at, _ := time.Parse("15:04", j.At)
	local := before.In(loc)
	for d := range 8 {
		day := local.AddDate(0, 0, -d)
		t := time.Date(day.Year(), day.Month(), day.Day(), at.Hour(), at.Minute(), 0, 0, loc)
		weekday := Weekdays[(int(t.Weekday())+6)%7]
		if !t.After(before) && slices.Contains(j.Days, weekday) {
			return t
		}
	}
	return time.Time{}
}

// NextRun is when the job runs next by its schedule after a time.
func (j BackupJob) NextRun(after time.Time) time.Time {
	loc := j.location()
	at, _ := time.Parse("15:04", j.At)
	local := after.In(loc)
	for d := range 8 {
		day := local.AddDate(0, 0, d)
		t := time.Date(day.Year(), day.Month(), day.Day(), at.Hour(), at.Minute(), 0, 0, loc)
		weekday := Weekdays[(int(t.Weekday())+6)%7]
		if t.After(after) && slices.Contains(j.Days, weekday) {
			return t
		}
	}
	return time.Time{}
}

// LongestGap is the longest time between two runs of the job.
func (j BackupJob) LongestGap() time.Duration {
	var idx []int
	for _, d := range j.Days {
		if i := dayIndex(d); i >= 0 {
			idx = append(idx, i)
		}
	}
	slices.Sort(idx)
	idx = slices.Compact(idx)
	if len(idx) == 0 {
		return 0
	}
	longest := 0
	for i, d := range idx {
		next := idx[(i+1)%len(idx)]
		gap := (next - d + 7) % 7
		if gap == 0 {
			gap = 7
		}
		longest = max(longest, gap)
	}
	return time.Duration(longest) * 24 * time.Hour
}

// proxmoxJob is the job as its cluster keeps it: in snapshot mode, to its
// storage, with notes that name it, pruning nothing, since the backup
// server keeps the retention, and a run missed while its member was off
// run once it is back.
func (j BackupJob) proxmoxJob() proxmox.BackupJob {
	pj := proxmox.BackupJob{ID: j.clusterJobID(), Schedule: j.calendar(), Storage: j.Storage, Mode: proxmox.SnapshotMode, Notes: j.notes(),
		Comment: "Lanvoy: " + j.Name, Enabled: true, RepeatMissed: true}
	switch j.Covers {
	case CoversAll:
		pj.All = true
	case CoversMember:
		pj.All, pj.Node = true, j.Member
	default:
		pj.Guests = slices.Sorted(slices.Values(j.Guests))
	}
	return pj
}

// jobDifferences lists how a job as its cluster keeps it differs from what
// Lanvoy wrote; empty when it does not. Its comment is free to change.
func jobDifferences(want, got proxmox.BackupJob) []string {
	var out []string
	if got.Schedule != want.Schedule {
		out = append(out, fmt.Sprintf("its schedule is %q, not %q", got.Schedule, want.Schedule))
	}
	if got.Storage != want.Storage {
		out = append(out, fmt.Sprintf("it backs up to %s, not %s", got.Storage, want.Storage))
	}
	if got.Mode != want.Mode && got.Mode != "" {
		out = append(out, fmt.Sprintf("its mode is %s, not %s", got.Mode, want.Mode))
	}
	if got.Notes != want.Notes {
		out = append(out, fmt.Sprintf("its notes are %q, not %q", got.Notes, want.Notes))
	}
	if got.All != want.All || got.Node != want.Node || got.Pool != "" ||
		!slices.Equal(slices.Sorted(slices.Values(got.Guests)), slices.Sorted(slices.Values(want.Guests))) {
		out = append(out, "it covers other guests")
	}
	if got.Enabled != want.Enabled {
		out = append(out, "it is switched off")
	}
	if got.Prune != want.Prune {
		out = append(out, "it prunes backups, which the cluster's token may not")
	}
	if got.RepeatMissed != want.RepeatMissed {
		out = append(out, "a run missed while a member was off no longer runs once it is back")
	}
	return out
}

// backupJobs returns the jobs the condition on j, the job, selects.
func (s *Service) backupJobs(ctx context.Context, where string, args ...any) ([]BackupJob, error) {
	rows, err := s.db.Query(ctx, `
		SELECT j.id, j.cluster_id, c.name, j.attachment_id, a.server_id, m.host_name, a.storage, j.name, j.days, j.at, j.time_zone,
		       j.covers, coalesce(j.member, ''), j.guests, j.created_at, j.written_at, j.missed_at, j.missed_why
		FROM live.backup_jobs j
		JOIN live.clusters c ON c.id = j.cluster_id
		JOIN live.backup_attachments a ON a.id = j.attachment_id
		JOIN live.machines m ON m.id = a.server_id
		WHERE `+where+` ORDER BY c.name, j.name, j.id`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BackupJob, error) {
		var j BackupJob
		var written, missed *time.Time
		var guests []int32
		err := row.Scan(&j.ID, &j.Cluster, &j.ClusterName, &j.Attachment, &j.Server, &j.ServerName, &j.Storage, &j.Name, &j.Days, &j.At, &j.TimeZone,
			&j.Covers, &j.Member, &guests, &j.CreatedAt, &written, &missed, &j.MissedWhy)
		for _, g := range guests {
			j.Guests = append(j.Guests, int(g))
		}
		if written != nil {
			j.WrittenAt = *written
		}
		if missed != nil {
			j.MissedAt = *missed
		}
		return j, err
	})
}

// ErrNoBackupJob means a cluster has no backup job of that ID.
var ErrNoBackupJob = errors.New("the cluster has no such backup job")

// backupJob returns one job of a cluster.
func (s *Service) backupJob(ctx context.Context, cluster, id int64) (BackupJob, error) {
	jobs, err := s.backupJobs(ctx, "j.cluster_id = $1 AND j.id = $2", cluster, id)
	if err != nil {
		return BackupJob{}, err
	}
	if len(jobs) == 0 {
		return BackupJob{}, ErrNoBackupJob
	}
	return jobs[0], nil
}

// clusterGuest is a guest of a cluster as the record holds it: its machine,
// its name, what the cluster read of it, and whether Lanvoy built it.
type clusterGuest struct {
	Machine int64
	Name    string
	Guest   Guest
	Built   bool
}

// clusterGuests returns the guests of a cluster, by name.
func (s *Service) clusterGuests(ctx context.Context, q lister, cluster int64) ([]clusterGuest, error) {
	rows, err := q.Query(ctx, `
		SELECT id, host_name, guest, state FROM live.machines
		WHERE cluster_id = $1 AND guest_id IS NOT NULL AND gone_at IS NULL ORDER BY host_name, id`, cluster)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (clusterGuest, error) {
		var g clusterGuest
		var guest *Guest
		var state State
		err := row.Scan(&g.Machine, &g.Name, &guest, &state)
		if guest != nil {
			g.Guest = *guest
		}
		g.Built = state == Built
		return g, err
	})
}

// covered returns the guests a job covers among a cluster's.
func (j BackupJob) covered(guests []clusterGuest) []clusterGuest {
	var out []clusterGuest
	for _, g := range guests {
		switch {
		case j.Covers == CoversAll,
			j.Covers == CoversMember && g.Guest.Node == j.Member,
			j.Covers == CoversGuests && slices.Contains(j.Guests, g.Guest.ID):
			out = append(out, g)
		}
	}
	return out
}

// coverText says what a job covers.
func (j BackupJob) coverText(guests []clusterGuest) string {
	switch j.Covers {
	case CoversAll:
		return "every guest of " + j.ClusterName
	case CoversMember:
		return "every guest on " + j.Member
	}
	var names []string
	for _, id := range j.Guests {
		name := fmt.Sprintf("the guest %d", id)
		if i := slices.IndexFunc(guests, func(g clusterGuest) bool { return g.Guest.ID == id }); i >= 0 {
			name = guests[i].Name
		}
		names = append(names, name)
	}
	return joinNames(names)
}

// keepText says what a datastore keeps of each guest.
func keepText(daily, weekly, monthly int) string {
	var parts []string
	for _, k := range []struct {
		n    int
		what string
	}{{daily, "daily"}, {weekly, "weekly"}, {monthly, "monthly"}} {
		if k.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", k.n, k.what))
		}
	}
	return joinNames(parts) + " backups"
}

// BackupJobInput is a job as an engineer sets it up: its name, the backup
// server it backs up to, by its machine, zero for the one attached to the
// cluster, its days, all when none are given, its time, DefaultBackupAt
// when none is, and what it covers: every guest, those on Member, or the
// guests chosen, by their machines.
type BackupJobInput struct {
	Name   string
	Server int64
	Days   []string
	At     string
	Covers string
	Member string
	Guests []int64
}

// BackupJobParameters set up a job, or change one when Job is set, as
// previewed.
type BackupJobParameters struct {
	Job         int64    `json:"job,omitempty"`
	Cluster     int64    `json:"cluster"`
	ClusterName string   `json:"clusterName"`
	Attachment  int64    `json:"attachment"`
	Server      int64    `json:"server"`
	ServerName  string   `json:"serverName"`
	Storage     string   `json:"storage"`
	Name        string   `json:"name"`
	Days        []string `json:"days"`
	At          string   `json:"at"`
	TimeZone    string   `json:"timeZone"`
	Covers      string   `json:"covers"`
	Member      string   `json:"member,omitempty"`
	Guests      []int    `json:"guests,omitempty"`
	KeepText    string   `json:"keepText"`
	RequestedBy int64    `json:"requestedBy,omitempty"`
}

// job is the job the parameters set up.
func (p BackupJobParameters) job() BackupJob {
	return BackupJob{ID: p.Job, Cluster: p.Cluster, ClusterName: p.ClusterName, Attachment: p.Attachment, Server: p.Server, ServerName: p.ServerName,
		Storage: p.Storage, Name: p.Name, Days: p.Days, At: p.At, TimeZone: p.TimeZone, Covers: p.Covers, Member: p.Member, Guests: p.Guests}
}

// attachedTo returns the backup servers attached to a cluster, attaching
// finished.
func (s *Service) attachedTo(ctx context.Context, cluster int64) ([]BackupAttachment, error) {
	return s.backupAttachments(ctx, "a.cluster_id = $1 AND a.attached_at IS NOT NULL", cluster)
}

// retention reads what an attachment's datastore keeps.
func (s *Service) retention(ctx context.Context, attachment int64) (int, int, int, error) {
	var daily, weekly, monthly int
	err := s.db.QueryRow(ctx, "SELECT keep_daily, keep_weekly, keep_monthly FROM live.backup_attachments WHERE id = $1", attachment).Scan(
		&daily, &weekly, &monthly)
	return daily, weekly, monthly, err
}

// membersZone reads the time zone of a cluster's members, by the first
// online one, which its jobs' times are in.
func (s *Service) membersZone(ctx context.Context, c Cluster) (string, error) {
	client, err := s.clusterClient(ctx, c.ID)
	if err != nil {
		return "", err
	}
	defer client.Close()
	for _, m := range c.Status.Members {
		if !m.Online {
			continue
		}
		loc, err := client.Location(ctx, m.Name)
		if err != nil {
			return "", fmt.Errorf("read the time zone of %s: %w", m.Name, err)
		}
		return loc.String(), nil
	}
	return "", fmt.Errorf("no member of %s is online to tell its time zone", c.Name)
}

// BackupJobParametersFor checks a job an engineer sets up on a cluster, or
// changes, when job is set.
func (s *Service) BackupJobParametersFor(ctx context.Context, cluster, job int64, in BackupJobInput) (BackupJobParameters, error) {
	p := BackupJobParameters{Job: job, Cluster: cluster, Name: strings.TrimSpace(in.Name), Days: in.Days, At: in.At, Covers: in.Covers, Member: in.Member}
	c, err := s.operableCluster(ctx, cluster)
	if err != nil {
		return p, err
	}
	p.ClusterName = c.Name
	if len(p.Days) == 0 {
		p.Days = slices.Clone(Weekdays)
	}
	if p.At == "" {
		p.At = DefaultBackupAt
	}
	switch {
	case p.Name == "" || len(p.Name) > maxJobName:
		return p, fmt.Errorf("a backup job needs a name of at most %d characters", maxJobName)
	case !timeOfDay.MatchString(p.At):
		return p, fmt.Errorf("%q is no time of day, such as 01:00", p.At)
	}
	for _, d := range p.Days {
		if dayIndex(d) < 0 {
			return p, fmt.Errorf("%q is no day of the week; give mon, tue, wed, thu, fri, sat or sun", d)
		}
	}
	p.Days = dayOrder(p.Days)
	var before BackupJob
	if job != 0 {
		if before, err = s.backupJob(ctx, cluster, job); err != nil {
			return p, err
		}
	}
	var taken int64
	if err := s.db.QueryRow(ctx, "SELECT coalesce((SELECT id FROM live.backup_jobs WHERE cluster_id = $1 AND name = $2), 0)", cluster, p.Name).Scan(&taken); err != nil {
		return p, err
	}
	if taken != 0 && taken != job {
		return p, fmt.Errorf("the cluster %s has a backup job called %s already", c.Name, p.Name)
	}
	attached, err := s.attachedTo(ctx, cluster)
	if err != nil {
		return p, err
	}
	server := in.Server
	if server == 0 && job != 0 {
		server = before.Server
	}
	switch i := slices.IndexFunc(attached, func(a BackupAttachment) bool { return a.Server == server }); {
	case len(attached) == 0:
		return p, fmt.Errorf("no backup server is attached to the cluster %s; attach one first", c.Name)
	case server == 0 && len(attached) > 1:
		return p, fmt.Errorf("%d backup servers are attached to the cluster %s; choose one", len(attached), c.Name)
	case server == 0:
		p.Attachment, p.Server, p.Storage = attached[0].ID, attached[0].Server, attached[0].Storage
	case i < 0:
		return p, fmt.Errorf("that backup server is not attached to the cluster %s", c.Name)
	default:
		p.Attachment, p.Server, p.Storage = attached[i].ID, attached[i].Server, attached[i].Storage
	}
	if err := s.db.QueryRow(ctx, "SELECT host_name FROM live.machines WHERE id = $1", p.Server).Scan(&p.ServerName); err != nil {
		return p, err
	}
	daily, weekly, monthly, err := s.retention(ctx, p.Attachment)
	if err != nil {
		return p, err
	}
	p.KeepText = keepText(daily, weekly, monthly)
	guests, err := s.clusterGuests(ctx, s.db, cluster)
	if err != nil {
		return p, err
	}
	switch p.Covers {
	case CoversAll:
		p.Member = ""
	case CoversMember:
		if !slices.ContainsFunc(c.Status.Members, func(m MemberStatus) bool { return m.Name == p.Member }) {
			return p, fmt.Errorf("the cluster %s has no member %q", c.Name, p.Member)
		}
	case CoversGuests:
		p.Member = ""
		if len(in.Guests) == 0 {
			return p, errors.New("choose the guests the job backs up")
		}
		for _, machine := range in.Guests {
			i := slices.IndexFunc(guests, func(g clusterGuest) bool { return g.Machine == machine })
			if i < 0 {
				return p, fmt.Errorf("the machine %d is no guest of the cluster %s", machine, c.Name)
			}
			if !slices.Contains(p.Guests, guests[i].Guest.ID) {
				p.Guests = append(p.Guests, guests[i].Guest.ID)
			}
		}
		slices.Sort(p.Guests)
	default:
		return p, fmt.Errorf("a job covers all guests, those on a member, or the guests chosen; not %q", p.Covers)
	}
	if p.TimeZone, err = s.membersZone(ctx, c); err != nil {
		return p, err
	}
	return p, nil
}

// dayOrder puts days in the week's order, once each.
func dayOrder(days []string) []string {
	var out []string
	for _, d := range Weekdays {
		if slices.Contains(days, d) {
			out = append(out, d)
		}
	}
	return out
}

func (s *Service) setBackupJobAction(raw json.RawMessage) (changes.Action, error) {
	var p BackupJobParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Cluster == 0 || p.Attachment == 0 || p.Name == "" || len(p.Days) == 0 || p.At == "" || p.Covers == "" {
		return nil, errors.New("a backup job needs its cluster, its backup server, its name, its schedule and what it covers")
	}
	return &setBackupJob{s: s, p: p}, nil
}

type setBackupJob struct {
	s *Service
	p BackupJobParameters
}

// backupJobTarget names a cluster's job for the engine's locks, by its name.
func backupJobTarget(cluster int64, name string) string {
	return fmt.Sprintf("backup job:%d:%s", cluster, name)
}

func (a *setBackupJob) Targets() []string { return []string{backupJobTarget(a.p.Cluster, a.p.Name)} }

// ScopeTargets: the cluster, whose guests it backs up.
func (a *setBackupJob) ScopeTargets() []string { return []string{clusterTarget(a.p.Cluster)} }

func (a *setBackupJob) Access() bool { return false }

func (a *setBackupJob) Steps(ctx context.Context) ([]changes.Step, error) {
	if _, err := a.s.operableCluster(ctx, a.p.Cluster); err != nil {
		return nil, err
	}
	guests, err := a.s.clusterGuests(ctx, a.s.db, a.p.Cluster)
	if err != nil {
		return nil, err
	}
	return []changes.Step{&writeJobStep{s: a.s, p: a.p, cover: a.p.job().coverText(guests)}}, nil
}

// writeJobStep keeps the job in the record and writes it to its cluster.
type writeJobStep struct {
	s     *Service
	p     BackupJobParameters
	cover string
}

func (st *writeJobStep) Name() string {
	j := st.p.job()
	verb := "Set up the backup job " + j.Name + " on " + j.ClusterName
	if st.p.Job != 0 {
		verb = "Change the backup job " + j.Name + " on " + j.ClusterName
	}
	return fmt.Sprintf("%s: back up %s to the storage %s, on %s, %s, encrypted with the cluster's key, while the guests run; "+
		"each backup's notes name the job, a run missed while a member was off runs once it is back, "+
		"and the cluster prunes nothing, since %s keeps %s of each guest",
		verb, st.cover, j.Storage, j.ServerName, j.ScheduleText(), j.ServerName, st.p.KeepText)
}

func (st *writeJobStep) Effects() changes.Effects { return changes.Effects{} }

// recorded returns the job the step keeps, by its ID or its name; zero
// when the record has none yet.
func (st *writeJobStep) recorded(ctx context.Context) (int64, error) {
	if st.p.Job != 0 {
		return st.p.Job, nil
	}
	var id int64
	err := st.s.db.QueryRow(ctx, "SELECT coalesce((SELECT id FROM live.backup_jobs WHERE cluster_id = $1 AND name = $2), 0)", st.p.Cluster, st.p.Name).Scan(&id)
	return id, err
}

// Done: the record holds the job as previewed, and its cluster as Lanvoy
// writes it.
func (st *writeJobStep) Done(ctx context.Context) (bool, error) {
	id, err := st.recorded(ctx)
	if err != nil || id == 0 {
		return false, err
	}
	held, err := st.s.backupJob(ctx, st.p.Cluster, id)
	if errors.Is(err, ErrNoBackupJob) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	want := st.p.job()
	want.ID = id
	if held.WrittenAt.IsZero() || held.Attachment != want.Attachment || held.Name != want.Name || !slices.Equal(held.Days, want.Days) ||
		held.At != want.At || held.TimeZone != want.TimeZone || held.Covers != want.Covers || held.Member != want.Member ||
		!slices.Equal(held.Guests, want.Guests) {
		return false, nil
	}
	client, err := st.s.clusterClient(ctx, st.p.Cluster)
	if err != nil {
		return false, err
	}
	defer client.Close()
	jobs, err := client.BackupJobs(ctx)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(jobs, func(j proxmox.BackupJob) bool { return j.ID == want.clusterJobID() })
	return i >= 0 && len(jobDifferences(want.proxmoxJob(), jobs[i])) == 0, nil
}

func (st *writeJobStep) Do(ctx context.Context) error {
	s, p := st.s, st.p
	id, err := st.recorded(ctx)
	if err != nil {
		return err
	}
	guests := make([]int32, len(p.Guests))
	for i, g := range p.Guests {
		guests[i] = int32(g) //nolint:gosec // A guest's ID, at most 999999999.
	}
	var member *string
	if p.Member != "" {
		member = &p.Member
	}
	if id == 0 {
		err = s.db.QueryRow(ctx, `
			INSERT INTO live.backup_jobs (cluster_id, attachment_id, name, days, at, time_zone, covers, member, guests, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
			p.Cluster, p.Attachment, p.Name, p.Days, p.At, p.TimeZone, p.Covers, member, guests, s.now()).Scan(&id)
	} else {
		_, err = s.db.Exec(ctx, `
			UPDATE live.backup_jobs SET attachment_id = $3, name = $4, days = $5, at = $6, time_zone = $7, covers = $8, member = $9, guests = $10
			WHERE cluster_id = $1 AND id = $2`,
			p.Cluster, id, p.Attachment, p.Name, p.Days, p.At, p.TimeZone, p.Covers, member, guests)
	}
	if err != nil {
		return fmt.Errorf("keep the backup job: %w", err)
	}
	want := p.job()
	want.ID = id
	client, err := s.clusterClient(ctx, p.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	jobs, err := client.BackupJobs(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(jobs, func(j proxmox.BackupJob) bool { return j.ID == want.clusterJobID() }) {
		err = client.SetBackupJob(ctx, want.proxmoxJob())
	} else {
		err = client.CreateBackupJob(ctx, want.proxmoxJob())
	}
	if err != nil {
		return fmt.Errorf("write the backup job to %s: %w", p.ClusterName, err)
	}
	if _, err := s.db.Exec(ctx, "UPDATE live.backup_jobs SET written_at = $2 WHERE id = $1", id, s.now()); err != nil {
		return err
	}
	return s.observeCluster(ctx, p.Cluster)
}

func (st *writeJobStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("the cluster %s does not hold the backup job %s as Lanvoy wrote it", st.p.ClusterName, st.p.Name)
	}
	return err
}

// BackupJobChoice names one job of a cluster, for deleting it or backing up
// at once.
type BackupJobChoice struct {
	Cluster     int64  `json:"cluster"`
	ClusterName string `json:"clusterName"`
	Job         int64  `json:"job"`
	Name        string `json:"name"`
	RequestedBy int64  `json:"requestedBy,omitempty"`
}

// BackupJobChoiceFor checks a cluster's job an engineer chose.
func (s *Service) BackupJobChoiceFor(ctx context.Context, cluster, job int64) (BackupJobChoice, error) {
	c, err := s.operableCluster(ctx, cluster)
	if err != nil {
		return BackupJobChoice{}, err
	}
	j, err := s.backupJob(ctx, cluster, job)
	if err != nil {
		return BackupJobChoice{}, err
	}
	return BackupJobChoice{Cluster: cluster, ClusterName: c.Name, Job: job, Name: j.Name}, nil
}

func backupJobChoice(raw json.RawMessage) (BackupJobChoice, error) {
	var p BackupJobChoice
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, err
	}
	if p.Cluster == 0 || p.Job == 0 {
		return p, errors.New("the change needs the cluster and its backup job")
	}
	return p, nil
}

func (s *Service) deleteBackupJobAction(raw json.RawMessage) (changes.Action, error) {
	p, err := backupJobChoice(raw)
	if err != nil {
		return nil, err
	}
	return &deleteBackupJob{s: s, p: p}, nil
}

type deleteBackupJob struct {
	s *Service
	p BackupJobChoice
}

func (a *deleteBackupJob) Targets() []string { return []string{backupJobTarget(a.p.Cluster, a.p.Name)} }

// ScopeTargets: the cluster, whose guests it backs up.
func (a *deleteBackupJob) ScopeTargets() []string { return []string{clusterTarget(a.p.Cluster)} }

func (a *deleteBackupJob) Access() bool { return false }

func (a *deleteBackupJob) Steps(ctx context.Context) ([]changes.Step, error) {
	if _, err := a.s.operableCluster(ctx, a.p.Cluster); err != nil {
		return nil, err
	}
	j, err := a.s.backupJob(ctx, a.p.Cluster, a.p.Job)
	if err != nil {
		return nil, err
	}
	return []changes.Step{&deleteJobStep{s: a.s, job: j}}, nil
}

// deleteJobStep removes a job from its cluster, then from the record, with
// its runs; its backups stay until the retention prunes them.
type deleteJobStep struct {
	s   *Service
	job BackupJob
}

func (st *deleteJobStep) Name() string {
	return fmt.Sprintf("Delete the backup job %s from %s: its backups stay on %s until the retention prunes them", st.job.Name, st.job.ClusterName, st.job.ServerName)
}

func (st *deleteJobStep) Effects() changes.Effects { return changes.Effects{} }

func (st *deleteJobStep) Done(ctx context.Context) (bool, error) {
	_, err := st.s.backupJob(ctx, st.job.Cluster, st.job.ID)
	if errors.Is(err, ErrNoBackupJob) {
		return true, nil
	}
	return false, err
}

func (st *deleteJobStep) Do(ctx context.Context) error {
	client, err := st.s.clusterClient(ctx, st.job.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	if err := client.DeleteBackupJob(ctx, st.job.clusterJobID()); err != nil {
		return fmt.Errorf("delete the backup job from %s: %w", st.job.ClusterName, err)
	}
	if _, err := st.s.db.Exec(ctx, "DELETE FROM live.backup_jobs WHERE id = $1", st.job.ID); err != nil {
		return err
	}
	st.s.clearJobFlags(ctx, st.job.ID)
	st.s.flagBackups(ctx, st.job.Cluster)
	st.s.notifyCluster(st.job.Cluster)
	return nil
}

func (st *deleteJobStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("the record still holds the backup job %s", st.job.Name)
	}
	return err
}

func (s *Service) backUpNowAction(raw json.RawMessage) (changes.Action, error) {
	p, err := backupJobChoice(raw)
	if err != nil {
		return nil, err
	}
	return &backUpNow{s: s, p: p}, nil
}

type backUpNow struct {
	s *Service
	p BackupJobChoice
}

// Targets: the job, so two runs of it at once are not started; the
// cluster's other changes go on.
func (a *backUpNow) Targets() []string { return []string{backupJobTarget(a.p.Cluster, a.p.Name)} }

// ScopeTargets: the cluster, whose guests it backs up.
func (a *backUpNow) ScopeTargets() []string { return []string{clusterTarget(a.p.Cluster)} }

func (a *backUpNow) Access() bool { return false }

func (a *backUpNow) Steps(ctx context.Context) ([]changes.Step, error) {
	c, err := a.s.operableCluster(ctx, a.p.Cluster)
	if err != nil {
		return nil, err
	}
	j, err := a.s.backupJob(ctx, a.p.Cluster, a.p.Job)
	if err != nil {
		return nil, err
	}
	if j.WrittenAt.IsZero() {
		return nil, fmt.Errorf("the backup job %s has not been written to %s; set it up again", j.Name, c.Name)
	}
	guests, err := a.s.clusterGuests(ctx, a.s.db, a.p.Cluster)
	if err != nil {
		return nil, err
	}
	st := &backUpNowStep{s: a.s, job: j, by: map[string][]clusterGuest{}}
	online := map[string]bool{}
	for _, m := range c.Status.Members {
		online[m.Name] = m.Online
	}
	for _, g := range j.covered(guests) {
		if online[g.Guest.Node] {
			st.by[g.Guest.Node] = append(st.by[g.Guest.Node], g)
		} else {
			st.left = append(st.left, g.Name+" on "+g.Guest.Node)
		}
	}
	if len(st.by) == 0 {
		return nil, fmt.Errorf("the backup job %s covers no guest on an online member", j.Name)
	}
	return []changes.Step{st}, nil
}

// backUpNowStep backs up the job's guests at once, on each member that
// holds some, with the job's storage, mode and notes, and fails naming each
// guest whose backup failed.
type backUpNowStep struct {
	s    *Service
	job  BackupJob
	by   map[string][]clusterGuest
	left []string
}

func (st *backUpNowStep) Name() string {
	var names []string
	for _, member := range slices.Sorted(maps.Keys(st.by)) {
		var guests []string
		for _, g := range st.by[member] {
			guests = append(guests, g.Name)
		}
		names = append(names, joinNames(guests)+" on "+member)
	}
	text := fmt.Sprintf("Back up %s now, as the job %s does, to the storage %s on %s, encrypted with the cluster's key, while the guests run",
		strings.Join(names, "; "), st.job.Name, st.job.Storage, st.job.ServerName)
	if len(st.left) > 0 {
		text += "; " + joinNames(st.left) + " cannot be backed up, since " + plural(len(st.left), "its member is", "their members are") + " offline"
	}
	return text
}

// Effects: a backup alters nothing in the guests, and adds what the
// retention prunes, so it needs no approval.
func (st *backUpNowStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

// Done: a backup alters nothing, so another runs on a retry.
func (st *backUpNowStep) Done(context.Context) (bool, error) { return false, nil }

func (st *backUpNowStep) Do(ctx context.Context) error {
	client, err := st.s.clusterClient(ctx, st.job.Cluster)
	if err != nil {
		return err
	}
	defer client.Close()
	pj := st.job.proxmoxJob()
	var mu sync.Mutex
	var failed []string
	var wg sync.WaitGroup
	for member, guests := range st.by {
		ids := make([]int, len(guests))
		for i, g := range guests {
			ids[i] = g.Guest.ID
		}
		wg.Go(func() {
			upid, err := client.BackUp(ctx, member, pj, ids)
			if err == nil {
				return
			}
			var lines []string
			if upid != "" {
				lines, _ = client.TaskLog(context.WithoutCancel(ctx), member, upid, backupLogLines)
			}
			log := proxmox.ParseBackupLog(lines)
			mu.Lock()
			defer mu.Unlock()
			reported := false
			for _, r := range log.Guests {
				if r.OK {
					continue
				}
				reported = true
				name := strconv.Itoa(r.ID)
				if i := slices.IndexFunc(guests, func(g clusterGuest) bool { return g.Guest.ID == r.ID }); i >= 0 {
					name = guests[i].Name
				}
				failed = append(failed, name+": "+r.Reason)
			}
			if !reported {
				failed = append(failed, member+": "+err.Error())
			}
		})
	}
	wg.Wait()
	// The runs show at once, from the members' tasks.
	if err := st.s.observeCluster(ctx, st.job.Cluster); err != nil {
		failed = append(failed, "read the cluster: "+err.Error())
	}
	if len(failed) > 0 {
		slices.Sort(failed)
		return fmt.Errorf("not every guest was backed up: %s", strings.Join(failed, "; "))
	}
	return nil
}

func (st *backUpNowStep) Check(context.Context) error { return nil }

// RetentionParameters set what a backup server's datastore keeps of each
// of a cluster's guests, as previewed.
type RetentionParameters struct {
	Attachment  int64  `json:"attachment"`
	Server      int64  `json:"server"`
	ServerName  string `json:"serverName"`
	Cluster     int64  `json:"cluster"`
	ClusterName string `json:"clusterName"`
	Datastore   string `json:"datastore"`
	KeepDaily   int    `json:"keepDaily"`
	KeepWeekly  int    `json:"keepWeekly"`
	KeepMonthly int    `json:"keepMonthly"`
	RequestedBy int64  `json:"requestedBy,omitempty"`
}

// checkKeeps refuses a retention that keeps nothing, or a negative count.
func checkKeeps(daily, weekly, monthly int) error {
	if daily < 0 || weekly < 0 || monthly < 0 || daily+weekly+monthly == 0 {
		return errors.New("the retention keeps some daily, weekly or monthly backups, none of them fewer than zero")
	}
	return nil
}

// RetentionParametersFor checks a retention an engineer sets for a backup
// server's datastore of a cluster.
func (s *Service) RetentionParametersFor(ctx context.Context, server, cluster int64, daily, weekly, monthly int) (RetentionParameters, error) {
	p := RetentionParameters{Server: server, Cluster: cluster, KeepDaily: daily, KeepWeekly: weekly, KeepMonthly: monthly}
	if err := checkKeeps(daily, weekly, monthly); err != nil {
		return p, err
	}
	b, err := s.BackupServer(ctx, server)
	if err != nil {
		return p, err
	}
	i := slices.IndexFunc(b.Attachments, func(a BackupAttachment) bool { return a.Cluster == cluster && !a.AttachedAt.IsZero() })
	if i < 0 {
		return p, ErrNoAttachment
	}
	a := b.Attachments[i]
	p.Attachment, p.ServerName, p.ClusterName, p.Datastore = a.ID, b.Name, a.ClusterName, a.Datastore
	return p, nil
}

func (s *Service) setRetentionAction(raw json.RawMessage) (changes.Action, error) {
	var p RetentionParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Attachment == 0 || p.Server == 0 || p.Datastore == "" {
		return nil, errors.New("setting the retention needs the backup server, its attachment and its datastore")
	}
	if err := checkKeeps(p.KeepDaily, p.KeepWeekly, p.KeepMonthly); err != nil {
		return nil, err
	}
	return &setRetention{s: s, p: p}, nil
}

type setRetention struct {
	s *Service
	p RetentionParameters
}

func (a *setRetention) Targets() []string {
	return []string{fmt.Sprintf("backup retention:%d", a.p.Attachment)}
}

// ScopeTargets: the backup server, whose datastore it prunes, and the
// cluster, whose backups it keeps.
func (a *setRetention) ScopeTargets() []string {
	return []string{machineTarget(a.p.Server), clusterTarget(a.p.Cluster)}
}

func (a *setRetention) Access() bool { return false }

func (a *setRetention) Steps(ctx context.Context) ([]changes.Step, error) {
	if _, err := a.s.operable(ctx, a.p.Server, false); err != nil {
		return nil, err
	}
	return []changes.Step{&pruneJobStep{s: a.s, server: a.p.Server, serverName: a.p.ServerName, cluster: a.p.ClusterName, store: a.p.Datastore,
		attachment: a.p.Attachment, daily: a.p.KeepDaily, weekly: a.p.KeepWeekly, monthly: a.p.KeepMonthly}}, nil
}

// pruneJobStep has the backup server prune a datastore daily, keeping so
// many daily, weekly and monthly backups of each guest, and records what it
// keeps, once the attachment exists.
type pruneJobStep struct {
	s                      *Service
	server                 int64
	serverName, cluster    string
	store                  string
	attachment             int64
	daily, weekly, monthly int
}

func (st *pruneJobStep) Name() string {
	return fmt.Sprintf("Have %s prune the datastore %s daily, keeping %s of each guest of %s; the cluster's own token cannot delete backups",
		st.serverName, st.store, keepText(st.daily, st.weekly, st.monthly), st.cluster)
}

// Effects: backups past the retention go at the job's next run.
func (st *pruneJobStep) Effects() changes.Effects {
	return changes.Effects{Destroys: []string{"the backups in " + st.store + " past what the retention keeps, at the prune job's next run"}}
}

func (st *pruneJobStep) want() pbs.PruneJob {
	return pbs.PruneJob{ID: st.store, Store: st.store, Schedule: pruneSchedule, KeepDaily: st.daily, KeepWeekly: st.weekly, KeepMonthly: st.monthly,
		Comment: "Lanvoy: keeps the backups of the cluster " + st.cluster}
}

func (st *pruneJobStep) Done(ctx context.Context) (bool, error) {
	client, err := st.s.backupClient(ctx, st.server)
	if err != nil {
		return false, err
	}
	defer client.Close()
	jobs, err := client.PruneJobs(ctx)
	if err != nil {
		return false, err
	}
	want := st.want()
	i := slices.IndexFunc(jobs, func(j pbs.PruneJob) bool { return j.ID == want.ID })
	if i < 0 || jobs[i].Store != want.Store || jobs[i].KeepDaily != want.KeepDaily || jobs[i].KeepWeekly != want.KeepWeekly ||
		jobs[i].KeepMonthly != want.KeepMonthly || jobs[i].Schedule != want.Schedule {
		return false, nil
	}
	if st.attachment == 0 {
		return true, nil
	}
	daily, weekly, monthly, err := st.s.retention(ctx, st.attachment)
	return err == nil && daily == st.daily && weekly == st.weekly && monthly == st.monthly, err
}

func (st *pruneJobStep) Do(ctx context.Context) error {
	client, err := st.s.backupClient(ctx, st.server)
	if err != nil {
		return err
	}
	defer client.Close()
	jobs, err := client.PruneJobs(ctx)
	if err != nil {
		return err
	}
	want := st.want()
	if slices.ContainsFunc(jobs, func(j pbs.PruneJob) bool { return j.ID == want.ID }) {
		err = client.UpdatePruneJob(ctx, want)
	} else {
		err = client.CreatePruneJob(ctx, want)
	}
	if err != nil {
		return fmt.Errorf("the prune job of %s on %s: %w", st.store, st.serverName, err)
	}
	if st.attachment != 0 {
		if _, err := st.s.db.Exec(ctx, "UPDATE live.backup_attachments SET keep_daily = $2, keep_weekly = $3, keep_monthly = $4 WHERE id = $1",
			st.attachment, st.daily, st.weekly, st.monthly); err != nil {
			return err
		}
		st.s.notify(st.server)
	}
	return nil
}

func (st *pruneJobStep) Check(ctx context.Context) error {
	done, err := st.Done(ctx)
	if err == nil && !done {
		err = fmt.Errorf("%s does not prune the datastore %s as Lanvoy set it", st.serverName, st.store)
	}
	return err
}

// dropGuestFromJobs takes a guest Lanvoy deleted out of the cluster's jobs
// that name it, as Proxmox VE did when it purged the guest: a job that
// named it alone is gone from the cluster, so it leaves the record.
func (s *Service) dropGuestFromJobs(ctx context.Context, cluster int64, guest int) error {
	jobs, err := s.backupJobs(ctx, "j.cluster_id = $1 AND j.covers = 'guests' AND $2 = ANY(j.guests)", cluster, guest)
	if err != nil {
		return err
	}
	for _, j := range jobs {
		rest := slices.DeleteFunc(slices.Clone(j.Guests), func(g int) bool { return g == guest })
		if len(rest) == 0 {
			if _, err := s.db.Exec(ctx, "DELETE FROM live.backup_jobs WHERE id = $1", j.ID); err != nil {
				return err
			}
			s.clearJobFlags(ctx, j.ID)
			continue
		}
		ids := make([]int32, len(rest))
		for i, g := range rest {
			ids[i] = int32(g) //nolint:gosec // A guest's ID, at most 999999999.
		}
		if _, err := s.db.Exec(ctx, "UPDATE live.backup_jobs SET guests = $2 WHERE id = $1", j.ID, ids); err != nil {
			return err
		}
	}
	return nil
}
