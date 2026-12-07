package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// backupsError gives the refusals of a cluster's backups their status: 404
// for a job, backup, attachment or machine that is none, 422 for the rest.
func backupsError(err error) error {
	switch {
	case errors.Is(err, machines.ErrNoBackupJob), errors.Is(err, machines.ErrNoBackup), errors.Is(err, machines.ErrNoAttachment),
		errors.Is(err, machines.ErrNoMachine), errors.Is(err, machines.ErrNoBackupServer), errors.Is(err, machines.ErrNoCluster):
		return fail(http.StatusNotFound, err)
	}
	return previewError(err)
}

// GetClusterBackups returns a cluster's backups.
func (s *Server) GetClusterBackups(ctx context.Context, req GetClusterBackupsRequestObject) (GetClusterBackupsResponseObject, error) {
	if err := s.foundCluster(ctx, req.Cluster); err != nil {
		return nil, err
	}
	v, err := s.Machines.ClusterBackups(ctx, req.Cluster)
	if err != nil {
		return nil, err
	}
	out := GetClusterBackups200JSONResponse{Retention: []BackupRetention{}, Jobs: []BackupJob{}, Runs: []BackupRun{}, Unprotected: []UnprotectedGuest{},
		OutsideJobs: []OutsideBackupJob{}, Guests: []BackedUpGuest{}}
	for _, r := range v.Retention {
		out.Retention = append(out.Retention, BackupRetention{Server: r.Server, ServerName: r.ServerName, Storage: r.Storage, Datastore: r.Datastore,
			KeepDaily: r.KeepDaily, KeepWeekly: r.KeepWeekly, KeepMonthly: r.KeepMonthly})
	}
	for _, j := range v.Jobs {
		days := make([]Weekday, len(j.Days))
		for i, d := range j.Days {
			days[i] = Weekday(d)
		}
		guests := j.Guests
		if guests == nil {
			guests = []int{}
		}
		out.Jobs = append(out.Jobs, BackupJob{Id: j.ID, Name: j.Name, Server: j.Server, ServerName: j.ServerName, Storage: j.Storage, Days: days,
			At: j.At, TimeZone: j.TimeZone, Schedule: j.ScheduleText(), Covers: BackupJobCovers(j.Covers), Member: optionalText(j.Member),
			Guests: guests, CoverText: j.CoverText, Covered: j.Covered, NextRun: optionalTime(j.NextRun), WrittenAt: optionalTime(j.WrittenAt),
			MissedAt: optionalTime(j.MissedAt), MissedWhy: optionalText(j.MissedWhy)})
	}
	for _, r := range v.Runs {
		run := BackupRun{Id: r.ID, Job: r.Job, JobName: r.JobName, Member: r.Member, ByLanvoy: r.ByLanvoy, StartedAt: r.StartedAt,
			EndedAt: optionalTime(r.EndedAt), Status: r.Status, Error: optionalText(r.Error), Guests: []BackupRunGuest{}}
		for _, g := range r.Guests {
			guest := BackupRunGuest{GuestId: g.GuestID, Name: g.Name, Ok: g.OK, Reason: optionalText(g.Reason)}
			if g.Machine != 0 {
				guest.Machine = &g.Machine
			}
			run.Guests = append(run.Guests, guest)
		}
		out.Runs = append(out.Runs, run)
	}
	for _, u := range v.Unprotected {
		out.Unprotected = append(out.Unprotected, UnprotectedGuest{Machine: u.Machine, Name: u.Name, OutsideJobs: u.OutsideJobs})
	}
	for _, j := range v.OutsideJobs {
		out.OutsideJobs = append(out.OutsideJobs, OutsideBackupJob{Id: j.ID, Schedule: j.Schedule, Storage: j.Storage, Covers: j.Covers, Enabled: j.Enabled})
	}
	for _, g := range v.Guests {
		out.Guests = append(out.Guests, BackedUpGuest{Machine: g.Machine, Name: g.Name, Kind: BackedUpGuestKind(g.Kind), Exists: g.Exists, Built: g.Built,
			Count: g.Count, Latest: g.Latest, FailedVerification: g.Failed})
	}
	return out, nil
}

// jobInput is a job as the request sets it up.
func jobInput(body BackupJobRequest) machines.BackupJobInput {
	in := machines.BackupJobInput{Name: body.Name, Server: value(body.Server), At: value(body.At), Covers: string(body.Covers), Member: value(body.Member),
		Guests: value(body.Guests)}
	for _, d := range value(body.Days) {
		in.Days = append(in.Days, string(d))
	}
	return in
}

// PreviewSetUpBackupJob previews setting up a backup job.
func (s *Server) PreviewSetUpBackupJob(ctx context.Context, req PreviewSetUpBackupJobRequestObject) (PreviewSetUpBackupJobResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the job's name and what it covers"))
	}
	if err := s.foundCluster(ctx, req.Cluster); err != nil {
		return nil, err
	}
	params, err := s.Machines.BackupJobParametersFor(ctx, req.Cluster, 0, jobInput(*req.Body))
	if err != nil {
		return nil, backupsError(err)
	}
	params.RequestedBy = session(ctx).PersonID
	p, err := s.preview(ctx, machines.SetBackupJobKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewSetUpBackupJob201JSONResponse{p}, nil
}

