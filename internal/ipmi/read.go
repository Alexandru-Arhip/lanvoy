package ipmi

import (
	"context"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/bougou/go-ipmi/pkg/command/chassis"
	"github.com/bougou/go-ipmi/pkg/types"

	"github.com/Alexandru-Arhip/lanvoy/internal/management"
)

// UUID writes the 16 bytes of a GUID as IPMI's specification orders them,
// least significant byte first, as a UUID. Vendors also send them in
// SMBIOS's order or as written; Lanvoy matches all three.
func UUID(guid [16]byte) string {
	var b [16]byte
	for i := range guid {
		b[i] = guid[15-i]
	}
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// GUID reads the system's GUID, as a UUID in IPMI's order.
func (c *Client) GUID(ctx context.Context) (string, error) {
	r, err := c.c.GetSystemGUID(ctx)
	if err != nil {
		return "", c.failed("read the system GUID", err)
	}
	return UUID(r.GUID), nil
}

// Power reads whether the system's power is on.
func (c *Client) Power(ctx context.Context) (string, error) {
	r, err := c.c.GetChassisStatus(ctx)
	if err != nil {
		return "", c.failed("read the power", err)
	}
	if r.PowerIsOn {
		return management.PowerOn, nil
	}
	return management.PowerOff, nil
}

// Identity reads what identifies the system: its GUID, and its
// manufacturer, model and serial number from its FRU data, where it keeps
// them, the product's before the board's.
func (c *Client) Identity(ctx context.Context) (management.Identity, error) {
	uuid, err := c.GUID(ctx)
	if err != nil {
		return management.Identity{}, err
	}
	id := management.Identity{UUID: uuid}
	fru, err := c.c.GetFRU(ctx, 0, "")
	if err != nil || fru == nil || fru.DeviceNotPresent {
		// Not every interface keeps FRU data; the GUID identifies the
		// system alone.
		return id, nil //nolint:nilerr // FRU data is optional.
	}
	if p := fru.ProductInfoArea; p != nil {
		id.Manufacturer = text(p.ManufacturerTypeLength, p.Manufacturer)
		id.Model = text(p.NameTypeLength, p.Name)
		id.SerialNumber = text(p.SerialNumberTypeLength, p.SerialNumber)
	}
	if b := fru.BoardInfoArea; b != nil {
		id.Manufacturer = first(id.Manufacturer, text(b.ManufacturerTypeLength, b.Manufacturer))
		id.Model = first(id.Model, text(b.ProductNameTypeLength, b.ProductName))
		id.SerialNumber = first(id.SerialNumber, text(b.SerialNumberTypeLength, b.SerialNumber))
	}
	if ch := fru.ChassisInfoArea; ch != nil {
		id.SerialNumber = first(id.SerialNumber, text(ch.SerialNumberTypeLength, ch.SerialNumber))
	}
	return id, nil
}

func text(tl types.TypeLength, raw []byte) string {
	return strings.TrimSpace(strings.Trim(types.FRUFieldString(tl, raw), "\x00"))
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// Firmware reads the interface's own firmware version, which is what IPMI
// reports of firmware.
func (c *Client) Firmware(ctx context.Context) (management.Firmware, error) {
	r, err := c.c.GetDeviceID(ctx)
	if err != nil {
		return management.Firmware{}, c.failed("read the firmware version", err)
	}
	return management.Firmware{Name: "Management interface", Version: fmt.Sprintf("%d.%02d", r.MajorFirmwareRevision, r.MinorFirmwareRevision)}, nil
}

// Definition is a sensor as the interface's sensor records define it.
type Definition struct {
	Number uint8  `json:"number"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	// full is the record of a sensor with a numeric reading, which
	// converts its raw readings; nil for a discrete sensor.
	full     *types.SDRFull
	discrete map[int]state
}

// state is what one state of a discrete sensor means.
type state struct {
	name   string
	health management.Health
}

// Definitions reads the sensors the interface defines, as far as Lanvoy
// reads them: the interface's own, each with a numeric reading or with
// states whose meaning Lanvoy knows.
func (c *Client) Definitions(ctx context.Context) ([]Definition, error) {
	records, err := c.c.GetSDRs(ctx, types.SDRRecordTypeFullSensor, types.SDRRecordTypeCompactSensor)
	if err != nil {
		return nil, c.failed("read the sensor records", err)
	}
	var defs []Definition
	for _, r := range records {
		switch {
		case r.Full != nil && r.Full.GeneratorID == types.GeneratorBMC:
			d := Definition{Number: uint8(r.Full.SensorNumber), Name: strings.TrimSpace(r.SensorName()), Kind: kind(r.Full.SensorType)}
			if r.Full.SensorEventReadingType == types.EventReadingTypeThreshold && r.Full.SensorUnit.IsAnalog() {
				d.full = r.Full
			} else if d.discrete = states(r.Full.SensorType, r.Full.SensorEventReadingType); d.discrete == nil {
				continue
			}
			defs = append(defs, d)
		case r.Compact != nil && r.Compact.GeneratorID == types.GeneratorBMC:
			d := Definition{Number: uint8(r.Compact.SensorNumber), Name: strings.TrimSpace(r.SensorName()), Kind: kind(r.Compact.SensorType),
				discrete: states(r.Compact.SensorType, r.Compact.SensorEventReadingType)}
			if d.discrete != nil {
				defs = append(defs, d)
			}
		}
	}
	return defs, nil
}

// kinds are the sensor types Lanvoy names; the others are of another kind.
var kinds = map[types.SensorType]string{
	types.SensorTypeTemperature: management.Temperature,
	types.SensorTypeFan:         management.Fan,
	types.SensorTypeVoltage:     management.Voltage,
	types.SensorTypeCurrent:     management.Current,
	types.SensorTypePowerSupply: management.PowerSupply,
	types.SensorTypePowerUnit:   management.PowerSupply,
	types.SensorTypeMemory:      management.Memory,
	types.SensorTypeDriveSlot:   management.Drive,
	types.SensorTypeProcessor:   management.Processors,
}

func kind(t types.SensorType) string {
	if k, ok := kinds[t]; ok {
		return k
	}
	return management.Other
}

// states gives the states of a discrete sensor that Lanvoy knows, from the
// IPMI 2.0 specification's tables 42-2 and 42-3, or nil: a failed part, a
// lost input, an uncorrectable error or a thermal trip is critical; a
// predicted failure or a correctable error is a warning.
func states(t types.SensorType, reading types.EventReadingType) map[int]state {
	ok, warn, crit := management.OK, management.Warning, management.Critical
	switch {
	case reading == types.EventReadingTypeSensorSpecific && t == types.SensorTypeProcessor:
		return map[int]state{0: {"internal error", crit}, 1: {"thermal trip", crit}, 2: {"self-test failed", crit},
			3: {"hung during start", crit}, 4: {"failed to start", crit}, 5: {"configuration error", warn},
			6: {"uncorrectable error", crit}, 7: {"present", ok}, 10: {"throttled", warn},
			11: {"uncorrectable machine check", crit}, 12: {"correctable machine check", warn}}
	case reading == types.EventReadingTypeSensorSpecific && t == types.SensorTypePowerSupply:
		return map[int]state{0: {"present", ok}, 1: {"failed", crit}, 2: {"predicted to fail", warn},
			3: {"input lost", crit}, 4: {"input lost or out of range", crit}, 5: {"input out of range", warn},
			6: {"configuration error", warn}}
	case reading == types.EventReadingTypeSensorSpecific && t == types.SensorTypeMemory:
		return map[int]state{0: {"correctable errors", warn}, 1: {"uncorrectable errors", crit}, 2: {"parity error", crit},
			4: {"disabled", warn}, 5: {"correctable error log full", warn}, 6: {"present", ok},
			7: {"configuration error", warn}, 9: {"throttled", warn}, 10: {"critical temperature", crit}}
	case reading == types.EventReadingTypeSensorSpecific && t == types.SensorTypeDriveSlot:
		return map[int]state{0: {"present", ok}, 1: {"failed", crit}, 2: {"predicted to fail", warn},
			5: {"in a critical array", crit}, 6: {"in a failed array", crit}, 7: {"rebuilding", warn}, 8: {"rebuild aborted", warn}}
	case reading == types.EventReadingTypeTransitionSeverity:
		return map[int]state{0: {"OK", ok}, 1: {"non-critical", warn}, 2: {"critical", crit}, 3: {"non-recoverable", crit},
			4: {"non-critical", warn}, 5: {"critical", crit}, 6: {"non-recoverable", crit}}
	case reading == types.EventReadingTypeRedundancy:
		return map[int]state{0: {"fully redundant", ok}, 1: {"redundancy lost", warn}, 2: {"redundancy degraded", warn},
			3: {"not redundant", warn}, 4: {"not redundant, short of resources", crit}, 5: {"redundancy degraded", warn},
			6: {"redundancy degraded", warn}}
	}
	return nil
}

// Readings reads each sensor of defs. A sensor that gives no reading, as
// many do not while the power is off, is left out.
func (c *Client) Readings(ctx context.Context, defs []Definition) ([]management.Sensor, error) {
	var sensors []management.Sensor
	for _, d := range defs {
		r, err := c.c.GetSensorReading(ctx, d.Number)
		if err != nil {
			return nil, c.failed("read the sensor "+d.Name, err)
		}
		if r.ReadingUnavailable || r.SensorScanningDisabled {
			continue
		}
		s := management.Sensor{Kind: d.Kind, Name: d.Name}
		if d.full != nil {
			s.Reading = reading(d.full.ConvertReading(r.Reading), d.full.SensorUnit.BaseUnit)
			switch {
			case r.Above_UCR || r.Above_UNR || r.Below_LCR || r.Below_LNR:
				s.Health = management.Critical
			case r.Above_UNC || r.Below_LNC:
				s.Health = management.Warning
			default:
				s.Health = management.OK
			}
		} else {
			var names []string
			for i, on := range active(r.ActiveStates) {
				if st, known := d.discrete[i]; known && on {
					names = append(names, st.name)
					s.Health = management.Worse(s.Health, st.health)
				}
			}
			s.Reading = strings.Join(names, ", ")
			if s.Health == "" {
				s.Health = management.OK
			}
		}
		sensors = append(sensors, s)
	}
	return sensors, nil
}

func active(m types.Mask_DiscreteEvent) []bool {
	return []bool{m.State_0, m.State_1, m.State_2, m.State_3, m.State_4, m.State_5, m.State_6, m.State_7,
		m.State_8, m.State_9, m.State_10, m.State_11, m.State_12, m.State_13, m.State_14}
}

// reading writes a sensor's value with its unit.
func reading(v float64, unit types.SensorUnitType) string {
	text := strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
	switch u := unit.String(); u {
	case "degrees C":
		return text + " °C"
	case "Volts":
		return text + " V"
	case "Amps":
		return text + " A"
	case "Watts":
		return text + " W"
	case "", "unspecified":
		return text
	default:
		return text + " " + u
	}
}

// State reads what each round takes: the power, the system's GUID, which
// tells it is still the same system, and each sensor of defs, whose worst
// health is the system's. With no sensor reading, the health is not known.
func (c *Client) State(ctx context.Context, defs []Definition) (management.State, error) {
	power, err := c.Power(ctx)
	if err != nil {
		return management.State{}, err
	}
	uuid, err := c.GUID(ctx)
	if err != nil {
		return management.State{}, err
	}
	sensors, err := c.Readings(ctx, defs)
	if err != nil {
		return management.State{}, err
	}
	st := management.State{Power: power, UUID: uuid, Sensors: sensors}
	for _, s := range sensors {
		st.Health = management.Worse(st.Health, s.Health)
	}
	return st, nil
}

// Hardware is the full read: what identifies the system, the interface's
// firmware version, and the sensors, defined anew. IPMI has no standard
// command for processors, memory, disks or network cards.
func (c *Client) Hardware(ctx context.Context) (management.Hardware, []Definition, management.State, error) {
	id, err := c.Identity(ctx)
	if err != nil {
		return management.Hardware{}, nil, management.State{}, err
	}
	fw, err := c.Firmware(ctx)
	if err != nil {
		return management.Hardware{}, nil, management.State{}, err
	}
	defs, err := c.Definitions(ctx)
	if err != nil {
		return management.Hardware{}, nil, management.State{}, err
	}
	st, err := c.State(ctx, defs)
	if err != nil {
		return management.Hardware{}, nil, management.State{}, err
	}
	return management.Hardware{Identity: id, Firmware: []management.Firmware{fw}, Sensors: st.Sensors}, defs, st, nil
}

// The power commands Lanvoy sends.
const (
	PowerUp = chassis.ChassisControlPowerUp
	// PowerDown cuts the power.
	PowerDown = chassis.ChassisControlPowerDown
	// SoftShutdown presses the power button, which the operating system
	// answers by shutting down, if it listens.
	SoftShutdown = chassis.ChassisControlSoftShutdown
)

// Control switches the system's power.
func (c *Client) Control(ctx context.Context, control chassis.ChassisControl) error {
	if _, err := c.c.ChassisControl(ctx, control); err != nil {
		return c.failed("switch the power", err)
	}
	return nil
}
