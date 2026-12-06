package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// ListClusters returns every connected cluster.
func (s *Server) ListClusters(ctx context.Context, _ ListClustersRequestObject) (ListClustersResponseObject, error) {
	list, err := s.Machines.Clusters(ctx)
	if err != nil {
		return nil, err
	}
	out := make(ListClusters200JSONResponse, len(list))
	for i, c := range list {
		v, err := s.Machines.ClusterStorage(ctx, c)
		if err != nil {
			return nil, err
		}
		out[i] = cluster(c, v)
	}
	return out, nil
}

// GetCluster returns one cluster.
func (s *Server) GetCluster(ctx context.Context, req GetClusterRequestObject) (GetClusterResponseObject, error) {
	c, err := s.Machines.Cluster(ctx, req.Cluster)
	if errors.Is(err, machines.ErrNoCluster) {
		return nil, fail(http.StatusNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	v, err := s.Machines.ClusterStorage(ctx, c)
	if err != nil {
		return nil, err
	}
	return GetCluster200JSONResponse(cluster(c, v)), nil
}

// PreviewConnectCluster previews connecting a Proxmox VE cluster through
// one of its members.
func (s *Server) PreviewConnectCluster(ctx context.Context, req PreviewConnectClusterRequestObject) (PreviewConnectClusterResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the address of one of the cluster's members"))
	}
	p, err := s.preview(ctx, machines.ConnectClusterKind, machines.ConnectClusterParameters{
		Address: req.Body.Address, Credentials: value(req.Body.Credentials), RequestedBy: session(ctx).PersonID,
	})
	if err != nil {
		return nil, err
	}
	return PreviewConnectCluster201JSONResponse{p}, nil
}

// PreviewRemoveClusterScope previews the access change that removes a
// person's scope on a cluster.
func (s *Server) PreviewRemoveClusterScope(ctx context.Context, req PreviewRemoveClusterScopeRequestObject) (PreviewRemoveClusterScopeResponseObject, error) {
	if err := onlyAdmins(ctx, "remove scopes"); err != nil {
		return nil, err
	}
	if _, err := s.Access.Person(ctx, req.Person); err != nil {
		return nil, personError(err)
	}
	params, err := s.Access.RemoveClusterScopeParametersFor(ctx, req.Person, req.Cluster)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.Engine.Preview(ctx, session(ctx).PersonID, access.RemoveScopeKind, params)
	if err != nil {
		return nil, personError(err)
	}
	return PreviewRemoveClusterScope201JSONResponse{PreviewedJSONResponse(preview(p))}, nil
}

func cluster(c machines.Cluster, v machines.StorageView) Cluster {
	out := Cluster{
		Id: c.ID, PlatformId: c.PlatformID, Name: c.Name, ConnectedAt: c.ConnectedAt, ReadAt: optionalTime(c.ReadAt),
		Reachable: c.Reachable, MissedReads: c.MissedReads, ReadError: c.ReadError, ClusterSubnet: optionalID(c.ClusterSubnet),
	}
	if st := c.Status; st != nil {
		status := ClusterStatus{
			Standalone: st.Standalone, Majority: st.Majority, Version: st.Version,
			Members: make([]ClusterMember, len(st.Members)),
		}
		for i, m := range st.Members {
			status.Members[i] = ClusterMember{
				Name: m.Name, Address: m.Address, Online: m.Online, Cpus: m.CPUs, CpuUsed: float32(m.CPUUsed),
				Memory: m.Memory, MemoryUsed: m.MemoryUsed, Disk: m.Disk, DiskUsed: m.DiskUsed, Machine: optionalID(m.Machine),
				Maintenance: memberMaintenance(m.Maintenance),
			}
		}
		withStorage(&status, v)
		out.Status = &status
	}
	return out
}

func memberMaintenance(m *machines.Maintenance) *MemberMaintenance {
	if m == nil {
		return nil
	}
	out := &MemberMaintenance{Since: m.Since, Guests: make([]MaintenanceGuest, len(m.Guests))}
	for i, g := range m.Guests {
		out.Guests[i] = MaintenanceGuest{Machine: g.Machine, Name: g.Name, MovedTo: optionalText(g.MovedTo), ShutDown: g.ShutDown, Node: optionalText(g.Node)}
	}
	return out
}

func machineCluster(p *machines.ClusterPart) *MachineCluster {
	if p == nil {
		return nil
	}
	return &MachineCluster{
		Id: p.ID, Name: p.Name, Member: optionalText(p.Member), Guest: guest(p.Guest), Host: optionalID(p.Host), Majority: p.Majority,
		Maintenance: optionalTime(p.Maintenance),
	}
}

// PreviewMaintainMember previews putting a member into maintenance.
func (s *Server) PreviewMaintainMember(ctx context.Context, req PreviewMaintainMemberRequestObject) (PreviewMaintainMemberResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send whether the guests that cannot move shut down"))
	}
	if _, err := s.Machines.Cluster(ctx, req.Cluster); errors.Is(err, machines.ErrNoCluster) {
		return nil, fail(http.StatusNotFound, err)
	}
	params, err := s.Machines.MaintenanceParametersFor(ctx, req.Cluster, req.Machine, value(req.Body.ShutDown))
	if err != nil {
		return nil, previewError(err)
	}
	params.RequestedBy = session(ctx).PersonID
	p, err := s.preview(ctx, machines.MaintainMemberKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewMaintainMember201JSONResponse{p}, nil
}

// PreviewReturnMember previews returning a member from maintenance.
func (s *Server) PreviewReturnMember(ctx context.Context, req PreviewReturnMemberRequestObject) (PreviewReturnMemberResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send whether the guests that left move back"))
	}
	if _, err := s.Machines.Cluster(ctx, req.Cluster); errors.Is(err, machines.ErrNoCluster) {
		return nil, fail(http.StatusNotFound, err)
	}
	params, err := s.Machines.ReturnMemberParametersFor(ctx, req.Cluster, req.Machine, value(req.Body.MoveBack))
	if err != nil {
		return nil, previewError(err)
	}
	params.RequestedBy = session(ctx).PersonID
	p, err := s.preview(ctx, machines.ReturnMemberKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewReturnMember201JSONResponse{p}, nil
}

// PreviewUpdateCluster previews updating a cluster one member at a time.
func (s *Server) PreviewUpdateCluster(ctx context.Context, req PreviewUpdateClusterRequestObject) (PreviewUpdateClusterResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send whether the guests that cannot move shut down"))
	}
	if _, err := s.Machines.Cluster(ctx, req.Cluster); errors.Is(err, machines.ErrNoCluster) {
		return nil, fail(http.StatusNotFound, err)
	}
	params, err := s.Machines.UpdateClusterParametersFor(ctx, req.Cluster, value(req.Body.ShutDown))
	if err != nil {
		return nil, previewError(err)
	}
	params.RequestedBy = session(ctx).PersonID
	p, err := s.preview(ctx, machines.UpdateClusterKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewUpdateCluster201JSONResponse{p}, nil
}

func guest(g *machines.Guest) *Guest {
	if g == nil {
		return nil
	}
	out := &Guest{
		Kind: GuestKind(g.Kind), Id: g.ID, Name: g.Name, Node: g.Node, State: g.State, Template: g.Template,
		Cpus: g.CPUs, Memory: g.Memory, AddressesNote: optionalText(g.AddressesNote), ReadAt: g.ReadAt,
		Disks: make([]GuestDisk, len(g.Disks)), Cards: make([]GuestCard, len(g.Cards)),
		Snapshots: make([]GuestSnapshot, len(g.Snapshots)), Interfaces: make([]GuestInterface, len(g.Interfaces)),
	}
	for i, d := range g.Disks {
		out.Disks[i] = GuestDisk{Name: d.Name, Storage: d.Storage, Volume: d.Volume, Size: d.Size}
	}
	for i, c := range g.Cards {
		card := GuestCard{Name: c.Name, Mac: c.MAC, Bridge: c.Bridge}
		if c.VLAN != 0 {
			card.Vlan = &c.VLAN
		}
		out.Cards[i] = card
	}
	for i, sn := range g.Snapshots {
		out.Snapshots[i] = GuestSnapshot{Name: sn.Name, Taken: sn.Taken, Description: optionalText(sn.Description), Parent: optionalText(sn.Parent)}
	}
	for i, in := range g.Interfaces {
		out.Interfaces[i] = guestInterface(in)
	}
	return out
}

func guestInterface(in proxmox.Interface) GuestInterface {
	addresses := in.Addresses
	if addresses == nil {
		addresses = []string{}
	}
	return GuestInterface{Name: in.Name, Mac: in.MAC, Addresses: addresses}
}

// PreviewFormCluster previews forming a cluster of the members chosen.
func (s *Server) PreviewFormCluster(ctx context.Context, req PreviewFormClusterRequestObject) (PreviewFormClusterResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the cluster's name, subnet, repository and members"))
	}
	b := req.Body
	choices := make([]machines.MemberChoice, len(b.Members))
	for i, m := range b.Members {
		choices[i] = machines.MemberChoice{Machine: m.Machine, Disk: m.Disk, Mirror: value(m.Mirror), Name: m.Name, Card: value(m.Card)}
	}
	params, err := s.Machines.FormClusterParametersFor(ctx, session(ctx).PersonID, b.Name, b.Subnet, value(b.ClusterSubnet), string(b.Repository), choices)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.FormClusterKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewFormCluster201JSONResponse{p}, nil
}

