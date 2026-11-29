package redfish_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"unicode"

	"github.com/Alexandru-Arhip/lanvoy/internal/redfish"
	"github.com/Alexandru-Arhip/lanvoy/internal/redfish/redfishtest"
)

// server is the hardware of a two-socket server, as tests read it back.
func server() redfish.Hardware {
	return redfish.Hardware{
		Identity: redfish.Identity{
			UUID: "4c4c4544-0042-3510-8051-b4c04f4e3132", SerialNumber: "B51QN12",
			Manufacturer: "Dell Inc.", Model: "PowerEdge R650", HostName: "db-1", Name: "System",
		},
		Processors: []redfish.Processor{
			{Name: "CPU.Socket.1", Model: "Intel Xeon Gold 6338", Cores: 32, Threads: 64, Health: redfish.OK},
			{Name: "CPU.Socket.2", Model: "Intel Xeon Gold 6338", Cores: 32, Threads: 64, Health: redfish.OK},
		},
		MemoryGiB: 64,
		Memory: []redfish.Module{
			{Name: "DIMM.A1", CapacityMiB: 32768, Type: "DDR4", Health: redfish.OK},
			{Name: "DIMM.B1", CapacityMiB: 32768, Type: "DDR4", Health: redfish.OK},
		},
		Disks: []redfish.Disk{
			{Name: "Disk 0", Model: "MZ7L3480", SerialNumber: "S6KMNA0", CapacityBytes: 480103981056, Media: "SSD", Health: redfish.OK},
		},
		NetworkCards: []redfish.NetworkCard{
			{Name: "NIC.Integrated.1-1", MAC: "b4:96:91:aa:bb:01", SpeedMbps: 25000, Link: "LinkUp", Health: redfish.OK},
		},
		Firmware: []redfish.Firmware{{Name: "BIOS", Version: "1.10.2"}, {Name: "Integrated Dell Remote Access Controller", Version: "7.00.30.00"}},
		Sensors: []redfish.Sensor{
			{Kind: redfish.Temperature, Name: "System Board Inlet Temp", Reading: "21 °C", Health: redfish.OK},
			{Kind: redfish.Fan, Name: "Fan 1", Reading: "8400 RPM", Health: redfish.OK},
			{Kind: redfish.PowerSupply, Name: "PS1", Health: redfish.OK},
		},
	}
}

// connect returns a client for f, signed in as admin, trusting the
// certificate f shows now.
func connect(t *testing.T, f *redfishtest.Interface) *redfish.Client {
	t.Helper()
	c := redfish.New(f.Address(), "admin", "secret", f.Fingerprint())
	t.Cleanup(c.Close)
	return c
}

