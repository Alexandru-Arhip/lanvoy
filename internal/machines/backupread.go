package machines

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/pbs"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

const (
	// backupLogLines bounds how much of a backup task's log Lanvoy reads.
	backupLogLines = 100000
	// staleMargin is how long past its job's longest gap between runs a
	// guest's last backup may be before it is stale: room for runs that
	// queue behind each other and for long backups.
	staleMargin = 6 * time.Hour
	// notRunAfter is how long after a job's time no member may have started
	// it before it is flagged as not run.
	notRunAfter = time.Hour
	// runsKept is how long the record keeps runs.
	runsKept = 365 * 24 * time.Hour
	// taskLookBack is how far before the last run it read Lanvoy reads a
	// member's tasks again: a run may take a day.
	taskLookBack = 24 * time.Hour
)

// observeBackups reads what a cluster's members did of its backup jobs,
// with the cluster's read: whether each job is as Lanvoy wrote it, which
// guests each covers, and each run's result. A read that fails keeps what
// was read before.
func (s *Service) observeBackups(ctx context.Context, client *proxmox.Client, cluster int64, read clusterRead) {
	jobs, err := s.backupJobs(ctx, "j.cluster_id = $1", cluster)
	if err != nil {
		return
	}
	if len(jobs) > 0 {
		guests, err := s.clusterGuests(ctx, s.db, cluster)
		if err != nil {
			return
		}
		if read.jobsRead {
			s.checkJobs(ctx, jobs, read.backupJobs)
		}
		s.recordCoverage(ctx, jobs, guests)
		s.readRuns(ctx, client, cluster, jobs, guests, read.status.Members)
		_, _ = s.db.Exec(ctx, "DELETE FROM live.backup_runs WHERE cluster_id = $1 AND started_at < $2", cluster, s.now().Add(-runsKept))
	}
	s.flagBackups(ctx, cluster)
}

func backupJobFailedFlag(job int64) string  { return fmt.Sprintf("backup job failed:%d", job) }
func backupJobMissedFlag(job int64) string  { return fmt.Sprintf("backup job missed:%d", job) }
func backupJobChangedFlag(job int64) string { return fmt.Sprintf("backup job changed:%d", job) }

func backupFailedFlag(cluster, machine int64) string {
	return fmt.Sprintf("backup failed:%d:%d", cluster, machine)
}

func backupStaleFlag(cluster, machine int64) string {
	return fmt.Sprintf("backup stale:%d:%d", cluster, machine)
}

func backupVerificationFlag(cluster, machine int64) string {
	return fmt.Sprintf("backup verification:%d:%d", cluster, machine)
}

// clearJobFlags clears the flags of a job gone.
func (s *Service) clearJobFlags(ctx context.Context, job int64) {
	if s.flags == nil {
		return
	}
	for _, subject := range []string{backupJobFailedFlag(job), backupJobMissedFlag(job), backupJobChangedFlag(job)} {
		_ = s.flags.Clear(ctx, subject)
	}
}

// checkJobs flags each job Lanvoy wrote that its cluster no longer holds as
// written, an outside change that stops or alters its backups, and clears
// the flag of each that it holds as written.
func (s *Service) checkJobs(ctx context.Context, jobs []BackupJob, held []proxmox.BackupJob) {
	if s.flags == nil {
		return
	}
	for _, j := range jobs {
		if j.WrittenAt.IsZero() {
			continue
		}
		subject := backupJobChangedFlag(j.ID)
		i := slices.IndexFunc(held, func(pj proxmox.BackupJob) bool { return pj.ID == j.clusterJobID() })
		if i < 0 {
			_ = s.flags.Raise(ctx, subject, flags.ActNow, fmt.Sprintf(
				"The backup job %s of %s was removed from the cluster outside Lanvoy, so it no longer runs. Set it up again, or delete it.", j.Name, j.ClusterName))
			continue
		}
		if diff := jobDifferences(j.proxmoxJob(), held[i]); len(diff) > 0 {
			_ = s.flags.Raise(ctx, subject, flags.ActNow, fmt.Sprintf(
				"The backup job %s of %s was changed outside Lanvoy: %s. Set it up again to put it back as Lanvoy wrote it.", j.Name, j.ClusterName, joinNames(diff)))
			continue
		}
		_ = s.flags.Clear(ctx, subject)
	}
}

