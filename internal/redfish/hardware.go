package redfish

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/management"
)

// Redfish's resources, as far as Lanvoy reads them.

type link struct {
	ID string `json:"@odata.id"`
}

type collection struct {
	Members []link `json:"Members"`
}

type status struct {
	State        string            `json:"State"`
	Health       management.Health `json:"Health"`
	HealthRollup management.Health `json:"HealthRollup"`
}

// absent reports whether a slot holds nothing.
func (s status) absent() bool { return s.State == "Absent" }

// count is a number some interfaces send as a string.
type count int64

func (c *count) UnmarshalJSON(b []byte) error {
	text := strings.Trim(string(b), `"`)
	if text == "" || text == "null" {
		return nil
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil //nolint:nilerr // A count that is no number is one the interface does not know.
	}
	*c = count(f)
	return nil
}

type serviceRoot struct {
	Systems        *link `json:"Systems"`
	AccountService *link `json:"AccountService"`
	UpdateService  *link `json:"UpdateService"`
}

type system struct {
	ID           string `json:"@odata.id"`
	UUID         string `json:"UUID"`
	SerialNumber string `json:"SerialNumber"`
	Manufacturer string `json:"Manufacturer"`
	Model        string `json:"Model"`
	HostName     string `json:"HostName"`
	Name         string `json:"Name"`
	BiosVersion  string `json:"BiosVersion"`
	PowerState   string `json:"PowerState"`
	Status       status `json:"Status"`

	MemorySummary struct {
		TotalSystemMemoryGiB float64 `json:"TotalSystemMemoryGiB"`
	} `json:"MemorySummary"`

	Processors         *link `json:"Processors"`
	Memory             *link `json:"Memory"`
	Storage            *link `json:"Storage"`
	SimpleStorage      *link `json:"SimpleStorage"`
	EthernetInterfaces *link `json:"EthernetInterfaces"`
	VirtualMedia       *link `json:"VirtualMedia"`
	Boot               struct {
		Allowed []string `json:"BootSourceOverrideTarget@Redfish.AllowableValues"`
	} `json:"Boot"`
	Links struct {
		Chassis   []link `json:"Chassis"`
		ManagedBy []link `json:"ManagedBy"`
	} `json:"Links"`
	Actions struct {
		Reset struct {
			Target  string   `json:"target"`
			Allowed []string `json:"ResetType@Redfish.AllowableValues"`
		} `json:"#ComputerSystem.Reset"`
	} `json:"Actions"`
}

func (s system) health() management.Health {
	if s.Status.HealthRollup != "" {
		return s.Status.HealthRollup
	}
	return s.Status.Health
}

func (s system) identity() management.Identity {
	return management.Identity{
		UUID: strings.ToLower(s.UUID), SerialNumber: strings.TrimSpace(s.SerialNumber),
		Manufacturer: s.Manufacturer, Model: s.Model, HostName: s.HostName, Name: s.Name,
	}
}

// System finds the one system the interface manages, and reads what
// identifies it. It returns the system's path, which the other reads take.
func (c *Client) System(ctx context.Context) (string, management.Identity, error) {
	var r serviceRoot
	if err := c.get(ctx, root, &r); err != nil {
		return "", management.Identity{}, err
	}
	if r.Systems == nil {
		return "", management.Identity{}, errors.New("the management interface lists no systems")
	}
	var systems collection
	if err := c.get(ctx, r.Systems.ID, &systems); err != nil {
		return "", management.Identity{}, err
	}
	if len(systems.Members) != 1 {
		return "", management.Identity{}, fmt.Errorf("the management interface manages %d systems; Lanvoy connects interfaces that manage one machine", len(systems.Members))
	}
	var s system
	if err := c.get(ctx, systems.Members[0].ID, &s); err != nil {
		return "", management.Identity{}, err
	}
	return systems.Members[0].ID, s.identity(), nil
}

// State reads the system's power and health.
func (c *Client) State(ctx context.Context, systemPath string) (management.State, error) {
	var s system
	if err := c.get(ctx, systemPath, &s); err != nil {
		return management.State{}, err
	}
	return management.State{Power: s.PowerState, Health: s.health(), UUID: strings.ToLower(s.UUID)}, nil
}

// Hardware reads the system's hardware, firmware and sensors. A part the
// interface does not offer is left out; a part it offers but fails to give
// fails the read, so a passing failure never looks like hardware removed.
func (c *Client) Hardware(ctx context.Context, systemPath string) (management.Hardware, management.State, error) {
	var s system
	if err := c.get(ctx, systemPath, &s); err != nil {
		return management.Hardware{}, management.State{}, err
	}
	h := management.Hardware{Identity: s.identity(), MemoryGiB: s.MemorySummary.TotalSystemMemoryGiB}
	st := management.State{Power: s.PowerState, Health: s.health(), UUID: strings.ToLower(s.UUID)}
	steps := []func(context.Context, system, *management.Hardware) error{
		c.processors, c.memory, c.disks, c.networkCards, c.sensors, c.firmware,
	}
	for _, step := range steps {
		if err := step(ctx, s, &h); err != nil {
			return management.Hardware{}, management.State{}, err
		}
	}
	return h, st, nil
}

