package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// GiveCredentials keeps credentials to connect a machine, and returns their
// handle.
func (s *Server) GiveCredentials(ctx context.Context, req GiveCredentialsRequestObject) (GiveCredentialsResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the credentials"))
	}
	c := machines.Credentials{Username: req.Body.Username}
	if req.Body.Password != nil {
		c.Password = *req.Body.Password
	}
	if req.Body.PrivateKey != nil {
		c.PrivateKey = []byte(*req.Body.PrivateKey)
	}
	handle, err := s.Machines.GiveCredentials(ctx, c)
	if err != nil {
		return nil, fail(http.StatusBadRequest, err)
	}
	return GiveCredentials201JSONResponse{Handle: handle}, nil
}

// ListMachines returns every connected machine.
func (s *Server) ListMachines(ctx context.Context, _ ListMachinesRequestObject) (ListMachinesResponseObject, error) {
	list, err := s.Machines.Machines(ctx)
	if err != nil {
		return nil, err
	}
	out := make(ListMachines200JSONResponse, len(list))
	for i, m := range list {
		if out[i], err = s.machineOut(ctx, m); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// GetMachine returns one machine.
func (s *Server) GetMachine(ctx context.Context, req GetMachineRequestObject) (GetMachineResponseObject, error) {
	m, err := s.Machines.Machine(ctx, req.Machine)
	if errors.Is(err, machines.ErrNoMachine) {
		return nil, fail(http.StatusNotFound, err)
	}
	if err != nil {
		return nil, err
	}
	out, err := s.machineOut(ctx, m)
	if err != nil {
		return nil, err
	}
	return GetMachine200JSONResponse(out), nil
}

// machineOut shows a machine, with its asset where it is physical.
func (s *Server) machineOut(ctx context.Context, m machines.Machine) (Machine, error) {
	out := machine(m)
	if s.Inventory != nil && m.Physical() {
		asset, err := s.Inventory.AssetOf(ctx, m.ID)
		if err != nil {
			return Machine{}, err
		}
		out.Asset = optionalID(asset)
	}
	node, err := s.Machines.KubernetesNodeOf(ctx, m)
	if err != nil {
		return Machine{}, err
	}
	if node != nil {
		out.KubernetesNode = &KubernetesNodeOf{Cluster: node.Cluster, ClusterName: node.ClusterName, Node: node.Node}
	}
	return out, nil
}

// ConfirmIdentity confirms that a machine answering with another system
// UUID is the same machine; someone holding its whole scope may, or an admin
// who may approve changes reaching it.
func (s *Server) ConfirmIdentity(ctx context.Context, req ConfirmIdentityRequestObject) (ConfirmIdentityResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the system UUID the machine answers with"))
	}
	person := session(ctx).PersonID
	if _, err := s.Machines.Machine(ctx, req.Machine); errors.Is(err, machines.ErrNoMachine) {
		return nil, fail(http.StatusNotFound, err)
	}
	allowed, err := s.Access.MayDecide(ctx, person, req.Machine)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, fail(http.StatusForbidden, errors.New("confirming a machine's identity needs its whole scope, or an admin who may approve changes reaching it"))
	}
	if err := s.Machines.ConfirmIdentity(ctx, person, req.Machine, req.Body.Uuid); err != nil {
		return nil, fail(http.StatusConflict, err)
	}
	return ConfirmIdentity204Response{}, nil
}

// PreviewConnect previews connecting a machine with kept credentials.
func (s *Server) PreviewConnect(ctx context.Context, req PreviewConnectRequestObject) (PreviewConnectResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the address and the credentials' handle"))
	}
	p, err := s.preview(ctx, machines.ConnectKind, machines.ConnectParameters{
		Address: req.Body.Address, Credentials: req.Body.Credentials, RequestedBy: session(ctx).PersonID,
	})
	if err != nil {
		return nil, err
	}
	return PreviewConnect201JSONResponse{p}, nil
}

