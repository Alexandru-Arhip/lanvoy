// Package management holds what Lanvoy reads from a machine's management
// interface, whichever protocol it speaks, as design/features/bare-metal.md
// describes it: the power, the health, the hardware, the firmware and the
// sensors; and what connecting one needs from both protocols, Lanvoy's own
// password.
package management

import (
	"crypto/rand"
	"encoding/json"
	"math/big"
	"strings"
)

// The power states Lanvoy keeps: on or off. Interfaces that report a state
// on its way between the two give it in their own words.
const (
	PowerOn  = "On"
	PowerOff = "Off"
)

// Health is how a part reports itself; empty when it does not say.
type Health string

// The healths Lanvoy tells apart, in Redfish's words.
const (
	OK       Health = "OK"
	Warning  Health = "Warning"
	Critical Health = "Critical"
)

// Worse returns the worse of two healths.
func Worse(a, b Health) Health {
	rank := map[Health]int{"": 0, OK: 1, Warning: 2, Critical: 3}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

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
// Where the interface keeps no health of the whole system, the round reads
// each sensor, and Sensors holds them.
type State struct {
	Power   string   `json:"power"`
	Health  Health   `json:"health"`
	UUID    string   `json:"-"`
	Sensors []Sensor `json:"-"`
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
	Voltage     = "voltage"
	Current     = "current"
	PowerSupply = "power supply"
	Memory      = "memory"
	Drive       = "drive"
	Processors  = "processor"
	Other       = "other"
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

// NewPassword returns a random password of length characters for Lanvoy's
// own account, which the usual rules of management interfaces accept:
// capitals, small letters, digits and a punctuation mark they all allow,
// without the characters easily taken for one another.
func NewPassword(length int) string {
	sets := []string{
		"ABCDEFGHJKLMNPQRSTUVWXYZ",
		"abcdefghijkmnopqrstuvwxyz",
		"23456789",
		"-_.",
	}
	all := strings.Join(sets, "")
	b := make([]byte, length)
	for i := range b {
		set := all
		if i < len(sets) {
			set = sets[i]
		}
		b[i] = set[pick(len(set))]
	}
	// The characters of each kind land anywhere.
	for i := len(b) - 1; i > 0; i-- {
		j := pick(i + 1)
		b[i], b[j] = b[j], b[i]
	}
	return string(b)
}

// pick returns a random number below n.
func pick(n int) int {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		panic(err) // crypto/rand never fails.
	}
	return int(v.Int64())
}
