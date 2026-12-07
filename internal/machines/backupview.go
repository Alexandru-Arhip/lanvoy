package machines

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// runsShown is how many of a cluster's latest runs its backups show.
const runsShown = 50

// BackupsView is a cluster's backups as Lanvoy shows them: what each
// attached backup server keeps, its jobs, their latest runs, the guests in
// no job of Lanvoy's, the jobs made outside Lanvoy, and the guests with
// backups, gone ones included.
type BackupsView struct {
	Retention   []RetentionView
	Jobs        []BackupJobView
	Runs        []BackupRun
	Unprotected []UnprotectedGuest
	OutsideJobs []OutsideJob
	Guests      []BackedUpGuest
}

// RetentionView is what an attached backup server keeps of each guest.
type RetentionView struct {
	Attachment  int64
	Server      int64
	ServerName  string
	Storage     string
	Datastore   string
	KeepDaily   int
	KeepWeekly  int
	KeepMonthly int
}

// BackupJobView is a job with what it covers now, by name, and when it
// runs next.
type BackupJobView struct {
	BackupJob
	CoverText string
	Covered   []string
	NextRun   time.Time
}

// BackupRun is a run of a job on a member: started by the member's
// scheduler, or by Lanvoy at once; when it started and ended, zero while it
// runs; its exit status and its own error; each guest's result.
type BackupRun struct {
	ID        int64
	Job       int64
	JobName   string
	Member    string
	ByLanvoy  bool
	StartedAt time.Time
	EndedAt   time.Time
	Status    string
	Error     string
	Guests    []RunGuest
}

// RunGuest is a guest's result in a run.
type RunGuest struct {
	GuestID int
	Machine int64
	Name    string
	OK      bool
	Reason  string
}

// UnprotectedGuest is a guest no job of Lanvoy's covers, with the jobs made
// outside Lanvoy that do.
type UnprotectedGuest struct {
	Machine     int64
	Name        string
	OutsideJobs []string
}

// OutsideJob is a backup job made outside Lanvoy, which Lanvoy shows and
// does not change.
type OutsideJob struct {
	ID       string
	Schedule string
	Storage  string
	Covers   string
	Enabled  bool
}

// BackedUpGuest is a guest with backups, which may be gone: how many, the
// newest, and how many failed verification.
type BackedUpGuest struct {
	Machine int64
	Name    string
	Kind    string
	Exists  bool
	Built   bool
	Count   int
	Latest  time.Time
	Failed  int
}

