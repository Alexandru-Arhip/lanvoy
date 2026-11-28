package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"

	"github.com/Alexandru-Arhip/lanvoy/internal/plan"
)

// planError answers the plan's refusals with their status.
func planError(err error) error {
	switch {
	case errors.Is(err, plan.ErrInvalid):
		return fail(http.StatusUnprocessableEntity, err)
	case errors.Is(err, plan.ErrInUse):
		return fail(http.StatusConflict, err)
	case errors.Is(err, plan.ErrNotFound):
		return fail(http.StatusNotFound, err)
	}
	return err
}

func addrText(a netip.Addr) string {
	if !a.IsValid() {
		return ""
	}
	return a.String()
}

// parseAddr reads an address, empty for none.
func parseAddr(what, text string) (netip.Addr, error) {
	if text == "" {
		return netip.Addr{}, nil
	}
	a, err := netip.ParseAddr(text)
	if err != nil || !a.Is4() {
		return netip.Addr{}, fail(http.StatusUnprocessableEntity, fmt.Errorf("the %s %q is not an IPv4 address", what, text))
	}
	return a, nil
}

func vlan(v plan.VLAN) Vlan { return Vlan{Id: v.ID, VlanId: v.VLANID, Name: v.Name} }

// GetPlan returns the address plan.
func (s *Server) GetPlan(ctx context.Context, _ GetPlanRequestObject) (GetPlanResponseObject, error) {
	p, err := s.Plan.Plan(ctx)
	if err != nil {
		return nil, err
	}
	out := GetPlan200JSONResponse{Vlans: make([]Vlan, len(p.VLANs)), Subnets: make([]PlanSubnet, len(p.Subnets)), Suggestions: make([]RangeSuggestion, len(p.Suggestions))}
	for i, sg := range p.Suggestions {
		out.Suggestions[i] = RangeSuggestion{Network: sg.Network.String(), On: sg.On, Gateway: addrText(sg.Gateway)}
	}
	for i, v := range p.VLANs {
		out.Vlans[i] = vlan(v)
	}
	for i, sn := range p.Subnets {
		ps := PlanSubnet{
			Id: sn.ID, Network: sn.Network.String(), Gateway: addrText(sn.Gateway), Domain: sn.Domain, Purpose: sn.Purpose, NextFree: addrText(sn.NextFree),
			DnsServers: make([]string, len(sn.DNSServers)), Reserved: make([]ReservedRange, len(sn.Reserved)), Assignments: make([]Assignment, len(sn.Assignments)),
			Scanning: sn.Scanning, Unknown: make([]UnknownAddress, len(sn.Unknown)),
		}
		for j, u := range sn.Unknown {
			ps.Unknown[j] = UnknownAddress{Address: u.Address.String(), Mac: u.MAC, SeenBy: u.SeenBy, LastSeen: u.LastSeen, Conflict: u.Conflict}
		}
		if sn.VLAN != nil {
			v := vlan(*sn.VLAN)
			ps.Vlan = &v
		}
		for j, d := range sn.DNSServers {
			ps.DnsServers[j] = d.String()
		}
		for j, r := range sn.Reserved {
			ps.Reserved[j] = ReservedRange{Id: r.ID, First: r.First.String(), Last: r.Last.String(), Purpose: r.Purpose}
		}
		for j, a := range sn.Assignments {
			ps.Assignments[j] = Assignment{Id: a.ID, Address: a.Address.String(), Machine: a.Machine, HostName: a.HostName, Interface: a.Interface, Device: a.Device, Note: a.Note}
		}
		out.Subnets[i] = ps
	}
	return out, nil
}

// AddVlan adds a VLAN to the plan.
func (s *Server) AddVlan(ctx context.Context, req AddVlanRequestObject) (AddVlanResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the VLAN's ID and name"))
	}
	id, err := s.Plan.AddVLAN(ctx, session(ctx).PersonID, req.Body.VlanId, req.Body.Name)
	if err != nil {
		return nil, planError(err)
	}
	return AddVlan201JSONResponse{Id: id}, nil
}

// RenameVlan renames a VLAN.
func (s *Server) RenameVlan(ctx context.Context, req RenameVlanRequestObject) (RenameVlanResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the name"))
	}
	if err := s.Plan.RenameVLAN(ctx, session(ctx).PersonID, req.Vlan, req.Body.Name); err != nil {
		return nil, planError(err)
	}
	return RenameVlan204Response{}, nil
}

// RemoveVlan removes a VLAN no subnet is on.
func (s *Server) RemoveVlan(ctx context.Context, req RemoveVlanRequestObject) (RemoveVlanResponseObject, error) {
	if err := s.Plan.RemoveVLAN(ctx, session(ctx).PersonID, req.Vlan); err != nil {
		return nil, planError(err)
	}
	return RemoveVlan204Response{}, nil
}

// subnetInput reads what an engineer entered of a subnet.
func subnetInput(f SubnetFields, withNetwork bool) (plan.SubnetInput, error) {
	in := plan.SubnetInput{VLAN: f.Vlan, Purpose: f.Purpose, Domain: value(f.Domain)}
	if withNetwork {
		network, err := netip.ParsePrefix(f.Network)
		if err != nil {
			return plan.SubnetInput{}, fail(http.StatusUnprocessableEntity, fmt.Errorf("%q is not a range, such as 10.20.0.0/24", f.Network))
		}
		in.Network = network
	}
	var err error
	if in.Gateway, err = parseAddr("gateway", f.Gateway); err != nil {
		return plan.SubnetInput{}, err
	}
	for _, d := range f.DnsServers {
		a, err := parseAddr("DNS server", d)
		if err != nil {
			return plan.SubnetInput{}, err
		}
		if a.IsValid() {
			in.DNSServers = append(in.DNSServers, a)
		}
	}
	return in, nil
}

