// Package ipmitest is a pretend IPMI interface for tests: go-ipmi's
// reference BMC, which signs replies as IPMI 2.0 says, with the commands
// Lanvoy reads that it lacks, the system GUID and sensor readings, and a
// relay in front of it that can tamper with its replies.
package ipmitest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/bougou/go-ipmi/pkg/bmc"
	"github.com/bougou/go-ipmi/pkg/clock"
	"github.com/bougou/go-ipmi/pkg/hal"
	"github.com/bougou/go-ipmi/pkg/hal/mock"
	"github.com/bougou/go-ipmi/pkg/handlers"
	"github.com/bougou/go-ipmi/pkg/server"
	"github.com/bougou/go-ipmi/pkg/transport/udp"
	"github.com/bougou/go-ipmi/pkg/types"
)

// Firmware is the version the interface gives of its own firmware.
const Firmware = "2.10"

// Sensor is one sensor of the interface.
type Sensor struct {
	Number uint8
	Name   string
	Type   types.SensorType
	// Unit and Raw make a sensor with a numeric reading, Raw times M,
	// which reports the thresholds it crossed in Crossed: "unc", "ucr",
	// "unr", "lnc", "lcr" or "lnr".
	Unit    types.SensorUnitType
	Raw     uint8
	M       int16
	Crossed string
	// States are the active states of a discrete sensor, bit i for state i.
	Discrete bool
	States   uint16
	// Unavailable gives no reading.
	Unavailable bool
}

// Interface is the pretend interface.
type Interface struct {
	t     testing.TB
	b     *bmc.BMC
	store *mock.Storage
	relay *net.UDPConn

	mu       sync.Mutex
	power    bool
	listens  bool
	controls []string
	guid     [16]byte
	sensors  map[uint8]*Sensor
	tamper   func([]byte) []byte
	// blankSlots answers for a slot nobody holds with a blank name, as
	// many interfaces do, in place of an error.
	blankSlots bool
	// serial is the system's serial port, as serial-over-LAN last attached
	// to it.
	serial *mock.FakeConsoleConn
}

// New starts an interface, powered off, with one administrator, username,
// in slot 2, of 10 slots, offering suites, or 3 and 17 when none are given.
// The system answers the power button.
func New(t testing.TB, username, password string, suites ...uint8) *Interface {
	t.Helper()
	return start(t, username, password, 0, suites)
}

// NewEndingSilentSessions starts an interface as New does, which ends a
// session that stays silent for timeout, as interfaces do after about a
// minute.
func NewEndingSilentSessions(t testing.TB, username, password string, timeout time.Duration) *Interface {
	t.Helper()
	return start(t, username, password, timeout, nil)
}

func start(t testing.TB, username, password string, timeout time.Duration, suites []uint8) *Interface {
	t.Helper()
	if len(suites) == 0 {
		suites = []uint8{3, 17}
	}
	ids := make([]types.CipherSuiteID, len(suites))
	for i, s := range suites {
		ids[i] = types.CipherSuiteID(s)
	}
	f := &Interface{t: t, store: &mock.Storage{}, listens: true, sensors: map[uint8]*Sensor{},
		guid: [16]byte{0x10, 0x32, 0x54, 0x76, 0x98, 0xba, 0xdc, 0xfe, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef}}
	f.b = bmc.New(bmc.DeviceInfo{DeviceID: 0x20, FirmwareMajor: 2, FirmwareMinor: 0x10, IPMIVersion: 0x20, ManufacturerID: 0x0157},
		[16]byte{0xb0, 0xb1}, f, bmc.WithClock(clock.Real), bmc.WithCipherSuites(ids))
	f.b.Users = bmc.NewUserStore(bmc.WithMaxUsers(10))
	if timeout > 0 {
		f.b.Sessions = bmc.NewSessionStoreWithOptions(clock.Real, bmc.WithInactivityTimeout(timeout))
		f.b.Sessions.SetOnRemove(f.b.SOL.DeactivateBySession)
	}
	admin, err := f.b.Users.Add(2, username)
	if err != nil {
		t.Fatal(err)
	}
	admin.SetPassword([]byte(password))
	admin.Enabled = true
	admin.ChannelAccess[1] = bmc.UserChannelAccess{MaxPrivilege: bmc.PrivilegeLevelAdministrator, Enabled: true}

	registry := handlers.NewRegistry()
	handlers.RegisterAllHandlers(registry)
	registry.RegisterFunc(types.CommandGetSystemGUID, f.systemGUID)
	registry.RegisterFunc(types.CommandGetSensorReading, f.sensorReading)
	registry.RegisterFunc(types.CommandGetUsername, f.username)

	conn, err := udp.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := server.NewServer(f.b, conn, server.WithHandlerRegistry(registry), server.WithCipherSuites(ids))
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.Serve(ctx)
	}()
	f.relay, err = net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	go f.forward(conn.LocalAddr().(*net.UDPAddr))
	t.Cleanup(func() {
		_ = f.relay.Close()
		cancel()
		_ = srv.Close()
		<-served
	})
	f.SetFRU("Lanvoy Lab", "Pretend Server", "PS-0001")
	return f
}