// outsideCovers says what a job made outside Lanvoy covers.
func outsideCovers(j proxmox.BackupJob, guests []clusterGuest) string {
	switch {
	case j.All && j.Node != "":
		return "every guest on " + j.Node
	case j.All:
		return "every guest"
	case j.Pool != "":
		return "the guests of the pool " + j.Pool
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

// ClusterBackups returns a cluster's backups as Lanvoy shows them.
func (s *Service) ClusterBackups(ctx context.Context, cluster int64) (BackupsView, error) {
	var v BackupsView
	c, err := s.Cluster(ctx, cluster)
	if err != nil {
		return v, err
	}
	attached, err := s.attachedTo(ctx, cluster)
	if err != nil {
		return v, err
	}
	for _, a := range attached {
		r := RetentionView{Attachment: a.ID, Server: a.Server, Storage: a.Storage, Datastore: a.Datastore}
		if err := s.db.QueryRow(ctx, "SELECT host_name FROM live.machines WHERE id = $1", a.Server).Scan(&r.ServerName); err != nil {
			return v, err
		}
		if r.KeepDaily, r.KeepWeekly, r.KeepMonthly, err = s.retention(ctx, a.ID); err != nil {
			return v, err
		}
		v.Retention = append(v.Retention, r)
	}
	jobs, err := s.backupJobs(ctx, "j.cluster_id = $1", cluster)
	if err != nil {
		return v, err
	}
	guests, err := s.clusterGuests(ctx, s.db, cluster)
	if err != nil {
		return v, err
	}
	now := s.now()
	covered := map[int64]bool{}
	for _, j := range jobs {
		jv := BackupJobView{BackupJob: j, CoverText: j.coverText(guests), NextRun: j.NextRun(now), Covered: []string{}}
		for _, g := range j.covered(guests) {
			jv.Covered = append(jv.Covered, g.Name)
			covered[g.Machine] = true
		}
		v.Jobs = append(v.Jobs, jv)
	}
	if v.Runs, err = s.backupRuns(ctx, cluster); err != nil {
		return v, err
	}
	var outside []proxmox.BackupJob
	if c.Status != nil {
		for _, j := range c.Status.BackupJobs {
			if !strings.HasPrefix(j.ID, "lanvoy-") {
				outside = append(outside, j)
				v.OutsideJobs = append(v.OutsideJobs, OutsideJob{ID: j.ID, Schedule: j.Schedule, Storage: j.Storage, Covers: outsideCovers(j, guests), Enabled: j.Enabled})
			}
		}
	}
	for _, g := range guests {
		if covered[g.Machine] || g.Guest.Template {
			continue
		}
		u := UnprotectedGuest{Machine: g.Machine, Name: g.Name, OutsideJobs: []string{}}
		for _, j := range outside {
			if (j.All && (j.Node == "" || j.Node == g.Guest.Node)) || slices.Contains(j.Guests, g.Guest.ID) {
				u.OutsideJobs = append(u.OutsideJobs, j.ID)
			}
		}
		v.Unprotected = append(v.Unprotected, u)
	}
	rows, err := s.db.Query(ctx, `
		SELECT b.machine_id, m.host_name, b.kind, m.gone_at IS NULL, bool_or(b.built), count(*), max(b.taken_at), count(*) FILTER (WHERE b.verified = 'failed')
		FROM live.backups b
		JOIN live.backup_attachments a ON a.id = b.attachment_id
		JOIN live.machines m ON m.id = b.machine_id
		WHERE a.cluster_id = $1
		GROUP BY b.machine_id, m.host_name, b.kind, m.gone_at
		ORDER BY m.host_name, b.machine_id`, cluster)
	if err != nil {
		return v, err
	}
	v.Guests, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (BackedUpGuest, error) {
		var g BackedUpGuest
		err := row.Scan(&g.Machine, &g.Name, &g.Kind, &g.Exists, &g.Built, &g.Count, &g.Latest, &g.Failed)
		return g, err
	})
	return v, err
}

// backupRuns returns a cluster's latest runs, the newest first, with each
// guest's result.
func (s *Service) backupRuns(ctx context.Context, cluster int64) ([]BackupRun, error) {
	rows, err := s.db.Query(ctx, `
		SELECT r.id, r.job_id, j.name, r.member, r.started_by, r.started_at, r.ended_at, r.status, r.error
		FROM live.backup_runs r JOIN live.backup_jobs j ON j.id = r.job_id
		WHERE r.cluster_id = $1 ORDER BY r.started_at DESC, r.id DESC LIMIT $2`, cluster, runsShown)
	if err != nil {
		return nil, err
	}
	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (BackupRun, error) {
		var r BackupRun
		var by string
		var ended *time.Time
		err := row.Scan(&r.ID, &r.Job, &r.JobName, &r.Member, &by, &r.StartedAt, &ended, &r.Status, &r.Error)
		r.ByLanvoy = by != "root@pam"
		if ended != nil {
			r.EndedAt = *ended
		}
		r.Guests = []RunGuest{}
		return r, err
	})
	if err != nil || len(runs) == 0 {
		return runs, err
	}
	ids := make([]int64, len(runs))
	for i, r := range runs {
		ids[i] = r.ID
	}
	rows, err = s.db.Query(ctx, `
		SELECT g.run_id, g.guest_id, coalesce(g.machine_id, 0), coalesce(m.host_name, ''), g.ok, g.reason
		FROM live.backup_run_guests g LEFT JOIN live.machines m ON m.id = g.machine_id
		WHERE g.run_id = ANY($1) ORDER BY g.guest_id`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var run int64
		var g RunGuest
		if err := rows.Scan(&run, &g.GuestID, &g.Machine, &g.Name, &g.OK, &g.Reason); err != nil {
			return nil, err
		}
		if g.Name == "" {
			g.Name = fmt.Sprintf("the guest %d", g.GuestID)
		}
		i := slices.IndexFunc(runs, func(r BackupRun) bool { return r.ID == run })
		runs[i].Guests = append(runs[i].Guests, g)
	}
	return runs, rows.Err()
}
