package machines

import (
	"encoding/hex"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bougou/go-ipmi/pkg/types"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/ipmi"
	"github.com/Alexandru-Arhip/lanvoy/internal/ipmi/ipmitest"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
)

// newIPMI starts a pretend IPMI interface with an admin account, a
// temperature, a fan and a power supply.
func newIPMI(t *testing.T, guid [16]byte) *ipmitest.Interface {
	t.Helper()
	i := ipmitest.New(t, "admin", "secret")
	i.SetGUID(guid)
	i.AddSensor(ipmitest.Sensor{Number: 1, Name: "CPU Temp", Type: types.SensorTypeTemperature, Unit: types.SensorUnitType_DegreesC, Raw: 45})
	i.AddSensor(ipmitest.Sensor{Number: 2, Name: "FAN1", Type: types.SensorTypeFan, Unit: types.SensorUnitType_RPM, Raw: 60, M: 100})
	i.AddSensor(ipmitest.Sensor{Number: 3, Name: "PSU1", Type: types.SensorTypePowerSupply, Discrete: true, States: 1})
	return i
}

// guidOf writes a UUID's bytes as an interface sends them: as written,
// reversed as IPMI's specification orders them, or in SMBIOS's order.
func guidOf(t *testing.T, uuid, order string) [16]byte {
	t.Helper()
	b, err := hex.DecodeString(strings.ReplaceAll(uuid, "-", ""))
	if err != nil || len(b) != 16 {
		t.Fatalf("UUID %q", uuid)
	}
	switch order {
	case "IPMI":
		slices.Reverse(b)
	case "SMBIOS":
		slices.Reverse(b[0:4])
		slices.Reverse(b[4:6])
		slices.Reverse(b[6:8])
	}
	return [16]byte(b)
}

func (f *fixture) previewIPMI(t *testing.T, i *ipmitest.Interface) (changes.Preview, error) {
	t.Helper()
	handle := f.give(t, Credentials{Username: "admin", Password: "secret"})
	return f.engine.Preview(t.Context(), f.grace, ConnectInterfaceKind,
		ConnectInterfaceParameters{Protocol: IPMI, Address: i.Address(), Credentials: handle, RequestedBy: f.grace})
}

func (f *fixture) connectIPMI(t *testing.T, i *ipmitest.Interface) Machine {
	t.Helper()
	p, err := f.previewIPMI(t, i)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if report := f.approveAndStart(t, p); report.State != changes.Succeeded {
		t.Fatalf("connecting the interface: %+v", report.Steps)
	}
	return f.ipmiMachine(t, i)
}

func (f *fixture) ipmiMachine(t *testing.T, i *ipmitest.Interface) Machine {
	t.Helper()
	mi, err := f.machines.interfaceAt(t.Context(), i.Address(), IPMI)
	if err != nil || mi == nil {
		t.Fatalf("the IPMI interface at %s: %v", i.Address(), err)
	}
	m, err := f.machines.Machine(t.Context(), mi.MachineID)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestConnectingAnIPMIInterfaceRecordsTheMachineAndForgetsTheCredentials(t *testing.T) {
	f := interfaceFixture(t)
	uuid := "4c4c4544-0042-3510-8051-b4c04f4e3132"
	i := newIPMI(t, guidOf(t, uuid, "IPMI"))
	p, err := f.previewIPMI(t, i)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(p.Steps))
	for n, s := range p.Steps {
		names[n] = s.Name
	}
	want := []string{
		"Record the machine PS-0001, system UUID " + uuid + ", serial number PS-0001, known through the IPMI interface at " +
			i.Address() + ", which signs and encrypts with cipher suite 17",
		"Create Lanvoy's own account, lanvoy, as administrator, on the IPMI interface at " + i.Address(),
		"Give Grace Example, who asked, the whole scope on PS-0001",
		"Forget the credentials given to connect the management interface",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("steps:\n got %q\nwant %q", names, want)
	}
	if !p.Access || len(p.ApprovalReasons) == 0 {
		t.Errorf("connecting an IPMI interface is no access change: %+v", p)
	}
	if report := f.approveAndStart(t, p); report.State != changes.Succeeded {
		t.Fatalf("report: %+v", report.Steps)
	}
	m := f.ipmiMachine(t, i)
	if m.SystemUUID != uuid || m.HostName != "PS-0001" || m.State != Observed || m.OSReached ||
		m.Management.Protocol != IPMI || m.Management.CipherSuite != 17 || m.Management.Certificate != "" {
		t.Errorf("machine: %+v, interface %+v", m, m.Management)
	}
	password, slot := i.Password(AccountName)
	if len(password) != ipmi.PasswordLength || slot != 3 || !i.Administrator(AccountName) {
		t.Errorf("Lanvoy's account: %q in slot %d, administrator %v", password, slot, i.Administrator(AccountName))
	}
	if n := f.count(t, "SELECT count(*) FROM engine.given_credentials"); n != 0 {
		t.Errorf("%d given credentials kept", n)
	}
}