// recordCoverage records which guests each job written to its cluster
// covers, and since when.
func (s *Service) recordCoverage(ctx context.Context, jobs []BackupJob, guests []clusterGuest) {
	for _, j := range jobs {
		var ids []int64
		if !j.WrittenAt.IsZero() {
			for _, g := range j.covered(guests) {
				ids = append(ids, g.Machine)
			}
		}
		if ids == nil {
			ids = []int64{}
		}
		_ = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "DELETE FROM live.backup_coverage WHERE job_id = $1 AND NOT (machine_id = ANY($2))", j.ID, ids); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `
				INSERT INTO live.backup_coverage (job_id, machine_id, since) SELECT $1, m, $3 FROM unnest($2::bigint[]) m
				ON CONFLICT DO NOTHING`, j.ID, ids, s.now())
			return err
		})
	}
}

// readRuns reads each online member's backup tasks since the last run it
// read, less a day, and records those of the cluster's jobs, each named by
// the notes its command gives: a running one at once, an ended one with each
// guest's result, from its log.
func (s *Service) readRuns(ctx context.Context, client *proxmox.Client, cluster int64, jobs []BackupJob, guests []clusterGuest, members []proxmox.Member) {
	earliest := jobs[0].CreatedAt
	for _, j := range jobs {
		if j.CreatedAt.Before(earliest) {
			earliest = j.CreatedAt
		}
	}
	ours := map[int64]bool{}
	for _, j := range jobs {
		ours[j.ID] = true
	}
	for _, m := range members {
		if !m.Online {
			continue
		}
		since := earliest.Add(-time.Minute)
		var last, running *time.Time
		if err := s.db.QueryRow(ctx, `
			SELECT max(started_at) FILTER (WHERE ended_at IS NOT NULL), min(started_at) FILTER (WHERE ended_at IS NULL)
			FROM live.backup_runs WHERE cluster_id = $1 AND member = $2`, cluster, m.Name).Scan(&last, &running); err != nil {
			return
		}
		if last != nil && last.Add(-taskLookBack).After(since) {
			since = last.Add(-taskLookBack)
		}
		if running != nil && running.Before(since) {
			since = *running
		}
		tasks, err := client.Tasks(ctx, m.Name, "vzdump", since)
		if err != nil {
			continue
		}
		for _, t := range tasks {
			if _, foreign := s.foreignTasks.Load(t.UPID); foreign {
				continue
			}
			var known int64
			var ended bool
			err := s.db.QueryRow(ctx, "SELECT id, ended_at IS NOT NULL FROM live.backup_runs WHERE cluster_id = $1 AND upid = $2", cluster, t.UPID).Scan(&known, &ended)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if ended || (known != 0 && t.Running()) {
				continue
			}
			limit := backupLogLines
			if t.Running() {
				limit = 5
			}
			lines, err := client.TaskLog(ctx, m.Name, t.UPID, limit)
			if err != nil {
				continue
			}
			log := proxmox.ParseBackupLog(lines)
			job := namedJob(log.Command)
			if !ours[job] {
				if !t.Running() {
					s.foreignTasks.Store(t.UPID, true)
				}
				continue
			}
			_ = s.recordRun(ctx, cluster, job, t, log, guests)
		}
	}
}

// recordRun records a run of a job, running or ended, with each guest's
// result once it ended.
func (s *Service) recordRun(ctx context.Context, cluster, job int64, t proxmox.Task, log proxmox.BackupLog, guests []clusterGuest) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var ended *time.Time
		if !t.Running() {
			ended = &t.End
		}
		var id int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO live.backup_runs (cluster_id, job_id, member, upid, started_by, started_at, ended_at, status, error)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (cluster_id, upid) DO UPDATE SET ended_at = EXCLUDED.ended_at, status = EXCLUDED.status, error = EXCLUDED.error
			RETURNING id`, cluster, job, t.Node, t.UPID, t.User, t.Start, ended, t.Status, log.Error).Scan(&id); err != nil {
			return err
		}
		if t.Running() {
			return nil
		}
		for _, r := range log.Guests {
			var machine *int64
			if i := slices.IndexFunc(guests, func(g clusterGuest) bool { return g.Guest.ID == r.ID }); i >= 0 {
				machine = &guests[i].Machine
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO live.backup_run_guests (run_id, guest_id, machine_id, ok, reason) VALUES ($1, $2, $3, $4, $5)
				ON CONFLICT (run_id, guest_id) DO UPDATE SET ok = EXCLUDED.ok, reason = EXCLUDED.reason`, id, r.ID, machine, r.OK, r.Reason); err != nil {
				return err
			}
		}
		return nil
	})
}