// AddSubnet adds a subnet to the plan.
func (s *Server) AddSubnet(ctx context.Context, req AddSubnetRequestObject) (AddSubnetResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the subnet"))
	}
	in, err := subnetInput(*req.Body, true)
	if err != nil {
		return nil, err
	}
	id, err := s.Plan.AddSubnet(ctx, session(ctx).PersonID, in)
	if err != nil {
		return nil, planError(err)
	}
	return AddSubnet201JSONResponse{Id: id}, nil
}

// EditSubnet edits a subnet; its range stays.
func (s *Server) EditSubnet(ctx context.Context, req EditSubnetRequestObject) (EditSubnetResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the subnet"))
	}
	in, err := subnetInput(*req.Body, false)
	if err != nil {
		return nil, err
	}
	if err := s.Plan.EditSubnet(ctx, session(ctx).PersonID, req.Subnet, in); err != nil {
		return nil, planError(err)
	}
	return EditSubnet204Response{}, nil
}

// RemoveSubnet removes a subnet that holds no assignments.
func (s *Server) RemoveSubnet(ctx context.Context, req RemoveSubnetRequestObject) (RemoveSubnetResponseObject, error) {
	if err := s.Plan.RemoveSubnet(ctx, session(ctx).PersonID, req.Subnet); err != nil {
		return nil, planError(err)
	}
	return RemoveSubnet204Response{}, nil
}

// ReserveRange reserves a range of a subnet.
func (s *Server) ReserveRange(ctx context.Context, req ReserveRangeRequestObject) (ReserveRangeResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the range"))
	}
	first, err := parseAddr("first address", req.Body.First)
	if err != nil {
		return nil, err
	}
	last, err := parseAddr("last address", req.Body.Last)
	if err != nil {
		return nil, err
	}
	id, err := s.Plan.Reserve(ctx, session(ctx).PersonID, req.Subnet, plan.Range{First: first, Last: last, Purpose: req.Body.Purpose})
	if err != nil {
		return nil, planError(err)
	}
	return ReserveRange201JSONResponse{Id: id}, nil
}

// RemoveReservedRange removes a reserved range.
func (s *Server) RemoveReservedRange(ctx context.Context, req RemoveReservedRangeRequestObject) (RemoveReservedRangeResponseObject, error) {
	if err := s.Plan.Unreserve(ctx, session(ctx).PersonID, req.Range); err != nil {
		return nil, planError(err)
	}
	return RemoveReservedRange204Response{}, nil
}

// AssignAddress assigns an address to a machine's interface or a device.
func (s *Server) AssignAddress(ctx context.Context, req AssignAddressRequestObject) (AssignAddressResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the address, and the machine and interface or the device"))
	}
	address, err := parseAddr("address", req.Body.Address)
	if err != nil {
		return nil, err
	}
	id, err := s.Plan.Assign(ctx, session(ctx).PersonID, plan.AssignmentInput{
		Address: address, Machine: req.Body.Machine, Interface: req.Body.Interface, Device: req.Body.Device, Note: req.Body.Note,
	})
	if err != nil {
		return nil, planError(err)
	}
	return AssignAddress201JSONResponse{Id: id}, nil
}

// UnassignAddress removes an assignment.
func (s *Server) UnassignAddress(ctx context.Context, req UnassignAddressRequestObject) (UnassignAddressResponseObject, error) {
	if err := s.Plan.Unassign(ctx, session(ctx).PersonID, req.Assignment); err != nil {
		return nil, planError(err)
	}
	return UnassignAddress204Response{}, nil
}

// SetScanning switches scanning of a subnet on or off; only admins may.
func (s *Server) SetScanning(ctx context.Context, req SetScanningRequestObject) (SetScanningResponseObject, error) {
	if err := onlyAdmins(ctx, "switch scanning on or off"); err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send whether scanning is on"))
	}
	if err := s.Plan.SetScanning(ctx, session(ctx).PersonID, req.Subnet, req.Body.On); err != nil {
		return nil, planError(err)
	}
	return SetScanning204Response{}, nil
}

// PreviewScan previews scanning a subnet whose scanning is on.
func (s *Server) PreviewScan(ctx context.Context, req PreviewScanRequestObject) (PreviewScanResponseObject, error) {
	p, err := s.Engine.Preview(ctx, session(ctx).PersonID, plan.ScanKind, plan.ScanParameters{Subnet: req.Subnet})
	if err != nil {
		if errors.Is(err, plan.ErrNotFound) {
			return nil, fail(http.StatusNotFound, err)
		}
		return nil, previewError(err)
	}
	return PreviewScan201JSONResponse{PreviewedJSONResponse(preview(p))}, nil
}

// DismissSuggestion dismisses a suggested range as no part of the plan.
func (s *Server) DismissSuggestion(ctx context.Context, req DismissSuggestionRequestObject) (DismissSuggestionResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the range"))
	}
	network, err := netip.ParsePrefix(req.Body.Network)
	if err != nil {
		return nil, fail(http.StatusUnprocessableEntity, fmt.Errorf("%q is not a range", req.Body.Network))
	}
	if err := s.Plan.Dismiss(ctx, session(ctx).PersonID, network); err != nil {
		return nil, planError(err)
	}
	return DismissSuggestion204Response{}, nil
}
