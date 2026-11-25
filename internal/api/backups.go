package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/backups"
)

// latestBackups is how many backups the API lists.
const latestBackups = 20

// ListFlags lists what someone should act on.
func (s *Server) ListFlags(ctx context.Context, _ ListFlagsRequestObject) (ListFlagsResponseObject, error) {
	list, err := s.Flags.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make(ListFlags200JSONResponse, len(list))
	for i, f := range list {
		out[i] = Flag{Subject: f.Subject, Level: FlagLevel(f.Level), Message: f.Message, RaisedAt: f.RaisedAt}
	}
	return out, nil
}

// GetBackups describes where backups go, and lists the latest.
func (s *Server) GetBackups(ctx context.Context, _ GetBackupsRequestObject) (GetBackupsResponseObject, error) {
	var out GetBackups200JSONResponse
	switch d, err := s.Backups.Current(ctx); {
	case err == nil:
		out.Destination = &Destination{Endpoint: d.Endpoint, Bucket: d.Bucket, Prefix: d.Prefix, AccessKey: d.AccessKey, HasAuthority: d.HasAuthority}
	case !errors.Is(err, backups.ErrNoDestination):
		return nil, err
	}
	entries, err := s.Backups.Recent(ctx, latestBackups)
	if err != nil {
		return nil, err
	}
	out.Backups = make([]Backup, len(entries))
	for i, e := range entries {
		b := Backup{At: e.At, Endpoint: e.Endpoint, Bucket: e.Bucket, Object: e.Object, Succeeded: e.Succeeded}
		if e.StartedBy != "" {
			b.StartedBy = &e.StartedBy
		}
		if e.Succeeded {
			b.Size, b.Sha256 = &e.Size, &e.SHA256
		} else {
			b.Reason = &e.Reason
		}
		out.Backups[i] = b
	}
	return out, nil
}

// BackUp starts a backup, which runs past the request, until Lanvoy stops.
func (s *Server) BackUp(ctx context.Context, _ BackUpRequestObject) (BackUpResponseObject, error) {
	who := session(ctx)
	if who.Role != access.Admin {
		return nil, fail(http.StatusForbidden, errors.New("only admins start a backup"))
	}
	if _, err := s.Backups.Current(ctx); errors.Is(err, backups.ErrNoDestination) {
		return nil, fail(http.StatusConflict, errors.New("set where backups go first"))
	} else if err != nil {
		return nil, err
	}
	s.running.Go(func() {
		if _, err := s.Backups.BackUp(s.Background, who.PersonID); err != nil {
			slog.Error("backing up", "error", err)
		}
	})
	return BackUp202Response{}, nil
}

// PreviewBackupDestination checks a destination an admin gives, keeps its
// secret encrypted, and previews the access change that sets it.
func (s *Server) PreviewBackupDestination(ctx context.Context, req PreviewBackupDestinationRequestObject) (PreviewBackupDestinationResponseObject, error) {
	if session(ctx).Role != access.Admin {
		return nil, fail(http.StatusForbidden, errors.New("only admins set where backups go"))
	}
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the destination"))
	}
	d := backups.Destination{Endpoint: req.Body.Endpoint, Bucket: req.Body.Bucket, AccessKey: req.Body.AccessKey, SecretKey: req.Body.SecretKey}
	if req.Body.Prefix != nil {
		d.Prefix = *req.Body.Prefix
	}
	if req.Body.Authority != nil {
		d.Authority = *req.Body.Authority
	}
	if err := d.Validate(); err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	if err := backups.Check(ctx, d, time.Now()); err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	id, err := s.Backups.Add(ctx, d)
	if err != nil {
		return nil, err
	}
	params, err := s.Backups.SetDestinationParametersFor(ctx, id)
	if err != nil {
		return nil, err
	}
	p, err := s.preview(ctx, backups.SetDestinationKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewBackupDestination201JSONResponse{p}, nil
}