// backupKind is the kind of guest a backup server's kind of backup is; empty
// for a backup of no guest.
func backupKind(kind string) string {
	switch kind {
	case pbs.VirtualMachineBackup:
		return proxmox.VirtualMachine
	case pbs.ContainerBackup:
		return proxmox.Container
	}
	return ""
}

// noteName is the guest's name a backup's notes give, as a job's template
// writes them first; empty when they give none.
func noteName(notes string) string {
	name, _, _ := strings.Cut(notes, ", Lanvoy backup job ")
	return strings.TrimSpace(name)
}

// backupRow is a backup as the record holds it.
type backupRow struct {
	verified   string
	verifiedAt *time.Time
	size       int64
	notes      string
}

// readServerBackups reads the backups each datastore of a backup server
// attached to a cluster holds, and records them: a backup read the first
// time with the guest it is of, as the cluster's record holds it now.
func (s *Service) readServerBackups(ctx context.Context, client *pbs.Client, server int64) {
	attachments, err := s.backupAttachments(ctx, "a.server_id = $1 AND a.attached_at IS NOT NULL", server)
	if err != nil {
		return
	}
	for _, a := range attachments {
		snaps, err := client.Snapshots(ctx, a.Datastore)
		if err != nil {
			continue
		}
		guests, err := s.clusterGuests(ctx, s.db, a.Cluster)
		if err != nil {
			continue
		}
		_ = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, "SELECT kind, guest_id, taken_at, verified, verified_at, size, notes FROM live.backups WHERE attachment_id = $1", a.ID)
			if err != nil {
				return err
			}
			held := map[string]backupRow{}
			for rows.Next() {
				var kind string
				var id int
				var taken time.Time
				var r backupRow
				if err := rows.Scan(&kind, &id, &taken, &r.verified, &r.verifiedAt, &r.size, &r.notes); err != nil {
					rows.Close()
					return err
				}
				held[backupKey(kind, id, taken)] = r
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			listed := map[string]bool{}
			for _, sn := range snaps {
				kind := backupKind(sn.Kind)
				id, err := strconv.Atoi(sn.ID)
				if kind == "" || err != nil {
					continue
				}
				key := backupKey(kind, id, sn.Taken)
				listed[key] = true
				verified, verifiedAt := "", (*time.Time)(nil)
				if v := sn.Verification; v != nil && (v.State == "ok" || v.State == "failed") {
					verified = v.State
					if !v.At.IsZero() {
						verifiedAt = &v.At
					}
				}
				if r, ok := held[key]; ok {
					if r.verified == verified && r.size == sn.Size && sameTime(r.verifiedAt, verifiedAt) && r.notes == sn.Notes {
						continue
					}
					// A backup read while it was still being written has
					// no notes yet: once they come, they name its job, and
					// its guest when the cluster no longer holds it.
					if _, err := tx.Exec(ctx, `
						UPDATE live.backups SET verified = $5, verified_at = $6, size = $7, notes = $8,
						    job_id = coalesce(job_id, (SELECT id FROM live.backup_jobs WHERE id = $9 AND cluster_id = $10)),
						    guest_name = CASE WHEN machine_id IS NULL AND $11 <> '' THEN $11 ELSE guest_name END
						WHERE attachment_id = $1 AND kind = $2 AND guest_id = $3 AND taken_at = $4`,
						a.ID, kind, id, sn.Taken, verified, verifiedAt, sn.Size, sn.Notes, namedJob(sn.Notes), a.Cluster, noteName(sn.Notes)); err != nil {
						return err
					}
					continue
				}
				var machine *int64
				name, built := noteName(sn.Notes), false
				if i := slices.IndexFunc(guests, func(g clusterGuest) bool { return g.Guest.ID == id && g.Guest.Kind == kind }); i >= 0 {
					machine, name, built = &guests[i].Machine, guests[i].Name, guests[i].Built
				}
				if name == "" {
					name = fmt.Sprintf("the guest %d", id)
				}
				if _, err := tx.Exec(ctx, `
					INSERT INTO live.backups (attachment_id, kind, guest_id, taken_at, machine_id, guest_name, built, job_id, notes, size, encrypted,
					                          key_fingerprint, verified, verified_at)
					VALUES ($1, $2, $3, $4, $5, $6, $7, (SELECT id FROM live.backup_jobs WHERE id = $8 AND cluster_id = $15), $9, $10, $11, $12, $13, $14)`,
					a.ID, kind, id, sn.Taken, machine, name, built, namedJob(sn.Notes), sn.Notes, sn.Size, sn.Encrypted, sn.Fingerprint,
					verified, verifiedAt, a.Cluster); err != nil {
					return err
				}
			}
			for key := range held {
				if listed[key] {
					continue
				}
				kind, id, taken := splitBackupKey(key)
				if _, err := tx.Exec(ctx, "DELETE FROM live.backups WHERE attachment_id = $1 AND kind = $2 AND guest_id = $3 AND taken_at = $4",
					a.ID, kind, id, taken); err != nil {
					return err
				}
			}
			return nil
		})
		s.flagBackups(ctx, a.Cluster)
		s.notifyCluster(a.Cluster)
	}
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func backupKey(kind string, id int, taken time.Time) string {
	return kind + "/" + strconv.Itoa(id) + "/" + strconv.FormatInt(taken.Unix(), 10)
}

