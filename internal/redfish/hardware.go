package redfish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Health is how a part reports itself, in Redfish's words; empty when it
// does not say.
type Health string

// The healths Redfish defines.
const (
	OK       Health = "OK"
	Warning  Health = "Warning"
	Critical Health = "Critical"
)

// Identity is what identifies the system an interface manages, and what it
// is called.
type Identity struct {
	UUID         string `json:"uuid"`
	SerialNumber string `json:"serialNumber"`
	Manufacturer string `json:"manufacturer"`
	Model        string `json:"model"`
	// HostName is the name the system reports, if it reports one; Name is
	// the interface's own name for it.
	HostName string `json:"hostName"`
	Name     string `json:"name"`
}

// State is what each round of reads takes: the power and the health of the
// whole system, and its UUID, which tells it is still the same system.
type State struct {
	Power  string `json:"power"`
	Health Health `json:"health"`
	UUID   string `json:"-"`
}

// Hardware is what the full read takes.
type Hardware struct {
	Identity
	Processors   []Processor   `json:"processors"`
	MemoryGiB    float64       `json:"memoryGiB"`
	Memory       []Module      `json:"memory"`
	Disks        []Disk        `json:"disks"`
	NetworkCards []NetworkCard `json:"networkCards"`
	Firmware     []Firmware    `json:"firmware"`
	Sensors      []Sensor      `json:"sensors"`
}

// Processor is one processor.
type Processor struct {
	Name    string `json:"name"`
	Model   string `json:"model"`
	Cores   int    `json:"cores"`
	Threads int    `json:"threads"`
	Health  Health `json:"health"`
}

// Module is one memory module.
type Module struct {
	Name        string `json:"name"`
	CapacityMiB int    `json:"capacityMiB"`
	Type        string `json:"type"`
	Health      Health `json:"health"`
}

// Disk is one disk.
type Disk struct {
	Name          string `json:"name"`
	Model         string `json:"model"`
	SerialNumber  string `json:"serialNumber"`
	CapacityBytes int64  `json:"capacityBytes"`
	Media         string `json:"media"`
	Health        Health `json:"health"`
}

// NetworkCard is one network card's port.
type NetworkCard struct {
	Name      string `json:"name"`
	MAC       string `json:"mac"`
	SpeedMbps int    `json:"speedMbps"`
	Link      string `json:"link"`
	Health    Health `json:"health"`
}

// Firmware is one firmware's version.
type Firmware struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Sensor is one sensor and what it reads.
type Sensor struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Reading string `json:"reading"`
	Health  Health `json:"health"`
}

// The kinds of sensors.
const (
	Temperature = "temperature"
	Fan         = "fan"
	PowerSupply = "power supply"
)

// Trouble is a part that is not healthy.
type Trouble struct {
	Part   string
	Health Health
}

// Troubles lists the parts that report a warning or a critical state.
func (h Hardware) Troubles() []Trouble {
	var found []Trouble
	add := func(part string, health Health) {
		if health == Warning || health == Critical {
			found = append(found, Trouble{part, health})
		}
	}
	for _, p := range h.Processors {
		add("processor "+p.Name, p.Health)
	}
	for _, m := range h.Memory {
		add("memory module "+m.Name, m.Health)
	}
	for _, d := range h.Disks {
		add("disk "+d.Name, d.Health)
	}
	for _, n := range h.NetworkCards {
		add("network card "+n.Name, n.Health)
	}
	for _, s := range h.Sensors {
		add(s.Kind+" "+s.Name, s.Health)
	}
	return found
}

// Redfish's resources, as far as Lanvoy reads them.

type link struct {
	ID string `json:"@odata.id"`
}

type collection struct {
	Members []link `json:"Members"`
}

