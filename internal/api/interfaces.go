package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
)

// PreviewConnectInterface previews connecting a machine's management
// interface with kept credentials.
func (s *Server) PreviewConnectInterface(ctx context.Context, req PreviewConnectInterfaceRequestObject) (PreviewConnectInterfaceResponseObject, error) {
	if req.Body == nil {
		return nil, fail(http.StatusBadRequest, errors.New("send the address and the credentials' handle"))
	}
	p, err := s.preview(ctx, machines.ConnectInterfaceKind, machines.ConnectInterfaceParameters{
		Protocol: string(req.Body.Protocol), Address: req.Body.Address, Credentials: req.Body.Credentials,
		RequestedBy: session(ctx).PersonID,
	})
	if err != nil {
		return nil, err
	}
	return PreviewConnectInterface201JSONResponse{p}, nil
}

// PreviewPowerOn previews powering machines on.
func (s *Server) PreviewPowerOn(ctx context.Context, req PreviewPowerOnRequestObject) (PreviewPowerOnResponseObject, error) {
	p, err := s.previewPower(ctx, machines.PowerOnKind, req.Body)
	if err != nil {
		return nil, err
	}
	return PreviewPowerOn201JSONResponse{p}, nil
}

// PreviewShutDown previews shutting machines down.
func (s *Server) PreviewShutDown(ctx context.Context, req PreviewShutDownRequestObject) (PreviewShutDownResponseObject, error) {
	p, err := s.previewPower(ctx, machines.ShutDownKind, req.Body)
	if err != nil {
		return nil, err
	}
	return PreviewShutDown201JSONResponse{p}, nil
}

// PreviewForceOff previews cutting machines' power.
func (s *Server) PreviewForceOff(ctx context.Context, req PreviewForceOffRequestObject) (PreviewForceOffResponseObject, error) {
	p, err := s.previewPower(ctx, machines.ForceOffKind, req.Body)
	if err != nil {
		return nil, err
	}
	return PreviewForceOff201JSONResponse{p}, nil
}

func (s *Server) previewPower(ctx context.Context, kind string, body *MachinesRequest) (PreviewedJSONResponse, error) {
	if body == nil {
		return PreviewedJSONResponse{}, fail(http.StatusBadRequest, errors.New("send the machines"))
	}
	return s.preview(ctx, kind, machines.PowerParameters{Machines: body.Machines})
}

func optionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func optionalID(id int64) *int64 {
	if id == 0 {
		return nil
	}
	return &id
}

func managementInterface(i *machines.ManagementInterface) *ManagementInterface {
	if i == nil {
		return nil
	}
	var suite *int
	if i.CipherSuite != 0 {
		n := int(i.CipherSuite)
		suite = &n
	}
	var console *ConsoleAccess
	if i.Console != nil {
		console = &ConsoleAccess{Address: i.Console.Address, Note: i.Console.Note}
	}
	return &ManagementInterface{
		Console:  console,
		Protocol: ManagementInterfaceProtocol(i.Protocol), Address: i.Address, Certificate: i.Certificate, CipherSuite: suite,
		Uuid: i.UUID, SerialNumber: i.SerialNumber, ConnectedAt: i.ConnectedAt, ReadAt: optionalTime(i.ReadAt),
		Power: i.State.Power, Health: string(i.State.Health),
		Reachable: i.Reachable, MissedReads: i.MissedReads, ReadError: i.ReadError,
		Hardware: hardware(i.Hardware), HardwareReadAt: optionalTime(i.HardwareReadAt), HardwareError: i.HardwareError,
		VirtualMedia: i.VirtualMedia,
	}
}

func hardware(h *management.Hardware) *Hardware {
	if h == nil {
		return nil
	}
	out := &Hardware{
		Manufacturer: h.Manufacturer, Model: h.Model, MemoryGiB: h.MemoryGiB,
		Processors: make([]Processor, len(h.Processors)), Memory: make([]MemoryModule, len(h.Memory)),
		Disks: make([]Disk, len(h.Disks)), NetworkCards: make([]NetworkCard, len(h.NetworkCards)),
		Firmware: make([]Firmware, len(h.Firmware)), Sensors: make([]Sensor, len(h.Sensors)),
	}
	for i, p := range h.Processors {
		out.Processors[i] = Processor{Name: p.Name, Model: p.Model, Cores: p.Cores, Threads: p.Threads, Health: string(p.Health)}
	}
	for i, m := range h.Memory {
		out.Memory[i] = MemoryModule{Name: m.Name, CapacityMiB: m.CapacityMiB, Type: m.Type, Health: string(m.Health)}
	}
	for i, d := range h.Disks {
		out.Disks[i] = Disk{Name: d.Name, Model: d.Model, SerialNumber: d.SerialNumber, CapacityBytes: d.CapacityBytes, Media: d.Media, Health: string(d.Health)}
	}
	for i, n := range h.NetworkCards {
		out.NetworkCards[i] = NetworkCard{Name: n.Name, Mac: n.MAC, SpeedMbps: n.SpeedMbps, Link: n.Link, Health: string(n.Health)}
	}
	for i, f := range h.Firmware {
		out.Firmware[i] = Firmware{Name: f.Name, Version: f.Version}
	}
	for i, s := range h.Sensors {
		out.Sensors[i] = Sensor{Kind: SensorKind(s.Kind), Name: s.Name, Reading: s.Reading, Health: string(s.Health)}
	}
	return out
}