func splitBackupKey(key string) (string, int, time.Time) {
	parts := strings.Split(key, "/")
	id, _ := strconv.Atoi(parts[1])
	unix, _ := strconv.ParseInt(parts[2], 10, 64)
	return parts[0], id, time.Unix(unix, 0)
}

// guestResult is a guest's latest result in a job's runs.
type guestResult struct {
	ok      bool
	reason  string
	started time.Time
}

// latestResults reads each guest's latest result in each job of a cluster,
// by job, then by machine.
func (s *Service) latestResults(ctx context.Context, cluster int64) (map[int64]map[int64]guestResult, error) {
	rows, err := s.db.Query(ctx, `
		SELECT DISTINCT ON (r.job_id, g.machine_id) r.job_id, g.machine_id, g.ok, g.reason, r.started_at
		FROM live.backup_run_guests g JOIN live.backup_runs r ON r.id = g.run_id
		WHERE r.cluster_id = $1 AND g.machine_id IS NOT NULL AND r.ended_at IS NOT NULL
		ORDER BY r.job_id, g.machine_id, r.started_at DESC`, cluster)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]map[int64]guestResult{}
	for rows.Next() {
		var job, machine int64
		var r guestResult
		if err := rows.Scan(&job, &machine, &r.ok, &r.reason, &r.started); err != nil {
			return nil, err
		}
		if out[job] == nil {
			out[job] = map[int64]guestResult{}
		}
		out[job][machine] = r
	}
	return out, rows.Err()
}

// coverage reads since when each job of a cluster covers each guest, by
// job, then by machine.
func (s *Service) coverage(ctx context.Context, cluster int64) (map[int64]map[int64]time.Time, error) {
	rows, err := s.db.Query(ctx, `
		SELECT c.job_id, c.machine_id, c.since FROM live.backup_coverage c JOIN live.backup_jobs j ON j.id = c.job_id WHERE j.cluster_id = $1`, cluster)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]map[int64]time.Time{}
	for rows.Next() {
		var job, machine int64
		var since time.Time
		if err := rows.Scan(&job, &machine, &since); err != nil {
			return nil, err
		}
		if out[job] == nil {
			out[job] = map[int64]time.Time{}
		}
		out[job][machine] = since
	}
	return out, rows.Err()
}

// whenText writes a time in a job's time zone, as its flags give it.
func whenText(t time.Time, loc *time.Location) string {
	return t.In(loc).Format("2 January 2006, 15:04")
}