// Address is where the interface answers.
func (f *Interface) Address() string { return f.relay.LocalAddr().String() }

// forward relays each client's packets to the server, from a socket of the
// client's own, and the server's replies back, through tamper.
func (f *Interface) forward(to *net.UDPAddr) {
	var mu sync.Mutex
	upstream := map[string]*net.UDPConn{}
	defer func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range upstream {
			_ = c.Close()
		}
	}()
	buf := make([]byte, 65536)
	for {
		n, from, err := f.relay.ReadFromUDP(buf)
		if err != nil {
			return
		}
		mu.Lock()
		up, ok := upstream[from.String()]
		if !ok {
			if up, err = net.DialUDP("udp", nil, to); err != nil {
				mu.Unlock()
				continue
			}
			upstream[from.String()] = up
			go func(up *net.UDPConn, back *net.UDPAddr) {
				reply := make([]byte, 65536)
				for {
					n, err := up.Read(reply)
					if err != nil {
						return
					}
					out := bytes.Clone(reply[:n])
					f.mu.Lock()
					tamper := f.tamper
					f.mu.Unlock()
					if tamper != nil {
						out = tamper(out)
					}
					if out != nil {
						_, _ = f.relay.WriteToUDP(out, back)
					}
				}
			}(up, from)
		}
		mu.Unlock()
		_, _ = up.Write(buf[:n])
	}
}

// Tamper passes each reply through fn before it leaves; nil drops it.
func (f *Interface) Tamper(fn func([]byte) []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tamper = fn
}

// SetPower switches the power, as someone at the machine would.
func (f *Interface) SetPower(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.power = on
}

// On reports whether the power is on.
func (f *Interface) On() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.power
}

// Listens sets whether the system answers the power button by shutting
// down.
func (f *Interface) Listens(listens bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listens = listens
}

// Controls lists the power commands the interface took.
func (f *Interface) Controls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.controls...)
}

// SetGUID sets the system's GUID, as the interface sends it.
func (f *Interface) SetGUID(guid [16]byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.guid = guid
}

// GUID is the system's GUID, as the interface sends it.
func (f *Interface) GUID() [16]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.guid
}

// SetFRU sets the product's manufacturer, name and serial number.
func (f *Interface) SetFRU(manufacturer, product, serial string) {
	data, err := types.PackFRU(types.FRUPackConfig{Product: &types.FRUPackProduct{Manufacturer: manufacturer, Name: product, Serial: serial}})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.store.FRU().Write(context.Background(), 0, data); err != nil {
		f.t.Fatal(err)
	}
}

// AddSensor defines a sensor, or defines it anew.
func (f *Interface) AddSensor(s Sensor) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s.M == 0 {
		s.M = 1
	}
	f.sensors[s.Number] = &s
	name := []byte(s.Name)
	var record []byte
	if s.Discrete {
		record = (&types.SDRCompact{GeneratorID: types.GeneratorBMC, SensorNumber: types.SensorNumber(s.Number), SensorType: s.Type,
			SensorEventReadingType: types.EventReadingTypeSensorSpecific,
			IDStringTypeLength:     types.TypeLength(0xc0 | len(name)), IDStringBytes: name}).Pack(uint16(s.Number)) //nolint:gosec // A test sensor's name is short.
	} else {
		record = (&types.SDRFull{GeneratorID: types.GeneratorBMC, SensorNumber: types.SensorNumber(s.Number), SensorType: s.Type,
			SensorEventReadingType: types.EventReadingTypeThreshold,
			SensorUnit:             types.SensorUnit{AnalogDataFormat: types.SensorAnalogUnitFormat_Unsigned, BaseUnit: s.Unit},
			ReadingFactors:         types.ReadingFactors{M: s.M},
			IDStringTypeLength:     types.TypeLength(0xc0 | len(name)), IDStringBytes: name}).Pack(uint16(s.Number)) //nolint:gosec // A test sensor's name is short.
	}
	if err := f.store.SDR().Write(context.Background(), uint16(s.Number), record); err != nil {
		f.t.Fatal(err)
	}
}