type status struct {
	State        string `json:"State"`
	Health       Health `json:"Health"`
	HealthRollup Health `json:"HealthRollup"`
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
	Links              struct {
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

func (s system) health() Health {
	if s.Status.HealthRollup != "" {
		return s.Status.HealthRollup
	}
	return s.Status.Health
}

func (s system) identity() Identity {
	return Identity{
		UUID: strings.ToLower(s.UUID), SerialNumber: strings.TrimSpace(s.SerialNumber),
		Manufacturer: s.Manufacturer, Model: s.Model, HostName: s.HostName, Name: s.Name,
	}
}

// System finds the one system the interface manages, and reads what
// identifies it. It returns the system's path, which the other reads take.
func (c *Client) System(ctx context.Context) (string, Identity, error) {
	var r serviceRoot
	if err := c.get(ctx, root, &r); err != nil {
		return "", Identity{}, err
	}
	if r.Systems == nil {
		return "", Identity{}, errors.New("the management interface lists no systems")
	}
	var systems collection
	if err := c.get(ctx, r.Systems.ID, &systems); err != nil {
		return "", Identity{}, err
	}
	if len(systems.Members) != 1 {
		return "", Identity{}, fmt.Errorf("the management interface manages %d systems; Lanvoy connects interfaces that manage one machine", len(systems.Members))
	}
	var s system
	if err := c.get(ctx, systems.Members[0].ID, &s); err != nil {
		return "", Identity{}, err
	}
	return systems.Members[0].ID, s.identity(), nil
}

// State reads the system's power and health.
func (c *Client) State(ctx context.Context, systemPath string) (State, error) {
	var s system
	if err := c.get(ctx, systemPath, &s); err != nil {
		return State{}, err
	}
	return State{Power: s.PowerState, Health: s.health(), UUID: strings.ToLower(s.UUID)}, nil
}

// Hardware reads the system's hardware, firmware and sensors. A part the
// interface does not offer is left out; a part it offers but fails to give
// fails the read, so a passing failure never looks like hardware removed.
func (c *Client) Hardware(ctx context.Context, systemPath string) (Hardware, State, error) {
	var s system
	if err := c.get(ctx, systemPath, &s); err != nil {
		return Hardware{}, State{}, err
	}
	h := Hardware{Identity: s.identity(), MemoryGiB: s.MemorySummary.TotalSystemMemoryGiB}
	st := State{Power: s.PowerState, Health: s.health(), UUID: strings.ToLower(s.UUID)}
	steps := []func(context.Context, system, *Hardware) error{
		c.processors, c.memory, c.disks, c.networkCards, c.sensors, c.firmware,
	}
	for _, step := range steps {
		if err := step(ctx, s, &h); err != nil {
			return Hardware{}, State{}, err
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

func (c *Client) processors(ctx context.Context, s system, h *Hardware) error {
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
		h.Processors = append(h.Processors, Processor{
			Name: first(p.Socket, p.ID), Model: known(p.Model),
			Cores: int(p.TotalCores), Threads: int(p.TotalThreads), Health: p.Status.Health,
		})
	}
	return nil
}

func (c *Client) memory(ctx context.Context, s system, h *Hardware) error {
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
		h.Memory = append(h.Memory, Module{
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

func (d drive) disk() Disk {
	return Disk{
		Name: first(d.Name, d.ID), Model: d.Model, SerialNumber: d.SerialNumber,
		CapacityBytes: int64(d.CapacityBytes), Media: d.MediaType, Health: d.Status.Health,
	}
}

// disks reads the disks from Storage, or from SimpleStorage on interfaces
// that offer only that.
func (c *Client) disks(ctx context.Context, s system, h *Hardware) error {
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

func (c *Client) networkCards(ctx context.Context, s system, h *Hardware) error {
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
		h.NetworkCards = append(h.NetworkCards, NetworkCard{
			Name: first(n.ID, n.Name), MAC: strings.ToLower(n.MACAddress), SpeedMbps: int(n.SpeedMbps),
			Link: n.LinkStatus, Health: n.Status.Health,
		})
	}
	return nil
}

// sensors reads the temperatures, fans and power supplies of the system's
// chassis.
func (c *Client) sensors(ctx context.Context, s system, h *Hardware) error {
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
				h.Sensors = append(h.Sensors, Sensor{Kind: Temperature, Name: t.Name, Reading: value(t.ReadingCelsius, "°C"), Health: t.Status.Health})
			}
		}
		for _, f := range thermal.Fans {
			if !f.Status.absent() {
				h.Sensors = append(h.Sensors, Sensor{Kind: Fan, Name: first(f.Name, f.FanName), Reading: value(f.Reading, f.ReadingUnits), Health: f.Status.Health})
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
				h.Sensors = append(h.Sensors, Sensor{Kind: PowerSupply, Name: p.Name, Health: p.Status.Health})
			}
		}
	}
	return nil
}

// firmware reads the firmware inventory; where the interface keeps none,
// the system's BIOS version and the interface's own firmware version.
func (c *Client) firmware(ctx context.Context, s system, h *Hardware) error {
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
				h.Firmware = append(h.Firmware, Firmware{Name: first(i.Name, i.ID), Version: i.Version})
			}
		}
	}
	if len(h.Firmware) > 0 {
		return nil
	}
	if s.BiosVersion != "" {
		h.Firmware = append(h.Firmware, Firmware{Name: "BIOS", Version: s.BiosVersion})
	}
	if len(s.Links.ManagedBy) > 0 {
		var manager struct {
			FirmwareVersion string `json:"FirmwareVersion"`
		}
		if err := c.get(ctx, s.Links.ManagedBy[0].ID, &manager); err != nil && !missing(err) {
			return err
		}
		if manager.FirmwareVersion != "" {
			h.Firmware = append(h.Firmware, Firmware{Name: "Management interface", Version: manager.FirmwareVersion})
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

// MarshalJSON keeps the lists in a stored reading never null, so a part
// added later compares against an empty list.
func (h Hardware) MarshalJSON() ([]byte, error) {
	type plain Hardware
	p := plain(h)
	p.Processors = nonNil(p.Processors)
	p.Memory = nonNil(p.Memory)
	p.Disks = nonNil(p.Disks)
	p.NetworkCards = nonNil(p.NetworkCards)
	p.Firmware = nonNil(p.Firmware)
	p.Sensors = nonNil(p.Sensors)
	return json.Marshal(p)
}

func nonNil[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}