// flagBackups raises or clears the flags of a cluster's backups, as
// design/concepts/record.md lists them, all to act on now: a job whose
// latest run failed for some guest, and each such guest; a job no member
// started an hour after its time, or whose time came while Lanvoy could not
// reach its backup server; a guest whose last backup is older than its job
// allows; a guest with a backup that failed verification.
func (s *Service) flagBackups(ctx context.Context, cluster int64) {
	if s.flags == nil {
		return
	}
	jobs, err := s.backupJobs(ctx, "j.cluster_id = $1", cluster)
	if err != nil {
		return
	}
	guests, err := s.clusterGuests(ctx, s.db, cluster)
	if err != nil {
		return
	}
	results, err := s.latestResults(ctx, cluster)
	if err != nil {
		return
	}
	cover, err := s.coverage(ctx, cluster)
	if err != nil {
		return
	}
	now := s.now()
	names := map[int64]string{}
	for _, g := range guests {
		names[g.Machine] = g.Name
	}
	for _, j := range jobs {
		s.flagJob(ctx, j, cover[j.ID], results[j.ID], names, now)
	}
	s.flagGuests(ctx, cluster, jobs, guests, cover, results, now)
}

// flagJob raises or clears a job's flags: its failed run and its missed one.
func (s *Service) flagJob(ctx context.Context, j BackupJob, covered map[int64]time.Time, results map[int64]guestResult, names map[int64]string, now time.Time) {
	var failed []string
	for _, machine := range slices.Sorted(maps.Keys(covered)) {
		if r, ok := results[machine]; ok && !r.ok {
			failed = append(failed, fmt.Sprintf("%s (%s)", names[machine], r.reason))
		}
	}
	if len(failed) > 0 {
		_ = s.flags.Raise(ctx, backupJobFailedFlag(j.ID), flags.ActNow, fmt.Sprintf("The backup job %s of %s could not back up %s. It runs again at its next time, %s.",
			j.Name, j.ClusterName, joinNames(failed), whenText(j.NextRun(now), j.location())))
	} else {
		_ = s.flags.Clear(ctx, backupJobFailedFlag(j.ID))
	}
	if !j.MissedAt.IsZero() {
		// The flag stays until a run has backed up every guest the job covers.
		all := len(covered) > 0
		for machine := range covered {
			r, ok := results[machine]
			if !ok || !r.ok || r.started.Before(j.MissedAt.Add(-time.Minute)) {
				all = false
			}
		}
		if all {
			_, _ = s.db.Exec(ctx, "UPDATE live.backup_jobs SET missed_at = NULL, missed_why = '' WHERE id = $1", j.ID)
			_ = s.flags.Clear(ctx, backupJobMissedFlag(j.ID))
		}
		return
	}
	due := j.LastRun(now)
	if due.IsZero() || j.WrittenAt.IsZero() || due.Before(j.WrittenAt) || len(covered) == 0 {
		return
	}
	why := ""
	var readErr string
	var readAt *time.Time
	if err := s.db.QueryRow(ctx, "SELECT read_error, read_at FROM live.backup_servers WHERE machine_id = $1", j.Server).Scan(&readErr, &readAt); err != nil {
		return
	}
	if readErr != "" && (readAt == nil || readAt.Before(due)) {
		why = fmt.Sprintf("Lanvoy could not reach the backup server %s then: %s", j.ServerName, readErr)
	} else if !now.Before(due.Add(notRunAfter)) {
		var started bool
		if err := s.db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM live.backup_runs WHERE job_id = $1 AND started_at BETWEEN $2 AND $3)",
			j.ID, due.Add(-time.Minute), due.Add(notRunAfter)).Scan(&started); err != nil || started {
			return
		}
		why = "no member started it within an hour"
	}
	if why == "" {
		return
	}
	if _, err := s.db.Exec(ctx, "UPDATE live.backup_jobs SET missed_at = $2, missed_why = $3 WHERE id = $1", j.ID, due, why); err != nil {
		return
	}
	_ = s.flags.Raise(ctx, backupJobMissedFlag(j.ID), flags.ActNow, fmt.Sprintf("The backup job %s of %s did not run at %s: %s.",
		j.Name, j.ClusterName, whenText(due, j.location()), why))
}