// PreviewChangeBackupJob previews changing a backup job.
func (s *Server) PreviewChangeBackupJob(ctx context.Context, req PreviewChangeBackupJobRequestObject) (PreviewChangeBackupJobResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the job's name and what it covers"))
	}
	if err := s.foundCluster(ctx, req.Cluster); err != nil {
		return nil, err
	}
	params, err := s.Machines.BackupJobParametersFor(ctx, req.Cluster, req.Job, jobInput(*req.Body))
	if err != nil {
		return nil, backupsError(err)
	}
	params.RequestedBy = session(ctx).PersonID
	p, err := s.preview(ctx, machines.SetBackupJobKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewChangeBackupJob201JSONResponse{p}, nil
}

// jobChoice checks a cluster's job a request names.
func (s *Server) jobChoice(ctx context.Context, cluster, job int64) (machines.BackupJobChoice, error) {
	if err := s.foundCluster(ctx, cluster); err != nil {
		return machines.BackupJobChoice{}, err
	}
	choice, err := s.Machines.BackupJobChoiceFor(ctx, cluster, job)
	if err != nil {
		return choice, backupsError(err)
	}
	choice.RequestedBy = session(ctx).PersonID
	return choice, nil
}

// PreviewDeleteBackupJob previews deleting a backup job.
func (s *Server) PreviewDeleteBackupJob(ctx context.Context, req PreviewDeleteBackupJobRequestObject) (PreviewDeleteBackupJobResponseObject, error) {
	choice, err := s.jobChoice(ctx, req.Cluster, req.Job)
	if err != nil {
		return nil, err
	}
	p, err := s.preview(ctx, machines.DeleteBackupJobKind, choice)
	if err != nil {
		return nil, err
	}
	return PreviewDeleteBackupJob201JSONResponse{p}, nil
}

// PreviewBackUpNow previews backing up a job's guests at once.
func (s *Server) PreviewBackUpNow(ctx context.Context, req PreviewBackUpNowRequestObject) (PreviewBackUpNowResponseObject, error) {
	choice, err := s.jobChoice(ctx, req.Cluster, req.Job)
	if err != nil {
		return nil, err
	}
	p, err := s.preview(ctx, machines.BackUpNowKind, choice)
	if err != nil {
		return nil, err
	}
	return PreviewBackUpNow201JSONResponse{p}, nil
}

// PreviewSetRetention previews changing what a backup server keeps of each
// of a cluster's guests.
func (s *Server) PreviewSetRetention(ctx context.Context, req PreviewSetRetentionRequestObject) (PreviewSetRetentionResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the backup server and how many daily, weekly and monthly backups it keeps"))
	}
	if err := s.foundCluster(ctx, req.Cluster); err != nil {
		return nil, err
	}
	params, err := s.Machines.RetentionParametersFor(ctx, req.Body.Server, req.Cluster, req.Body.KeepDaily, req.Body.KeepWeekly, req.Body.KeepMonthly)
	if err != nil {
		return nil, backupsError(err)
	}
	params.RequestedBy = session(ctx).PersonID
	p, err := s.preview(ctx, machines.SetRetentionKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewSetRetention201JSONResponse{p}, nil
}

// GetGuestBackups lists a guest's backups, the newest first.
func (s *Server) GetGuestBackups(ctx context.Context, req GetGuestBackupsRequestObject) (GetGuestBackupsResponseObject, error) {
	if err := s.foundCluster(ctx, req.Cluster); err != nil {
		return nil, err
	}
	list, err := s.Machines.GuestBackups(ctx, req.Cluster, req.Machine)
	if err != nil {
		return nil, err
	}
	out := GetGuestBackups200JSONResponse{}
	for _, b := range list {
		backup := GuestBackup{Server: b.Server, ServerName: b.ServerName, Storage: b.Storage, Kind: GuestBackupKind(b.Kind), GuestId: b.GuestID,
			GuestName: b.GuestName, Built: b.Built, TakenAt: b.TakenAt, JobName: optionalText(b.JobName), Notes: b.Notes, Size: b.Size,
			Encrypted: b.Encrypted, KeyFingerprint: optionalText(b.KeyFingerprint), Verified: b.Verified, VerifiedAt: optionalTime(b.VerifiedAt)}
		if b.Job != 0 {
			backup.Job = &b.Job
		}
		out = append(out, backup)
	}
	return out, nil
}

// PreviewRestoreGuest previews restoring a guest from one of its backups,
// over itself or as a new guest.
func (s *Server) PreviewRestoreGuest(ctx context.Context, req PreviewRestoreGuestRequestObject) (PreviewRestoreGuestResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the backup server and when the backup was taken"))
	}
	if err := s.foundCluster(ctx, req.Cluster); err != nil {
		return nil, err
	}
	body := *req.Body
	attachment, err := s.Machines.AttachmentOf(ctx, body.Server, req.Cluster)
	if err != nil {
		return nil, backupsError(err)
	}
	person := session(ctx).PersonID
	if value(body.AsNew) {
		params, err := s.Machines.RestoreAsNewParametersFor(ctx, person, req.Cluster, req.Machine, attachment, body.TakenAt, value(body.Name),
			value(body.Subnet), value(body.Member), value(body.Storage))
		if err != nil {
			return nil, backupsError(err)
		}
		p, err := s.preview(ctx, machines.RestoreAsNewKind, params)
		if err != nil {
			return nil, err
		}
		return PreviewRestoreGuest201JSONResponse{p}, nil
	}
	params, err := s.Machines.RestoreParametersFor(ctx, req.Cluster, req.Machine, attachment, body.TakenAt)
	if err != nil {
		return nil, backupsError(err)
	}
	params.RequestedBy = person
	p, err := s.preview(ctx, machines.RestoreGuestKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewRestoreGuest201JSONResponse{p}, nil
}