// PreviewAdopt previews adopting a machine.
func (s *Server) PreviewAdopt(ctx context.Context, req PreviewAdoptRequestObject) (PreviewAdoptResponseObject, error) {
	p, err := s.preview(ctx, machines.AdoptKind, machines.MachineParameters{Machine: req.Machine})
	if err != nil {
		return nil, err
	}
	return PreviewAdopt201JSONResponse{p}, nil
}

// PreviewRemoveMachine previews removing a machine from Lanvoy, an access
// change, for the person who asks.
func (s *Server) PreviewRemoveMachine(ctx context.Context, req PreviewRemoveMachineRequestObject) (PreviewRemoveMachineResponseObject, error) {
	p, err := s.preview(ctx, machines.RemoveKind, machines.RemoveParameters{Machine: req.Machine, RequestedBy: session(ctx).PersonID})
	if err != nil {
		return nil, err
	}
	return PreviewRemoveMachine201JSONResponse{p}, nil
}

// PreviewTimeZone previews changing a machine's time zone, from the one it
// has now.
func (s *Server) PreviewTimeZone(ctx context.Context, req PreviewTimeZoneRequestObject) (PreviewTimeZoneResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the time zone"))
	}
	params, err := s.Machines.TimeZoneParameters(ctx, req.Machine, req.Body.Zone)
	if err != nil {
		return nil, previewError(err)
	}
	p, err := s.preview(ctx, machines.TimeZoneKind, params)
	if err != nil {
		return nil, err
	}
	return PreviewTimeZone201JSONResponse{p}, nil
}

// ListEmergencyKeys returns the company's registered emergency keys.
func (s *Server) ListEmergencyKeys(ctx context.Context, _ ListEmergencyKeysRequestObject) (ListEmergencyKeysResponseObject, error) {
	keys, err := s.Machines.EmergencyKeys(ctx)
	if err != nil {
		return nil, err
	}
	if keys == nil {
		keys = []string{}
	}
	return ListEmergencyKeys200JSONResponse{Keys: keys}, nil
}

// PreviewEmergencyKeys previews registering the company's emergency keys.
func (s *Server) PreviewEmergencyKeys(ctx context.Context, req PreviewEmergencyKeysRequestObject) (PreviewEmergencyKeysResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the keys"))
	}
	p, err := s.preview(ctx, machines.EmergencyKeysKind, machines.EmergencyKeysParameters{Keys: req.Body.Keys})
	if err != nil {
		return nil, err
	}
	return PreviewEmergencyKeys201JSONResponse{p}, nil
}

// preview records a change the signed-in person asks for.
func (s *Server) preview(ctx context.Context, kind string, parameters any) (PreviewedJSONResponse, error) {
	p, err := s.Engine.Preview(ctx, session(ctx).PersonID, kind, parameters)
	if err != nil {
		return PreviewedJSONResponse{}, previewError(err)
	}
	return PreviewedJSONResponse(preview(p)), nil
}

func session(ctx context.Context) access.Session {
	s, _ := ctx.Value(sessionKey).(access.Session)
	return s
}

func machine(m machines.Machine) Machine {
	return Machine{
		Id: m.ID, SystemUuid: m.SystemUUID, SerialNumber: m.SerialNumber, Address: m.Address, State: MachineState(m.State),
		ConnectedAt: m.ConnectedAt, ReadAt: optionalTime(m.ReadAt), OsReached: m.OSReached,
		ManagementInterface: managementInterface(m.Management), Inspection: inspection(m.Inspection), WaitingStick: stick(m.WaitingStick),
		WipedAt: optionalTime(m.WipedAt), WipedBy: optionalID(m.WipedBy),
		HostName: m.HostName, Distribution: m.Distribution, Version: m.Version, Kernel: m.Kernel,
		StartedAt: optionalTime(m.StartedAt), TimeZone: m.TimeZone, Products: products(m.Products), ApprovalForEveryChange: m.ApprovalForEveryChange,
		LocalUsers: localUsers(m.Users), Settings: settings(m.Settings), Packages: packages(m.Packages), Updates: machineUpdates(m.Updates), Network: network(m.Network),
		Services:  services(m.Services),
		Docker:    docker(m.Docker),
		Reachable: m.Reachable, MissedReads: m.MissedReads, ReadError: m.ReadError,
		Maker: m.Maker, Model: m.Model, Virtualization: m.Virtualization, Physical: m.Physical(), SystemHardware: hardware(m.Hardware),
		AnsweredIdentity: answeredIdentity(m.Answered), GoneAt: optionalTime(m.GoneAt), GoneWhy: optionalText(m.GoneWhy), Cluster: machineCluster(m.Cluster),
	}
}

