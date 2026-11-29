package ipmi_test

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/bougou/go-ipmi/pkg/types"

	"github.com/Alexandru-Arhip/lanvoy/internal/ipmi"
	"github.com/Alexandru-Arhip/lanvoy/internal/ipmi/ipmitest"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
)

// server is a pretend interface with a temperature, a fan and a power
// supply.
func server(t *testing.T, suites ...uint8) *ipmitest.Interface {
	t.Helper()
	f := ipmitest.New(t, "admin", "secret", suites...)
	f.AddSensor(ipmitest.Sensor{Number: 1, Name: "CPU Temp", Type: types.SensorTypeTemperature, Unit: types.SensorUnitType_DegreesC, Raw: 45})
	f.AddSensor(ipmitest.Sensor{Number: 2, Name: "FAN1", Type: types.SensorTypeFan, Unit: types.SensorUnitType_RPM, Raw: 60, M: 100})
	f.AddSensor(ipmitest.Sensor{Number: 3, Name: "PSU1", Type: types.SensorTypePowerSupply, Discrete: true, States: 1 << 0})
	return f
}

func dial(t *testing.T, f *ipmitest.Interface) *ipmi.Client {
	t.Helper()
	c, err := ipmi.Dial(t.Context(), f.Address(), "admin", "secret")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestTheIdentityThePowerAndTheSensorsAreReadAsTheInterfaceGivesThem(t *testing.T) {
	f := server(t)
	c := dial(t, f)
	ctx := t.Context()
	if c.CipherSuite() != 17 {
		t.Errorf("cipher suite %d, want 17, the best offered", c.CipherSuite())
	}
	hw, defs, state, err := c.Hardware(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := management.Hardware{
		Identity: management.Identity{UUID: ipmi.UUID(f.GUID()), Manufacturer: "Lanvoy Lab", Model: "Pretend Server", SerialNumber: "PS-0001"},
		Firmware: []management.Firmware{{Name: "Management interface", Version: ipmitest.Firmware}},
		Sensors: []management.Sensor{
			{Kind: management.Temperature, Name: "CPU Temp", Reading: "45 °C", Health: management.OK},
			{Kind: management.Fan, Name: "FAN1", Reading: "6000 RPM", Health: management.OK},
			{Kind: management.PowerSupply, Name: "PSU1", Reading: "present", Health: management.OK},
		},
	}
	if !reflect.DeepEqual(hw, want) {
		t.Errorf("hardware:\n got %+v\nwant %+v", hw, want)
	}
	if len(defs) != 3 || state.Power != management.PowerOff || state.Health != management.OK || state.UUID != want.UUID {
		t.Errorf("definitions %+v, state %+v", defs, state)
	}
}

func TestTheGUIDIsReadInIPMIsOrder(t *testing.T) {
	guid := [16]byte{0xef, 0xcd, 0xab, 0x89, 0x67, 0x45, 0x23, 0x01, 0xfe, 0xdc, 0xba, 0x98, 0x76, 0x54, 0x32, 0x10}
	if got, want := ipmi.UUID(guid), "10325476-98ba-dcfe-0123-456789abcdef"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestSuite3WhereTheInterfaceLacks17(t *testing.T) {
	f := server(t, 3)
	c := dial(t, f)
	if c.CipherSuite() != 3 {
		t.Errorf("cipher suite %d, want 3", c.CipherSuite())
	}
	// Its replies, signed with SHA-1, pass the guard.
	if _, _, state, err := c.Hardware(t.Context()); err != nil || state.Power != management.PowerOff || len(state.Sensors) != 3 {
		t.Errorf("read over suite 3: %+v, %v", state, err)
	}
}

func TestSuitesThatDoNotEncryptAreRefused(t *testing.T) {
	f := server(t, 1, 2)
	_, err := ipmi.Dial(t.Context(), f.Address(), "admin", "secret")
	if err == nil || !strings.Contains(err.Error(), "offers cipher suites 1, 2, and Lanvoy signs in only with 17, 3") {
		t.Fatalf("got %v", err)
	}
}

func TestAWrongPasswordIsRefused(t *testing.T) {
	f := server(t)
	_, err := ipmi.Dial(t.Context(), f.Address(), "admin", "wrong")
	if !errors.Is(err, ipmi.ErrUnauthorized) {
		t.Fatalf("got %v", err)
	}
}

func TestThresholdsAndStatesGiveTheHealth(t *testing.T) {
	f := server(t)
	f.AddSensor(ipmitest.Sensor{Number: 4, Name: "DIMM A1", Type: types.SensorTypeMemory, Discrete: true, States: 1 << 6})
	f.AddSensor(ipmitest.Sensor{Number: 5, Name: "Inlet Temp", Type: types.SensorTypeTemperature, Unit: types.SensorUnitType_DegreesC, Unavailable: true})
	c := dial(t, f)
	ctx := t.Context()
	defs, err := c.Definitions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	health := func() (management.Health, map[string]management.Sensor) {
		t.Helper()
		st, err := c.State(ctx, defs)
		if err != nil {
			t.Fatal(err)
		}
		byName := map[string]management.Sensor{}
		for _, s := range st.Sensors {
			byName[s.Name] = s
		}
		return st.Health, byName
	}
	if h, sensors := health(); h != management.OK || len(sensors) != 4 {
		t.Errorf("healthy: %s, %+v (a sensor without a reading is left out)", h, sensors)
	}
	f.SetSensor(1, func(s *ipmitest.Sensor) { s.Raw, s.Crossed = 85, "unc" })
	f.SetSensor(4, func(s *ipmitest.Sensor) { s.States = 1<<6 | 1<<0 })
	if h, sensors := health(); h != management.Warning || sensors["CPU Temp"].Health != management.Warning ||
		sensors["DIMM A1"].Reading != "correctable errors, present" || sensors["DIMM A1"].Health != management.Warning {
		t.Errorf("warning: %s, %+v", h, sensors)
	}
	f.SetSensor(3, func(s *ipmitest.Sensor) { s.States = 1<<0 | 1<<1 })
	f.SetSensor(2, func(s *ipmitest.Sensor) { s.Raw, s.Crossed = 3, "lcr" })
	if h, sensors := health(); h != management.Critical || sensors["PSU1"].Health != management.Critical ||
		sensors["PSU1"].Reading != "present, failed" || sensors["FAN1"].Health != management.Critical {
		t.Errorf("critical: %s, %+v", h, sensors)
	}
}

func TestLanvoysAccountFillsTheFirstFreeSlotFromThreeThenGetsANewPassword(t *testing.T) {
	f := server(t)
	c := dial(t, f)
	ctx := t.Context()
	first := management.NewPassword(ipmi.PasswordLength)
	if err := c.SetAccount(ctx, "lanvoy", first); err != nil {
		t.Fatal(err)
	}
	if got, slot := f.Password("lanvoy"); got != first || slot != 3 || !f.Administrator("lanvoy") {
		t.Fatalf("account: %q in slot %d, administrator %v", got, slot, f.Administrator("lanvoy"))
	}
	lanvoy, err := ipmi.Dial(ctx, f.Address(), "lanvoy", first)
	if err != nil {
		t.Fatalf("Lanvoy's account signs in: %v", err)
	}
	lanvoy.Close()
	second := management.NewPassword(ipmi.PasswordLength)
	if err := c.SetAccount(ctx, "lanvoy", second); err != nil {
		t.Fatal(err)
	}
	if got, slot := f.Password("lanvoy"); got != second || slot != 3 {
		t.Errorf("again: %q in slot %d", got, slot)
	}
}

func TestOnAnInterfaceThatNamesEmptySlotsBlankLanvoysAccountFillsTheFirst(t *testing.T) {
	f := server(t)
	f.NamesEmptySlots()
	c := dial(t, f)
	password := management.NewPassword(ipmi.PasswordLength)
	if err := c.SetAccount(t.Context(), "lanvoy", password); err != nil {
		t.Fatal(err)
	}
	if got, slot := f.Password("lanvoy"); got != password || slot != 3 {
		t.Errorf("account: %q in slot %d", got, slot)
	}
}

func TestAnInterfaceWithoutAFreeSlotIsRefused(t *testing.T) {
	f := server(t)
	f.TakeSlots()
	c := dial(t, f)
	if err := c.SetAccount(t.Context(), "lanvoy", management.NewPassword(ipmi.PasswordLength)); !errors.Is(err, ipmi.ErrNoFreeSlot) {
		t.Fatalf("got %v", err)
	}
}

func TestThePowerCommandsSwitchThePower(t *testing.T) {
	f := server(t)
	c := dial(t, f)
	ctx := t.Context()
	power := func() string {
		t.Helper()
		p, err := c.Power(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := c.Control(ctx, ipmi.PowerUp); err != nil || power() != management.PowerOn {
		t.Fatalf("power up: %v", err)
	}
	if err := c.Control(ctx, ipmi.SoftShutdown); err != nil || power() != management.PowerOff {
		t.Fatalf("soft shutdown: %v", err)
	}
	if err := c.Control(ctx, ipmi.PowerUp); err != nil {
		t.Fatal(err)
	}
	if err := c.Control(ctx, ipmi.PowerDown); err != nil || power() != management.PowerOff {
		t.Fatalf("power down: %v", err)
	}
	if want := []string{"power up", "soft shutdown", "power up", "power down"}; !reflect.DeepEqual(f.Controls(), want) {
		t.Errorf("controls: %v", f.Controls())
	}
}

// inSession reports whether a reply belongs to a session: an RMCP+ packet
// with an IPMI payload and a session ID.
func inSession(b []byte) bool {
	return len(b) > 16 && b[4] == 0x06 && b[5]&0x3f == 0 && !bytes.Equal(b[6:10], []byte{0, 0, 0, 0})
}

func TestRepliesTamperedWithAreRefused(t *testing.T) {
	for _, c := range []struct {
		name   string
		tamper func([]byte) []byte
	}{
		{"a changed byte", func(b []byte) []byte { b[len(b)-20] ^= 0x01; return b }},
		{"unsigned", func(b []byte) []byte { b[5] &^= 0x40; return b }},
		{"in IPMI 1.5's format", func(b []byte) []byte { b[4] = 0x00; return b }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := server(t)
			client := dial(t, f)
			f.Tamper(func(b []byte) []byte {
				if inSession(b) {
					return c.tamper(b)
				}
				return b
			})
			if _, err := client.Power(t.Context()); !errors.Is(err, ipmi.ErrTampered) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestAReplayedReplyIsNeverTaken(t *testing.T) {
	f := server(t)
	c := dial(t, f)
	ctx := t.Context()
	var mu sync.Mutex
	var captured []byte
	f.Tamper(func(b []byte) []byte {
		mu.Lock()
		defer mu.Unlock()
		if inSession(b) && captured == nil {
			captured = bytes.Clone(b)
		}
		return b
	})
	if p, err := c.Power(ctx); err != nil || p != management.PowerOff {
		t.Fatalf("power: %s, %v", p, err)
	}
	f.SetPower(true)
	// From now on, the old reply, that the power is off, comes in place of
	// each new one.
	f.Tamper(func(b []byte) []byte {
		mu.Lock()
		defer mu.Unlock()
		if inSession(b) {
			return bytes.Clone(captured)
		}
		return b
	})
	if p, err := c.Power(ctx); err == nil {
		t.Fatalf("a replayed reply was taken: power %s", p)
	}
}

func TestAddressesAreHostsWithAnOptionalPort(t *testing.T) {
	for address, ok := range map[string]bool{
		"10.0.0.5": true, "10.0.0.5:6230": true, "bmc.example.com": true, "[fe80::1]:623": true, "fe80::1": true,
		"": false, "http://10.0.0.5": false, "10.0.0.5:0": false, "10.0.0.5:abc": false, "10.0.0.5/ipmi": false, ":623": false,
	} {
		if err := ipmi.CheckAddress(address); (err == nil) != ok {
			t.Errorf("%q: %v", address, err)
		}
	}
	if err := ipmi.CheckAddress("10.0.0.5:99999"); err == nil {
		t.Error("a port out of range was taken")
	}
}