func TestAnIPMIInterfaceJoinsTheMachineWhateverOrderItSendsTheGUIDIn(t *testing.T) {
	for _, order := range []string{"IPMI", "SMBIOS", "as written"} {
		t.Run(order, func(t *testing.T) {
			f := interfaceFixture(t)
			f.connect(t, f.debianKey())
			i := newIPMI(t, guidOf(t, f.lab1.facts.SystemUUID, order))
			p, err := f.previewIPMI(t, i)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(p.Steps[0].Name, "as the interface of lab-1, which Lanvoy knows already: its system UUID, ") {
				t.Fatalf("record step: %s", p.Steps[0].Name)
			}
			if r := f.approveAndStart(t, p); r.State != changes.Succeeded {
				t.Fatalf("report: %+v", r.Steps)
			}
			if m := f.ipmiMachine(t, i); m.HostName != "lab-1" || f.count(t, "SELECT count(*) FROM live.machines") != 1 {
				t.Errorf("not one machine: %+v", m)
			}
		})
	}
}

func TestRedfishTakesThePlaceOfIPMIAndNeverTheReverse(t *testing.T) {
	f := interfaceFixture(t)
	uuid := "4c4c4544-0042-3510-8051-b4c04f4e3132"
	old := newIPMI(t, guidOf(t, uuid, "IPMI"))
	m := f.connectIPMI(t, old)

	redfish := newInterface(t, uuid, "PS-0001")
	p, err := f.previewInterface(t, redfish)
	if err != nil {
		t.Fatal(err)
	}
	if want := "matches, in place of its IPMI interface at " + old.Address(); !strings.HasSuffix(p.Steps[0].Name, want) {
		t.Fatalf("record step: %s", p.Steps[0].Name)
	}
	if r := f.approveAndStart(t, p); r.State != changes.Succeeded {
		t.Fatalf("report: %+v", r.Steps)
	}
	if got := f.interfaceMachine(t, redfish); got.ID != m.ID || got.Management.Protocol != Redfish ||
		f.count(t, "SELECT count(*) FROM live.machine_interfaces") != 1 {
		t.Errorf("after Redfish: %+v", got.Management)
	}

	again := newIPMI(t, guidOf(t, uuid, "IPMI"))
	_, err = f.previewIPMI(t, again)
	if err == nil || !strings.Contains(err.Error(), "PS-0001 is connected over Redfish at "+redfish.Address()+", which serves all IPMI does") {
		t.Fatalf("IPMI beside Redfish: %v", err)
	}
}

func TestIPMIReadsEverySensorEachRoundAndFlagsAtOnce(t *testing.T) {
	f := interfaceFixture(t)
	i := newIPMI(t, guidOf(t, newHandle(), "IPMI"))
	f.connectIPMI(t, i)
	f.observe(t)
	m := f.ipmiMachine(t, i)
	hw := m.Management.Hardware
	if hw == nil || m.Management.State.Power != management.PowerOff || m.Management.State.Health != management.OK {
		t.Fatalf("read: %+v", m.Management)
	}
	if !slices.Equal(hw.Firmware, []management.Firmware{{Name: "Management interface", Version: ipmitest.Firmware}}) ||
		len(hw.Sensors) != 3 || hw.Sensors[0].Reading != "45 °C" || hw.Manufacturer != "Lanvoy Lab" || len(hw.Processors) != 0 {
		t.Errorf("hardware: %+v", *hw)
	}
	fullRead := m.Management.HardwareReadAt

	f.clock.Advance(time.Minute)
	i.SetSensor(1, func(s *ipmitest.Sensor) { s.Raw, s.Crossed = 95, "ucr" })
	f.observe(t)
	level, message := f.flag(t, hardwareFlag(m.ID))
	if level != flags.ActNow || message != "PS-0001's management interface reports trouble: temperature CPU Temp (critical)." {
		t.Errorf("flag: %s %q", level, message)
	}
	m = f.ipmiMachine(t, i)
	if s := m.Management.Hardware.Sensors[0]; s.Reading != "95 °C" || s.Health != management.Critical || m.Management.State.Health != management.Critical {
		t.Errorf("the round's sensors: %+v, health %s", m.Management.Hardware.Sensors, m.Management.State.Health)
	}
	if !m.Management.HardwareReadAt.Equal(fullRead) {
		t.Error("a change of health brought a full read, which the round's sensor readings make needless")
	}

	i.SetSensor(1, func(s *ipmitest.Sensor) { s.Raw, s.Crossed = 50, "" })
	i.SetPower(true)
	f.observe(t)
	if level, _ := f.flag(t, hardwareFlag(m.ID)); level != "" {
		t.Errorf("the flag stays: %s", level)
	}
	if got := f.outside(t, m.ID); !slices.Equal(got, []string{"power: off -> on"}) {
		t.Errorf("outside changes: %q", got)
	}
}