func answeredIdentity(a *machines.AnsweredIdentity) *AnsweredIdentity {
	if a == nil {
		return nil
	}
	return &AnsweredIdentity{Uuid: a.UUID, SerialNumber: a.SerialNumber, Through: AnsweredIdentityThrough(a.Through)}
}

func localUsers(list []machines.LocalUser) []LocalUser {
	out := make([]LocalUser, len(list))
	for i, u := range list {
		keys := u.Keys
		if keys == nil {
			keys = []string{}
		}
		out[i] = LocalUser{Name: u.Name, Comment: u.Comment, Lanvoy: u.Lanvoy, Expired: u.Expired, Keys: keys, Local: u.Local}
	}
	return out
}

func products(list []machines.Product) []Product {
	out := make([]Product, len(list))
	for i, p := range list {
		out[i] = Product{Name: p.Name, Version: p.Version}
	}
	return out
}

func preview(p changes.Preview) Preview {
	steps := make([]PlannedStep, len(p.Steps))
	for i, s := range p.Steps {
		steps[i] = plannedStep(s)
	}
	return Preview{
		Change: p.ChangeID, Targets: p.Targets, Access: p.Access, Steps: steps,
		ApprovalReasons: nonNil(p.ApprovalReasons), Undoes: p.Undoes,
	}
}

func plannedStep(s changes.PlannedStep) PlannedStep {
	return PlannedStep{
		Position: s.Position, Name: s.Name,
		Stops: nonNil(s.Effects.Stops), Destroys: nonNil(s.Effects.Destroys), Undoable: s.Effects.Undoable, Reverts: s.Effects.Reverts,
	}
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

// network shows what Lanvoy read of a machine's network.
func network(n *machines.Network) *MachineNetwork {
	if n == nil {
		return nil
	}
	out := &MachineNetwork{
		Tool:       n.Tool,
		Interfaces: make([]NetworkInterface, len(n.Interfaces)),
		Routes:     make([]NetworkRoute, len(n.Routes)),
		Neighbors:  make([]NetworkNeighbor, len(n.Neighbors)),
	}
	for i, x := range n.Interfaces {
		addresses := x.Addresses
		if addresses == nil {
			addresses = []string{}
		}
		out.Interfaces[i] = NetworkInterface{
			Name: x.Name, Kind: x.Kind, Mac: x.MAC, Up: x.Up, Carrier: x.Carrier,
			Master: x.Master, Parent: x.Parent, VlanId: x.VLANID, Addresses: addresses, Switch: x.Switch,
		}
	}
	for i, r := range n.Routes {
		out.Routes[i] = NetworkRoute{Destination: r.Destination, Gateway: r.Gateway, Interface: r.Interface, Protocol: r.Protocol}
	}
	for i, nb := range n.Neighbors {
		out.Neighbors[i] = NetworkNeighbor{Address: nb.Address, Mac: nb.MAC, Interface: nb.Interface, State: nb.State}
	}
	if len(n.Lanvoy) > 0 {
		lanvoy := make([]LanvoyInterface, len(n.Lanvoy))
		for i, x := range n.Lanvoy {
			lanvoy[i] = LanvoyInterface{
				Kind: x.Kind, Name: x.Name, Cards: nonNil(x.Cards), Mode: x.Mode, Port: x.Port,
				Parent: x.Parent, Vlan: x.VLAN, Address: x.Address,
			}
			if x.Moved != nil {
				lanvoy[i].MovedFrom = x.Moved.Card
			}
		}
		out.Lanvoy = &lanvoy
	}
	return out
}