// PreviewAddMember previews adding a member to a cluster.
func (s *Server) PreviewAddMember(ctx context.Context, req PreviewAddMemberRequestObject) (PreviewAddMemberResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the machine, its disk and name, the subnet and the repository"))
	}
	if _, err := s.Machines.Cluster(ctx, req.Cluster); errors.Is(err, machines.ErrNoCluster) {
		return nil, fail(http.StatusNotFound, err)
	}
	b := req.Body
	params, err := s.Machines.AddMemberParametersFor(ctx, session(ctx).PersonID, req.Cluster, b.Subnet, string(b.Repository),
		machines.MemberChoice{Machine: b.Machine, Disk: b.Disk, Mirror: value(b.Mirror), Name: b.Name, Card: value(b.Card)})
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.AddMemberKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewAddMember201JSONResponse{p}, nil
}

// PreviewRemoveMember previews removing a member from its cluster.
func (s *Server) PreviewRemoveMember(ctx context.Context, req PreviewRemoveMemberRequestObject) (PreviewRemoveMemberResponseObject, error) {
	if _, err := s.Machines.Cluster(ctx, req.Cluster); errors.Is(err, machines.ErrNoCluster) {
		return nil, fail(http.StatusNotFound, err)
	}
	p, err := s.preview(ctx, machines.RemoveMemberKind, machines.RemoveMemberParameters{
		Cluster: req.Cluster, Machine: req.Machine, RequestedBy: session(ctx).PersonID,
	})
	if err != nil {
		return nil, err
	}
	return PreviewRemoveMember201JSONResponse{p}, nil
}