// SetSensor changes a sensor's reading.
func (f *Interface) SetSensor(number uint8, change func(*Sensor)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.sensors[number])
}

// Password returns the password of the account named username, and its
// slot; zero for none.
func (f *Interface) Password(username string) (string, uint8) {
	u, err := f.b.Users.GetByName(username)
	if err != nil {
		return "", 0
	}
	return string(bytes.TrimRight(u.Password[:], "\x00")), u.ID
}

// Administrator reports whether the account named username may act as
// administrator on the network channel, enabled.
func (f *Interface) Administrator(username string) bool {
	u, err := f.b.Users.GetByName(username)
	if err != nil {
		return false
	}
	access := u.ChannelAccess[1]
	return u.Enabled && access.Enabled && access.MaxPrivilege == bmc.PrivilegeLevelAdministrator
}

// TakeSlots fills every free slot with an account of someone else's.
func (f *Interface) TakeSlots() {
	for id := uint8(3); id <= 10; id++ {
		if _, err := f.b.Users.Get(id); err == nil {
			continue
		}
		if _, err := f.b.Users.Add(id, fmt.Sprintf("someone%d", id)); err != nil {
			f.t.Fatal(err)
		}
	}
}

// Print writes text to the system's serial port, as the system would, for
// serial-over-LAN to carry; false while no console is attached.
func (f *Interface) Print(text string) bool {
	f.mu.Lock()
	serial := f.serial
	f.mu.Unlock()
	if serial == nil || serial.IsClosed() {
		return false
	}
	serial.FeedRX([]byte(text))
	return true
}

// Typed is what was typed at the console attached last.
func (f *Interface) Typed() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.serial == nil {
		return ""
	}
	return f.serial.TXString()
}

// Attached reports whether a console is attached to the serial port.
func (f *Interface) Attached() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.serial != nil && !f.serial.IsClosed()
}

// SwitchConsoleOff switches serial-over-LAN off, as an administrator of the
// interface would.
func (f *Interface) SwitchConsoleOff() {
	if code := f.b.SOL.Config().SetParam(1, []byte{0}); code != types.CodeOK {
		f.t.Fatalf("switch serial-over-LAN off: %#x", code)
	}
}