func TestTheHardwareIsReadAsTheInterfaceGivesIt(t *testing.T) {
	ctx := context.Background()
	f := redfishtest.New(t, "admin", "secret", server())
	c := connect(t, f)

	path, id, err := c.System(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := server().Identity; id != want {
		t.Errorf("identity: got %+v, want %+v", id, want)
	}
	hw, state, err := c.Hardware(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(hw, server()) {
		t.Errorf("hardware:\n got %+v\nwant %+v", hw, server())
	}
	if state != (redfish.State{Power: redfish.PowerOff, Health: redfish.OK, UUID: server().UUID}) {
		t.Errorf("state: got %+v", state)
	}
	if troubles := hw.Troubles(); len(troubles) != 0 {
		t.Errorf("a healthy server has troubles: %v", troubles)
	}
}

func TestWithoutAFirmwareInventoryTheBIOSAndTheInterfaceGiveTheirVersions(t *testing.T) {
	ctx := context.Background()
	f := redfishtest.New(t, "admin", "secret", server())
	f.Update(func(s *redfishtest.System) {
		s.NoInventory = true
		s.Hardware.Firmware = []redfish.Firmware{{Name: "BIOS", Version: "2.1"}, {Name: "Management interface", Version: "5.10"}}
	})
	c := connect(t, f)
	path, _, err := c.System(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hw, _, err := c.Hardware(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	want := []redfish.Firmware{{Name: "BIOS", Version: "2.1"}, {Name: "Management interface", Version: "5.10"}}
	if !reflect.DeepEqual(hw.Firmware, want) {
		t.Errorf("firmware: got %+v, want %+v", hw.Firmware, want)
	}
}

func TestAPartTheInterfaceLacksIsLeftOutAndOneItFailsToGiveFailsTheRead(t *testing.T) {
	ctx := context.Background()
	f := redfishtest.New(t, "admin", "secret", server())
	c := connect(t, f)
	path, _, err := c.System(ctx)
	if err != nil {
		t.Fatal(err)
	}

	f.Update(func(s *redfishtest.System) { s.Fail = map[string]int{path + "/Memory": http.StatusNotFound} })
	hw, _, err := c.Hardware(ctx, path)
	if err != nil {
		t.Fatalf("an interface without memory modules: %v", err)
	}
	if len(hw.Memory) != 0 || hw.MemoryGiB != 64 {
		t.Errorf("memory: got %+v and %v GiB", hw.Memory, hw.MemoryGiB)
	}

	f.Update(func(s *redfishtest.System) {
		s.Fail = map[string]int{path + "/Storage/0/Drives/0": http.StatusInternalServerError}
	})
	if _, _, err := c.Hardware(ctx, path); err == nil {
		t.Error("a disk the interface failed to give read as no disk")
	}
}

func TestUnhealthyPartsAreTroubles(t *testing.T) {
	hw := server()
	hw.Sensors[1].Health = redfish.Critical
	hw.Disks[0].Health = redfish.Warning
	got := hw.Troubles()
	want := []redfish.Trouble{{Part: "disk Disk 0", Health: redfish.Warning}, {Part: "fan Fan 1", Health: redfish.Critical}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestOnlyThePinnedCertificateIsTrusted(t *testing.T) {
	ctx := context.Background()
	f := redfishtest.New(t, "admin", "secret", server())

	first := redfish.New(f.Address(), "admin", "secret", "")
	defer first.Close()
	path, _, err := first.System(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first.Certificate() != f.Fingerprint() {
		t.Fatalf("seen %q, shown %q", first.Certificate(), f.Fingerprint())
	}

	pinned := connect(t, f)
	if _, err := pinned.State(ctx, path); err != nil {
		t.Fatal(err)
	}
	f.NewCertificate(t)
	_, err = redfish.New(f.Address(), "admin", "secret", pinned.Certificate()).State(ctx, path)
	if !errors.Is(err, redfish.ErrCertificateChanged) {
		t.Fatalf("another certificate: got %v", err)
	}
}

func TestAWrongPasswordIsRefused(t *testing.T) {
	ctx := context.Background()
	f := redfishtest.New(t, "admin", "secret", server())
	c := redfish.New(f.Address(), "admin", "wrong", f.Fingerprint())
	defer c.Close()
	if _, _, err := c.System(ctx); !errors.Is(err, redfish.ErrUnauthorized) {
		t.Fatalf("got %v", err)
	}
	if ok, err := c.SignsIn(ctx, "/redfish/v1/Systems/1"); ok || err != nil {
		t.Fatalf("signs in: %v, %v", ok, err)
	}
}

func TestLanvoysAccountIsCreatedThenGivenANewPassword(t *testing.T) {
	ctx := context.Background()
	f := redfishtest.New(t, "admin", "secret", server())
	c := connect(t, f)

	if err := c.SetAccount(ctx, "lanvoy", "first-Pass1", redfish.Administrator); err != nil {
		t.Fatal(err)
	}
	if password, role, ok := f.Password("lanvoy"); !ok || password != "first-Pass1" || role != redfish.Administrator {
		t.Fatalf("created: %q %q %v", password, role, ok)
	}
	if err := c.SetAccount(ctx, "lanvoy", "second-Pass2", redfish.Administrator); err != nil {
		t.Fatal(err)
	}
	if password, _, _ := f.Password("lanvoy"); password != "second-Pass2" {
		t.Fatalf("set again: %q", password)
	}
	if n := strings.Count(strings.Join(f.Requests(), "\n"), "POST /redfish/v1/AccountService/Accounts"); n != 1 {
		t.Errorf("created %d times", n)
	}
	lanvoy := redfish.New(f.Address(), "lanvoy", "second-Pass2", f.Fingerprint())
	defer lanvoy.Close()
	if ok, err := lanvoy.SignsIn(ctx, "/redfish/v1/Systems/1"); !ok || err != nil {
		t.Fatalf("Lanvoy's account signs in: %v, %v", ok, err)
	}
}

func TestOnAnInterfaceWithSlotsLanvoysAccountFillsAnEmptyOne(t *testing.T) {
	ctx := context.Background()
	f := redfishtest.New(t, "admin", "secret", server())
	f.Update(func(s *redfishtest.System) { s.Slots = true })
	c := connect(t, f)
	if err := c.SetAccount(ctx, "lanvoy", "slot-Pass1", redfish.Administrator); err != nil {
		t.Fatal(err)
	}
	if password, _, ok := f.Password("lanvoy"); !ok || password != "slot-Pass1" {
		t.Fatalf("got %q %v", password, ok)
	}
	for _, user := range []string{"a", "b", "c"} {
		if err := c.SetAccount(ctx, user, "x-Pass1", redfish.Administrator); err != nil {
			t.Fatal(err)
		}
	}
	err := c.SetAccount(ctx, "d", "x-Pass1", redfish.Administrator)
	if err == nil || !strings.Contains(err.Error(), "no free account slot") {
		t.Fatalf("full slots: got %v", err)
	}
}

func TestResetsSwitchThePower(t *testing.T) {
	ctx := context.Background()
	f := redfishtest.New(t, "admin", "secret", server())
	c := connect(t, f)
	path, _, err := c.System(ctx)
	if err != nil {
		t.Fatal(err)
	}
	power := func() string {
		s, err := c.State(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		return s.Power
	}
	if err := c.Reset(ctx, path, redfish.On); err != nil || power() != redfish.PowerOn {
		t.Fatalf("on: %v, %s", err, power())
	}
	f.Update(func(s *redfishtest.System) { s.Listens = false })
	if err := c.Reset(ctx, path, redfish.GracefulShutdown); err != nil || power() != redfish.PowerOn {
		t.Fatalf("a shutdown nobody answers: %v, %s", err, power())
	}
	if err := c.Reset(ctx, path, redfish.ForceOff); err != nil || power() != redfish.PowerOff {
		t.Fatalf("forced off: %v, %s", err, power())
	}
	if err := c.Reset(ctx, path, "Nmi"); err == nil || !strings.Contains(err.Error(), "offers no Nmi") {
		t.Fatalf("a reset the interface does not offer: %v", err)
	}
}

func TestARefusalCarriesTheInterfacesReason(t *testing.T) {
	ctx := context.Background()
	f := redfishtest.New(t, "admin", "secret", server())
	f.Update(func(s *redfishtest.System) {
		s.Fail = map[string]int{"/redfish/v1/AccountService/Accounts": http.StatusBadRequest}
	})
	err := connect(t, f).SetAccount(ctx, "lanvoy", "p", redfish.Administrator)
	var refused *redfish.Error
	if !errors.As(err, &refused) || refused.Status != http.StatusBadRequest || refused.Message != "pretend failure" {
		t.Fatalf("got %v", err)
	}
}

func TestNewPasswordsFitTheInterfacesRules(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		p := redfish.NewPassword()
		if len(p) != 20 {
			t.Fatalf("%q has %d characters", p, len(p))
		}
		kinds := map[string]bool{}
		for _, r := range p {
			switch {
			case unicode.IsUpper(r):
				kinds["capital"] = true
			case unicode.IsLower(r):
				kinds["small"] = true
			case unicode.IsDigit(r):
				kinds["digit"] = true
			case strings.ContainsRune("-_.", r):
				kinds["mark"] = true
			default:
				t.Fatalf("%q holds %q", p, r)
			}
		}
		if len(kinds) != 4 {
			t.Fatalf("%q lacks a kind of character: %v", p, kinds)
		}
		if seen[p] {
			t.Fatalf("%q came twice", p)
		}
		seen[p] = true
	}
}

func TestAddressesAreHostsWithAnOptionalPort(t *testing.T) {
	for _, good := range []string{"10.0.0.5", "bmc-1.example.com", "10.0.0.5:8443", "[fd00::5]:443"} {
		if err := redfish.CheckAddress(good); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
	for _, bad := range []string{"", "https://10.0.0.5", "10.0.0.5/redfish", "admin@10.0.0.5", "10.0.0.5:0", "10.0.0.5:http"} {
		if err := redfish.CheckAddress(bad); err == nil {
			t.Errorf("%q passed", bad)
		}
	}
}
