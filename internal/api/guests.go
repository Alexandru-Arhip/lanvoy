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
	out := GetClusterRoom200JSONResponse{Members: make([]MemberRoom, len(rooms)), Suggested: suggested, Reason: reason}
	for i, r := range rooms {
		out.Members[i] = MemberRoom{Member: r.Member, Machine: r.Machine, Free: r.Free, Holds: r.Holds, Short: r.Short}
		if r.Why != "" {
			why := r.Why
			out.Members[i].Why = &why
		}
	}
	return out, nil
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
