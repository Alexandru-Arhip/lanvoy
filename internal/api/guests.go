package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// PreviewCreateGuest previews creating a guest on a cluster.
func (s *Server) PreviewCreateGuest(ctx context.Context, req PreviewCreateGuestRequestObject) (PreviewCreateGuestResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the guest's kind, system, name, processors, memory, disk, storage, bridge and subnet"))
	}
	if _, err := s.Machines.Cluster(ctx, req.Cluster); errors.Is(err, machines.ErrNoCluster) {
		return nil, fail(http.StatusNotFound, err)
	}
	b := req.Body
	params, err := s.Machines.CreateGuestParametersFor(ctx, session(ctx).PersonID, req.Cluster, machines.GuestChoice{
		Kind: string(b.Kind), Release: b.Release, Name: b.Name, Member: value(b.Member), CPUs: b.Cpus,
		Memory: b.Memory << 20, Disk: b.Disk << 30, Storage: b.Storage, Bridge: b.Bridge, Subnet: b.Subnet,
	})
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.CreateGuestKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewCreateGuest201JSONResponse{p}, nil
}

// GetClusterRoom ranks a cluster's members by their room for a new guest.
func (s *Server) GetClusterRoom(ctx context.Context, req GetClusterRoomRequestObject) (GetClusterRoomResponseObject, error) {
	if _, err := s.Machines.Cluster(ctx, req.Cluster); errors.Is(err, machines.ErrNoCluster) {
		return nil, fail(http.StatusNotFound, err)
	}
	q := req.Params
	rooms, suggested, reason, err := s.Machines.Room(ctx, req.Cluster, machines.GuestNeeds{
		Kind: string(q.Kind), Memory: q.Memory << 20, Disk: q.Disk << 30, Storage: q.Storage, Bridge: q.Bridge,
	})
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, err)
	}
	return GetClusterRoom200JSONResponse{Members: memberRooms(rooms), Suggested: suggested, Reason: reason}, nil
}

// PreviewChangeGuest previews giving a guest processors, memory and a
// larger disk.
func (s *Server) PreviewChangeGuest(ctx context.Context, req PreviewChangeGuestRequestObject) (PreviewChangeGuestResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the processors and memory, and the disk's new size if it grows"))
	}
	b := req.Body
	params, err := s.Machines.ChangeGuestParametersFor(ctx, req.Machine, b.Cpus, b.Memory<<20, value(b.Disk)<<30)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.ChangeGuestKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewChangeGuest201JSONResponse{p}, nil
}

// PreviewDeleteGuest previews deleting a guest with its disks.
func (s *Server) PreviewDeleteGuest(ctx context.Context, req PreviewDeleteGuestRequestObject) (PreviewDeleteGuestResponseObject, error) {
	p, err := s.preview(ctx, machines.DeleteGuestKind, machines.DeleteGuestParameters{Machine: req.Machine, RequestedBy: session(ctx).PersonID})
	if err != nil {
		return nil, err
	}
	return PreviewDeleteGuest201JSONResponse{p}, nil
}

// memberRooms answers members' room for a guest.
func memberRooms(rooms []machines.MemberRoom) []MemberRoom {
	out := make([]MemberRoom, len(rooms))
	for i, r := range rooms {
		out[i] = MemberRoom{Member: r.Member, Machine: r.Machine, Free: r.Free, Holds: r.Holds, Short: r.Short}
		if r.Why != "" {
			why := r.Why
			out[i].Why = &why
		}
	}
	return out
}

// PreviewCloneGuest previews copying a guest Lanvoy built.
func (s *Server) PreviewCloneGuest(ctx context.Context, req PreviewCloneGuestRequestObject) (PreviewCloneGuestResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the copy's name and subnet"))
	}
	params, err := s.Machines.CloneGuestParametersFor(ctx, session(ctx).PersonID, req.Machine, req.Body.Name, req.Body.Subnet)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.CloneGuestKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewCloneGuest201JSONResponse{p}, nil
}

// PreviewSnapshotGuest previews taking a snapshot of a guest's disks.
func (s *Server) PreviewSnapshotGuest(ctx context.Context, req PreviewSnapshotGuestRequestObject) (PreviewSnapshotGuestResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the snapshot's name"))
	}
	params, err := s.Machines.SnapshotParametersFor(ctx, req.Machine, req.Body.Name, value(req.Body.Description))
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.SnapshotGuestKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewSnapshotGuest201JSONResponse{p}, nil
}

// PreviewRollbackGuest previews rolling a guest back to a snapshot.
func (s *Server) PreviewRollbackGuest(ctx context.Context, req PreviewRollbackGuestRequestObject) (PreviewRollbackGuestResponseObject, error) {
	params, err := s.Machines.SnapshotChoiceFor(ctx, req.Machine, req.Snapshot)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.RollbackGuestKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewRollbackGuest201JSONResponse{p}, nil
}

// PreviewDeleteSnapshot previews deleting a guest's snapshot.
func (s *Server) PreviewDeleteSnapshot(ctx context.Context, req PreviewDeleteSnapshotRequestObject) (PreviewDeleteSnapshotResponseObject, error) {
	params, err := s.Machines.SnapshotChoiceFor(ctx, req.Machine, req.Snapshot)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.DeleteSnapshotKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewDeleteSnapshot201JSONResponse{p}, nil
}

// GetMigrationRoom ranks the members a guest can move to.
func (s *Server) GetMigrationRoom(ctx context.Context, req GetMigrationRoomRequestObject) (GetMigrationRoomResponseObject, error) {
	rooms, suggested, reason, err := s.Machines.MigrationRoom(ctx, req.Machine)
	if err != nil {
		return nil, previewError(err)
	}
	return GetMigrationRoom200JSONResponse{Members: memberRooms(rooms), Suggested: suggested, Reason: reason}, nil
}

// PreviewMigrateGuest previews moving a guest to another member.
func (s *Server) PreviewMigrateGuest(ctx context.Context, req PreviewMigrateGuestRequestObject) (PreviewMigrateGuestResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the member it moves to, or none for the one Lanvoy suggests"))
	}
	params, err := s.Machines.MigrateGuestParametersFor(ctx, req.Machine, value(req.Body.Member))
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.MigrateGuestKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewMigrateGuest201JSONResponse{p}, nil
}