// members reads each member of the collection at l into a T, in the
// interface's order. A collection the interface links to but does not have
// is empty.
func members[T any](ctx context.Context, c *Client, l *link) ([]T, error) {
	if l == nil || l.ID == "" {
		return nil, nil
	}
	var list collection
	if err := c.get(ctx, l.ID, &list); err != nil {
		if missing(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]T, 0, len(list.Members))
	for _, m := range list.Members {
		var v T
		if err := c.get(ctx, m.ID, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (c *Client) processors(ctx context.Context, s system, h *management.Hardware) error {
	type processor struct {
		ID           string `json:"Id"`
		Socket       string `json:"Socket"`
		Model        string `json:"Model"`
		ProcessorTyp string `json:"ProcessorType"`
		TotalCores   count  `json:"TotalCores"`
		TotalThreads count  `json:"TotalThreads"`
		Status       status `json:"Status"`
	}
	list, err := members[processor](ctx, c, s.Processors)
	if err != nil {
		return err
	}
	for _, p := range list {
		if p.Status.absent() || (p.ProcessorTyp != "" && p.ProcessorTyp != "CPU") {
			continue
		}
		h.Processors = append(h.Processors, management.Processor{
			Name: first(p.Socket, p.ID), Model: known(p.Model),
			Cores: int(p.TotalCores), Threads: int(p.TotalThreads), Health: p.Status.Health,
		})
	}
	return nil
}

func (c *Client) memory(ctx context.Context, s system, h *management.Hardware) error {
	type module struct {
		ID               string `json:"Id"`
		Name             string `json:"Name"`
		DeviceLocator    string `json:"DeviceLocator"`
		CapacityMiB      count  `json:"CapacityMiB"`
		MemoryDeviceType string `json:"MemoryDeviceType"`
		Status           status `json:"Status"`
	}
	list, err := members[module](ctx, c, s.Memory)
	if err != nil {
		return err
	}
	for _, m := range list {
		if m.Status.absent() || m.CapacityMiB == 0 {
			continue
		}
		h.Memory = append(h.Memory, management.Module{
			Name: first(m.DeviceLocator, m.Name, m.ID), CapacityMiB: int(m.CapacityMiB),
			Type: m.MemoryDeviceType, Health: m.Status.Health,
		})
	}
	return nil
}

type drive struct {
	ID            string `json:"Id"`
	Name          string `json:"Name"`
	Model         string `json:"Model"`
	SerialNumber  string `json:"SerialNumber"`
	CapacityBytes count  `json:"CapacityBytes"`
	MediaType     string `json:"MediaType"`
	Status        status `json:"Status"`
}

func (d drive) disk() management.Disk {
	return management.Disk{
		Name: first(d.Name, d.ID), Model: d.Model, SerialNumber: d.SerialNumber,
		CapacityBytes: int64(d.CapacityBytes), Media: d.MediaType, Health: d.Status.Health,
	}
}

// disks reads the disks from Storage, or from SimpleStorage on interfaces
// that offer only that.
func (c *Client) disks(ctx context.Context, s system, h *management.Hardware) error {
	type storage struct {
		Drives []link `json:"Drives"`
	}
	controllers, err := members[storage](ctx, c, s.Storage)
	if err != nil {
		return err
	}
	if len(controllers) > 0 {
		for _, ctl := range controllers {
			for _, l := range ctl.Drives {
				var d drive
				if err := c.get(ctx, l.ID, &d); err != nil {
					return err
				}
				if !d.Status.absent() {
					h.Disks = append(h.Disks, d.disk())
				}
			}
		}
		return nil
	}
	type simple struct {
		Devices []drive `json:"Devices"`
	}
	simples, err := members[simple](ctx, c, s.SimpleStorage)
	if err != nil {
		return err
	}
	for _, ctl := range simples {
		for _, d := range ctl.Devices {
			if !d.Status.absent() {
				h.Disks = append(h.Disks, d.disk())
			}
		}
	}
	return nil
}

func (c *Client) networkCards(ctx context.Context, s system, h *management.Hardware) error {
	type card struct {
		ID         string `json:"Id"`
		Name       string `json:"Name"`
		MACAddress string `json:"MACAddress"`
		SpeedMbps  count  `json:"SpeedMbps"`
		LinkStatus string `json:"LinkStatus"`
		Status     status `json:"Status"`
	}
	list, err := members[card](ctx, c, s.EthernetInterfaces)
	if err != nil {
		return err
	}
	for _, n := range list {
		if n.Status.absent() {
			continue
		}
		h.NetworkCards = append(h.NetworkCards, management.NetworkCard{
			Name: first(n.ID, n.Name), MAC: strings.ToLower(n.MACAddress), SpeedMbps: int(n.SpeedMbps),
			Link: n.LinkStatus, Health: n.Status.Health,
		})
	}
	return nil
}

// sensors reads the temperatures, fans and power supplies of the system's
// chassis.
func (c *Client) sensors(ctx context.Context, s system, h *management.Hardware) error {
	if len(s.Links.Chassis) == 0 {
		return nil
	}
	var chassis struct {
		Thermal *link `json:"Thermal"`
		Power   *link `json:"Power"`
	}
	if err := c.get(ctx, s.Links.Chassis[0].ID, &chassis); err != nil {
		return err
	}
	type reading struct {
		Name           string   `json:"Name"`
		FanName        string   `json:"FanName"`
		ReadingCelsius *float64 `json:"ReadingCelsius"`
		Reading        *float64 `json:"Reading"`
		ReadingUnits   string   `json:"ReadingUnits"`
		Status         status   `json:"Status"`
	}
	if chassis.Thermal != nil {
		var thermal struct {
			Temperatures []reading `json:"Temperatures"`
			Fans         []reading `json:"Fans"`
		}
		if err := c.get(ctx, chassis.Thermal.ID, &thermal); err != nil && !missing(err) {
			return err
		}
		for _, t := range thermal.Temperatures {
			if !t.Status.absent() {
				h.Sensors = append(h.Sensors, management.Sensor{Kind: management.Temperature, Name: t.Name, Reading: value(t.ReadingCelsius, "°C"), Health: t.Status.Health})
			}
		}
		for _, f := range thermal.Fans {
			if !f.Status.absent() {
				h.Sensors = append(h.Sensors, management.Sensor{Kind: management.Fan, Name: first(f.Name, f.FanName), Reading: value(f.Reading, f.ReadingUnits), Health: f.Status.Health})
			}
		}
	}
	if chassis.Power != nil {
		var power struct {
			PowerSupplies []reading `json:"PowerSupplies"`
		}
		if err := c.get(ctx, chassis.Power.ID, &power); err != nil && !missing(err) {
			return err
		}
		for _, p := range power.PowerSupplies {
			if !p.Status.absent() {
				h.Sensors = append(h.Sensors, management.Sensor{Kind: management.PowerSupply, Name: p.Name, Health: p.Status.Health})
			}
		}
	}
	return nil
}

// firmware reads the firmware inventory; where the interface keeps none,
// the system's BIOS version and the interface's own firmware version.
func (c *Client) firmware(ctx context.Context, s system, h *management.Hardware) error {
	var r serviceRoot
	if err := c.get(ctx, root, &r); err != nil {
		return err
	}
	if r.UpdateService != nil {
		var update struct {
			FirmwareInventory *link `json:"FirmwareInventory"`
		}
		if err := c.get(ctx, r.UpdateService.ID, &update); err != nil && !missing(err) {
			return err
		}
		type item struct {
			ID      string `json:"Id"`
			Name    string `json:"Name"`
			Version string `json:"Version"`
		}
		list, err := members[item](ctx, c, update.FirmwareInventory)
		if err != nil {
			return err
		}
		for _, i := range list {
			if i.Version != "" {
				h.Firmware = append(h.Firmware, management.Firmware{Name: first(i.Name, i.ID), Version: i.Version})
			}
		}
	}
	if len(h.Firmware) > 0 {
		return nil
	}
	if s.BiosVersion != "" {
		h.Firmware = append(h.Firmware, management.Firmware{Name: "BIOS", Version: s.BiosVersion})
	}
	if len(s.Links.ManagedBy) > 0 {
		var manager struct {
			FirmwareVersion string `json:"FirmwareVersion"`
		}
		if err := c.get(ctx, s.Links.ManagedBy[0].ID, &manager); err != nil && !missing(err) {
			return err
		}
		if manager.FirmwareVersion != "" {
			h.Firmware = append(h.Firmware, management.Firmware{Name: "Management interface", Version: manager.FirmwareVersion})
		}
	}
	return nil
}

// first returns the first of values that is not empty.
func first(values ...string) string {
	i := slices.IndexFunc(values, func(v string) bool { return strings.TrimSpace(v) != "" })
	if i < 0 {
		return ""
	}
	return strings.TrimSpace(values[i])
}

// known drops the placeholders some interfaces give for what they do not
// know.
func known(v string) string {
	if strings.EqualFold(strings.TrimSpace(v), "N/A") {
		return ""
	}
	return strings.TrimSpace(v)
}

// value writes a reading with its unit, or nothing for none.
func value(v *float64, unit string) string {
	if v == nil {
		return ""
	}
	text := strconv.FormatFloat(*v, 'f', -1, 64)
	if unit == "" {
		return text
	}
	if unit == "°C" {
		return text + " °C"
	}
	return text + " " + unit
}