// ForbidConsole takes serial-over-LAN away from the account named username.
func (f *Interface) ForbidConsole(username string) {
	if err := f.b.Users.Update(f.slot(username), func(u *bmc.User) error {
		u.SetPayloadAccess(1, false, 0x02, 0)
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

// ConsoleAllowed reports whether the account named username may use
// serial-over-LAN.
func (f *Interface) ConsoleAllowed(username string) bool {
	u, err := f.b.Users.GetByName(username)
	return err == nil && u.PayloadAccessFor(1).SOLEnabled()
}

// AddAccount adds an administrator, as a Redfish interface that shares its
// accounts with IPMI has the accounts made over Redfish.
func (f *Interface) AddAccount(username, password string) {
	_, empty := f.slots(username)
	// Under the store's lock, since the interface may answer meanwhile.
	err := f.b.Users.Upsert(empty, func(u *bmc.User) error {
		u.Name = username
		u.SetPassword([]byte(password))
		u.Enabled = true
		u.ChannelAccess[1] = bmc.UserChannelAccess{MaxPrivilege: bmc.PrivilegeLevelAdministrator, Enabled: true}
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *Interface) slot(username string) uint8 {
	slot, _ := f.slots(username)
	if slot == 0 {
		f.t.Fatalf("no account named %s", username)
	}
	return slot
}

func (f *Interface) slots(username string) (slot, empty uint8) {
	for id := uint8(3); id <= f.b.Users.MaxUserCount(); id++ {
		u, err := f.b.Users.Get(id)
		switch {
		case err == nil && u.Name == username:
			slot = id
		case err != nil && empty == 0:
			empty = id
		}
	}
	return slot, empty
}

// NamesEmptySlots has the interface answer for a slot nobody holds with a
// blank name, as many interfaces do, in place of the error the reference BMC
// gives.
func (f *Interface) NamesEmptySlots() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blankSlots = true
}

func (f *Interface) username(_ context.Context, _ *handlers.HandlerContext, req []byte) ([]byte, types.CompletionCode, error) {
	if len(req) < 1 {
		return nil, types.CodeRequestDataTruncated, nil
	}
	id := req[0] & 0x3f
	if id == 0 || id > f.b.Users.MaxUserCount() {
		return nil, types.CodeRequestDataFieldInvalid, nil
	}
	name := make([]byte, 16)
	u, err := f.b.Users.Get(id)
	if err != nil || u.Name == "" {
		f.mu.Lock()
		blank := f.blankSlots
		f.mu.Unlock()
		if !blank && id != 1 {
			return nil, types.CodeRequestDataFieldInvalid, nil
		}
		return name, types.CodeOK, nil
	}
	copy(name, u.Name)
	return name, types.CodeOK, nil
}

func (f *Interface) systemGUID(_ context.Context, _ *handlers.HandlerContext, _ []byte) ([]byte, types.CompletionCode, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return bytes.Clone(f.guid[:]), types.CodeOK, nil
}

func (f *Interface) sensorReading(_ context.Context, _ *handlers.HandlerContext, req []byte) ([]byte, types.CompletionCode, error) {
	if len(req) < 1 {
		return nil, types.CodeRequestDataTruncated, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sensors[req[0]]
	if !ok {
		return nil, types.CodeRequestedDataNotPresent, nil
	}
	flags := byte(0xc0)
	if s.Unavailable {
		flags |= 0x20
	}
	if s.Discrete {
		return []byte{0, flags, byte(s.States), byte(s.States>>8) & 0x7f}, types.CodeOK, nil //nolint:gosec // The high byte of 16 bits fits one.
	}
	crossed := map[string]byte{"lnc": 0x01, "lcr": 0x03, "lnr": 0x07, "unc": 0x08, "ucr": 0x18, "unr": 0x38}[s.Crossed]
	return []byte{s.Raw, flags, crossed}, types.CodeOK, nil
}

// The hardware the reference BMC drives: the chassis, through the
// interface's own power, and the storage of its FRU data and sensor
// records.

func (f *Interface) Chassis() hal.ChassisHAL { return chassis{f} }
func (f *Interface) Sensors() hal.SensorHAL  { return nil }
func (f *Interface) Storage() hal.StorageHAL { return f.store }
func (f *Interface) Network() hal.NetworkHAL { return nil }
func (f *Interface) GPIO() hal.GPIOHAL       { return nil }
func (f *Interface) I2C() hal.I2CHAL         { return nil }

// Console is the system's serial port, which serial-over-LAN attaches to,
// anew at each activation.
func (f *Interface) Console() hal.ConsoleHAL {
	return &mock.Console{OpenHook: func(context.Context) (hal.ConsoleConn, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.serial = &mock.FakeConsoleConn{}
		return f.serial, nil
	}}
}
func (f *Interface) Close() error { return nil }

// control records a power command; the caller holds mu.
func (f *Interface) control(name string) { f.controls = append(f.controls, name) }

type chassis struct{ f *Interface }

var errUnsupported = errors.New("not supported")

func (c chassis) PowerState(context.Context) (bool, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	return c.f.power, nil
}

func (c chassis) SetPower(_ context.Context, on bool) error {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.f.control(map[bool]string{true: "power up", false: "power down"}[on])
	c.f.power = on
	return nil
}

// WarmReset is what the reference BMC calls for a soft shutdown: the power
// button.
func (c chassis) WarmReset(context.Context) error {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.f.control("soft shutdown")
	if c.f.listens {
		c.f.power = false
	}
	return nil
}

func (c chassis) PowerCycle(context.Context) error {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.f.control("power cycle")
	return nil
}

func (c chassis) ColdReset(context.Context) error {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.f.control("hard reset")
	return nil
}

func (c chassis) Identify(context.Context, uint8) error        { return nil }
func (c chassis) IntrusionState(context.Context) (bool, error) { return false, nil }
func (c chassis) SetBootFlags(context.Context, *types.BootOptionParam_BootFlags) error {
	return errUnsupported
}
func (c chassis) GetBootFlags(context.Context) (*types.BootOptionParam_BootFlags, error) {
	return nil, errUnsupported
}
func (c chassis) SetBootInfoAcknowledge(context.Context, *types.BootOptionParam_BootInfoAcknowledge) error {
	return errUnsupported
}
func (c chassis) GetBootInfoAcknowledge(context.Context) (*types.BootOptionParam_BootInfoAcknowledge, error) {
	return nil, errUnsupported
}
