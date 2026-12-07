package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// backupServerError gives a backup server's refusals their status: 404 for
// a machine that is none, 422 for the rest.
func backupServerError(err error) error {
	if errors.Is(err, machines.ErrNoBackupServer) || errors.Is(err, machines.ErrNoMachine) {
		return fail(http.StatusNotFound, err)
	}
	return previewError(err)
}

// GetBackupServer returns a machine connected as a backup server.
func (s *Server) GetBackupServer(ctx context.Context, req GetBackupServerRequestObject) (GetBackupServerResponseObject, error) {
	b, err := s.Machines.BackupServer(ctx, req.Machine)
	if errors.Is(err, machines.ErrNoBackupServer) {
		return nil, fail(http.StatusNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	out := GetBackupServer200JSONResponse{Machine: b.Machine, Name: b.Name, Fingerprint: b.Fingerprint, ConnectedAt: b.ConnectedAt,
		ReadAt: optionalTime(b.ReadAt), ReadError: optionalText(b.ReadError), MissedReads: b.MissedReads,
		Datastores: make([]Datastore, len(b.Datastores)), Attachments: make([]BackupAttachment, len(b.Attachments))}
	serves := map[string]string{}
	person := session(ctx).PersonID
	for i, a := range b.Attachments {
		serves[a.Datastore] = a.ClusterName
		out.Attachments[i] = BackupAttachment{Cluster: a.Cluster, ClusterName: a.ClusterName, Datastore: a.Datastore, Storage: a.Storage,
			KeyFingerprint: a.KeyFingerprint, KeyCreatedAt: a.KeyCreatedAt, KeyFor: optionalText(a.KeyForName), KeyShownAt: optionalTime(a.KeyShownAt),
			Attached: !a.AttachedAt.IsZero(), KeyWaiting: a.KeyWaiting(), KeyYours: a.KeyWaiting() && a.KeyFor == person}
	}
	for i, d := range b.Datastores {
		out.Datastores[i] = Datastore{Name: d.Name, Path: d.Path, Total: d.Total, Used: d.Used, Available: d.Available,
			Error: optionalText(d.Error), Cluster: optionalText(serves[d.Name])}
	}
	return out, nil
}

// PreviewConnectBackupServer previews connecting a machine running
// Proxmox Backup Server as a backup server.
func (s *Server) PreviewConnectBackupServer(ctx context.Context, req PreviewConnectBackupServerRequestObject) (PreviewConnectBackupServerResponseObject, error) {
	if _, err := s.Machines.Machine(ctx, req.Machine); err != nil {
		return nil, backupServerError(err)
	}
	p, err := s.preview(ctx, machines.ConnectBackupServerKind, machines.ConnectBackupServerParameters{
		Machine: req.Machine, RequestedBy: session(ctx).PersonID,
	})
	if err != nil {
		return nil, err
	}
	return PreviewConnectBackupServer201JSONResponse{p}, nil
}

// GetBackupServerPools lists the ZFS pools a backup server's datastore can
// live on.
func (s *Server) GetBackupServerPools(ctx context.Context, req GetBackupServerPoolsRequestObject) (GetBackupServerPoolsResponseObject, error) {
	pools, root, err := s.Machines.BackupPools(ctx, req.Machine)
	if err != nil {
		return nil, backupServerError(err)
	}
	if pools == nil {
		pools = []string{}
	}
	return GetBackupServerPools200JSONResponse{Pools: pools, Default: optionalText(root)}, nil
}

// PreviewAttachBackupServer previews attaching a backup server to a
// cluster.
func (s *Server) PreviewAttachBackupServer(ctx context.Context, req PreviewAttachBackupServerRequestObject) (PreviewAttachBackupServerResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the cluster, and the pool if not the one the server runs from"))
	}
	if err := s.foundCluster(ctx, req.Body.Cluster); err != nil {
		return nil, err
	}
	daily, weekly, monthly := value(req.Body.KeepDaily), value(req.Body.KeepWeekly), value(req.Body.KeepMonthly)
	if req.Body.KeepDaily == nil && req.Body.KeepWeekly == nil && req.Body.KeepMonthly == nil {
		daily, weekly, monthly = machines.SuggestedDaily, machines.SuggestedWeekly, machines.SuggestedMonthly
	}
	params, err := s.Machines.AttachBackupServerParametersFor(ctx, req.Machine, req.Body.Cluster, value(req.Body.Pool), daily, weekly, monthly)
	if err != nil {
		return nil, backupServerError(err)
	}
	params.RequestedBy = session(ctx).PersonID
	p, err := s.preview(ctx, machines.AttachBackupServerKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewAttachBackupServer201JSONResponse{p}, nil
}

// OpenBackupKey opens the printable copy of the key that encrypts a
// cluster's backups, once, for the person who attached the backup server.
func (s *Server) OpenBackupKey(ctx context.Context, req OpenBackupKeyRequestObject) (OpenBackupKeyResponseObject, error) {
	k, err := s.Machines.OpenBackupKey(ctx, req.Machine, req.Cluster, session(ctx).PersonID)
	switch {
	case errors.Is(err, machines.ErrNoAttachment):
		return nil, fail(http.StatusNotFound, err)
	case errors.Is(err, machines.ErrKeyNotYours):
		return nil, fail(http.StatusForbidden, err)
	case errors.Is(err, machines.ErrKeyNotReady):
		return nil, fail(http.StatusConflict, err)
	case errors.Is(err, machines.ErrKeyShown):
		return nil, fail(http.StatusGone, err)
	case err != nil:
		return nil, err
	}
	return OpenBackupKey200JSONResponse{Server: k.Server, Cluster: k.Cluster, Datastore: k.Datastore, Storage: k.Storage,
		Fingerprint: k.Fingerprint, CreatedAt: k.CreatedAt, Text: k.Text, Qr: k.QR}, nil
}