func TestIPMISwitchesThePowerAndRestartsByThePowerButton(t *testing.T) {
	f := interfaceFixture(t)
	i := newIPMI(t, guidOf(t, newHandle(), "IPMI"))
	m := f.connectIPMI(t, i)
	f.observe(t)

	p, report := f.previewAndRun(t, PowerOnKind, PowerParameters{Machines: []int64{m.ID}})
	if len(p.ApprovalReasons) != 0 || report.State != changes.Succeeded || !i.On() {
		t.Fatalf("power on: %v %+v", p.ApprovalReasons, report.Steps)
	}
	p, report = f.previewAndRun(t, RestartKind, RestartParameters{Machines: []int64{m.ID}})
	want := "Restart PS-0001 through its management interface: press its power button, wait until it reports the power off, " +
		"then power it on and wait until it reports the power on"
	if report.State != changes.Succeeded || p.Steps[0].Name != want || !i.On() {
		t.Fatalf("restart: %s %+v", p.Steps[0].Name, report.Steps)
	}
	p, report = f.previewAndRun(t, ForceOffKind, PowerParameters{Machines: []int64{m.ID}})
	if len(p.ApprovalReasons) == 0 || report.State != changes.Succeeded || i.On() {
		t.Fatalf("force off: %v %+v", p.ApprovalReasons, report.Steps)
	}
	if got := i.Controls(); !slices.Equal(got, []string{"power up", "soft shutdown", "power up", "power down"}) {
		t.Errorf("controls: %q", got)
	}
	f.observe(t)
	if got := f.outside(t, m.ID); len(got) != 0 {
		t.Errorf("Lanvoy's own power changes recorded as outside changes: %q", got)
	}
}

func TestAnIPMIRestartThatNobodyAnswersFailsWithoutForcingOff(t *testing.T) {
	f := interfaceFixture(t)
	i := newIPMI(t, guidOf(t, newHandle(), "IPMI"))
	m := f.connectIPMI(t, i)
	i.SetPower(true)
	i.Listens(false)
	_, report := f.previewAndRun(t, RestartKind, RestartParameters{Machines: []int64{m.ID}})
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "so it was not restarted; Lanvoy never forces it off on its own") {
		t.Fatalf("report: %+v", report.Steps)
	}
	if got := i.Controls(); !slices.Equal(got, []string{"soft shutdown"}) {
		t.Errorf("controls: %q", got)
	}
}

func TestATamperedIPMIReplyIsAFailedRead(t *testing.T) {
	f := interfaceFixture(t)
	i := newIPMI(t, guidOf(t, newHandle(), "IPMI"))
	m := f.connectIPMI(t, i)
	i.Tamper(func(b []byte) []byte {
		if len(b) > 30 && b[4] == 0x06 && b[5]&0x3f == 0 {
			b[len(b)-20] ^= 0x01
		}
		return b
	})
	f.observe(t)
	m, _ = f.machines.Machine(t.Context(), m.ID)
	if !strings.Contains(m.Management.ReadError, "failed its integrity check") || m.Management.MissedReads != 1 {
		t.Errorf("interface: missed %d, %q", m.Management.MissedReads, m.Management.ReadError)
	}
}

func TestUUIDSpellings(t *testing.T) {
	got := uuidSpellings("00112233-4455-6677-8899-aabbccddeeff")
	for _, want := range []string{
		"00112233-4455-6677-8899-aabbccddeeff", // as written
		"33221100-5544-7766-8899-aabbccddeeff", // SMBIOS's order
		"ffeeddcc-bbaa-9988-7766-554433221100", // IPMI's order
	} {
		if !slices.Contains(got, want) {
			t.Errorf("%s missing from %q", want, got)
		}
	}
}