// flagGuests raises or clears each guest's flags: its failed backup, its
// stale one, and its backups that failed verification; those of guests
// gone clear.
func (s *Service) flagGuests(ctx context.Context, cluster int64, jobs []BackupJob, guests []clusterGuest, cover map[int64]map[int64]time.Time,
	results map[int64]map[int64]guestResult, now time.Time) {
	last := map[int64]time.Time{}
	failedVerify := map[int64][]time.Time{}
	rows, err := s.db.Query(ctx, `
		SELECT b.machine_id, b.taken_at, b.verified FROM live.backups b JOIN live.backup_attachments a ON a.id = b.attachment_id
		WHERE a.cluster_id = $1 AND b.machine_id IS NOT NULL ORDER BY b.taken_at`, cluster)
	if err != nil {
		return
	}
	for rows.Next() {
		var machine int64
		var taken time.Time
		var verified string
		if err := rows.Scan(&machine, &taken, &verified); err != nil {
			rows.Close()
			return
		}
		last[machine] = taken
		if verified == "failed" {
			failedVerify[machine] = append(failedVerify[machine], taken)
		}
	}
	rows.Close()
	byID := map[int64]BackupJob{}
	for _, j := range jobs {
		byID[j.ID] = j
	}
	current := map[string]bool{}
	for _, g := range guests {
		// Its latest result in any job.
		var latest *guestResult
		var latestJob BackupJob
		// The job that runs it most often, which its backups are held to.
		var often *BackupJob
		var since time.Time
		for job, covered := range cover {
			at, ok := covered[g.Machine]
			if !ok {
				continue
			}
			j := byID[job]
			if often == nil || j.LongestGap() < often.LongestGap() {
				often, since = &j, at
			}
			if r, ok := results[job][g.Machine]; ok && (latest == nil || r.started.After(latest.started)) {
				latest, latestJob = &r, j
			}
		}
		failed := backupFailedFlag(cluster, g.Machine)
		if latest != nil && !latest.ok {
			current[failed] = true
			_ = s.flags.Raise(ctx, failed, flags.ActNow, fmt.Sprintf("The last backup of %s, by the job %s at %s, failed: %s.",
				g.Name, latestJob.Name, whenText(latest.started, latestJob.location()), latest.reason))
		}
		stale := backupStaleFlag(cluster, g.Machine)
		if often != nil {
			newest, backed := last[g.Machine]
			from := since
			if backed && newest.After(from) {
				from = newest
			}
			if now.Sub(from) > often.LongestGap()+staleMargin {
				current[stale] = true
				text := fmt.Sprintf("%s has no backup yet, though the job %s, %s, should have backed it up by now.", g.Name, often.Name, often.ScheduleText())
				if backed {
					text = fmt.Sprintf("The last backup of %s is from %s, older than the job %s allows, which runs %s.",
						g.Name, whenText(newest, often.location()), often.Name, often.ScheduleText())
				}
				_ = s.flags.Raise(ctx, stale, flags.ActNow, text)
			}
		}
		verify := backupVerificationFlag(cluster, g.Machine)
		if bad := failedVerify[g.Machine]; len(bad) > 0 {
			current[verify] = true
			var when []string
			for _, t := range bad {
				when = append(when, t.UTC().Format("2006-01-02 15:04 UTC"))
			}
			_ = s.flags.Raise(ctx, verify, flags.ActNow, fmt.Sprintf("%d %s of %s failed verification, taken %s: %s cannot be restored.",
				len(bad), plural(len(bad), "backup", "backups"), g.Name, joinNames(when), plural(len(bad), "it", "they")))
		}
	}
	// The flags of guests that no longer have them clear.
	rows, err = s.db.Query(ctx, "SELECT subject FROM live.flags WHERE subject LIKE ANY ($1)", []string{
		fmt.Sprintf("backup failed:%d:%%", cluster), fmt.Sprintf("backup stale:%d:%%", cluster), fmt.Sprintf("backup verification:%d:%%", cluster)})
	if err != nil {
		return
	}
	subjects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return
	}
	for _, subject := range subjects {
		if !current[subject] {
			_ = s.flags.Clear(ctx, subject)
		}
	}
}
