package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// foundCluster answers 404 for a cluster Lanvoy does not keep.
func (s *Server) foundCluster(ctx context.Context, id int64) error {
	if _, err := s.Machines.Cluster(ctx, id); errors.Is(err, machines.ErrNoCluster) {
		return fail(http.StatusNotFound, err)
	}
	return nil
}

// GetMemberDisks lists a member's disks, as a new pool can take them.
func (s *Server) GetMemberDisks(ctx context.Context, req GetMemberDisksRequestObject) (GetMemberDisksResponseObject, error) {
	if err := s.foundCluster(ctx, req.Cluster); err != nil {
		return nil, err
	}
	disks, err := s.Machines.MemberDisks(ctx, req.Cluster, req.Machine)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	out := GetMemberDisks200JSONResponse{Disks: make([]MemberDisk, len(disks)), MirrorReason: machines.MirrorReason, RaidzNote: machines.RAIDZNote}
	for i, d := range disks {
		out.Disks[i] = MemberDisk{Path: d.Path, Size: d.Size, Text: d.Text(), Model: optionalText(d.Model), Serial: optionalText(d.Serial),
			Kind: optionalText(d.Kind), Health: optionalText(d.Health), Use: MemberDiskUse(d.Use), Holds: optionalText(d.Holds), Why: optionalText(d.Why)}
	}
	return out, nil
}

// PreviewCreatePool previews creating a ZFS pool on a member's disks.
func (s *Server) PreviewCreatePool(ctx context.Context, req PreviewCreatePoolRequestObject) (PreviewCreatePoolResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the member, the pool's name, its disks and whether it joins the cluster's storage"))
	}
	if err := s.foundCluster(ctx, req.Cluster); err != nil {
		return nil, err
	}
	b := req.Body
	layout := ""
	if b.Layout != nil {
		layout = string(*b.Layout)
	}
	params, err := s.Machines.CreatePoolParametersFor(ctx, req.Cluster, b.Machine, b.Name, layout, b.Disks, b.Add)
	if err != nil {
		return nil, previewError(err)
	}
	params.RequestedBy = session(ctx).PersonID
	p, err := s.preview(ctx, machines.CreatePoolKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewCreatePool201JSONResponse{p}, nil
}

// PreviewAddPool previews adding a member's pool to the cluster as storage.
func (s *Server) PreviewAddPool(ctx context.Context, req PreviewAddPoolRequestObject) (PreviewAddPoolResponseObject, error) {
	if err := s.foundCluster(ctx, req.Cluster); err != nil {
		return nil, err
	}
	params, err := s.Machines.AddPoolParametersFor(ctx, req.Cluster, req.Machine, req.Pool)
	if err != nil {
		return nil, previewError(err)
	}
	params.RequestedBy = session(ctx).PersonID
	p, err := s.preview(ctx, machines.AddPoolKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewAddPool201JSONResponse{p}, nil
}

// PreviewReplaceDisk previews replacing one of a pool's disks.
func (s *Server) PreviewReplaceDisk(ctx context.Context, req PreviewReplaceDiskRequestObject) (PreviewReplaceDiskResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the disk to replace and the new one"))
	}
	if err := s.foundCluster(ctx, req.Cluster); err != nil {
		return nil, err
	}
	params, err := s.Machines.ReplaceDiskParametersFor(ctx, req.Cluster, req.Machine, req.Pool, req.Body.Old, req.Body.New)
	if err != nil {
		return nil, previewError(err)
	}
	params.RequestedBy = session(ctx).PersonID
	p, err := s.preview(ctx, machines.ReplaceDiskKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewReplaceDisk201JSONResponse{p}, nil
}

// PreviewDestroyPool previews destroying a member's pool.
func (s *Server) PreviewDestroyPool(ctx context.Context, req PreviewDestroyPoolRequestObject) (PreviewDestroyPoolResponseObject, error) {
	if err := s.foundCluster(ctx, req.Cluster); err != nil {
		return nil, err
	}
	params, err := s.Machines.DestroyPoolParametersFor(ctx, req.Cluster, req.Machine, req.Pool)
	if err != nil {
		return nil, previewError(err)
	}
	params.RequestedBy = session(ctx).PersonID
	p, err := s.preview(ctx, machines.DestroyPoolKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewDestroyPool201JSONResponse{p}, nil
}
