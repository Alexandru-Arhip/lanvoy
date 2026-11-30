package machines

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/redfish"
	"github.com/Alexandru-Arhip/lanvoy/internal/redfish/redfishtest"
)

// server is a machine's hardware as its interface reports it.
func server(uuid, serial string) management.Hardware {
	return management.Hardware{
		Identity: management.Identity{
			UUID: uuid, SerialNumber: serial, Manufacturer: "Dell Inc.", Model: "PowerEdge R650", Name: "System",
		},
		Processors: []management.Processor{{Name: "CPU.Socket.1", Model: "Intel Xeon Gold 6338", Cores: 32, Threads: 64, Health: management.OK}},
		MemoryGiB:  64,
		Memory:     []management.Module{{Name: "DIMM.A1", CapacityMiB: 65536, Type: "DDR4", Health: management.OK}},
		Disks:      []management.Disk{{Name: "Disk 0", Model: "MZ7L3480", SerialNumber: "S6KMNA0", CapacityBytes: 480103981056, Media: "SSD", Health: management.OK}},
		NetworkCards: []management.NetworkCard{
			{Name: "NIC.Integrated.1-1", MAC: "b4:96:91:aa:bb:01", SpeedMbps: 25000, Link: "LinkUp", Health: management.OK},
		},
		Firmware: []management.Firmware{{Name: "BIOS", Version: "1.10.2"}, {Name: "iDRAC", Version: "7.00.30.00"}},
		Sensors: []management.Sensor{
			{Kind: management.Temperature, Name: "Inlet Temp", Reading: "21 °C", Health: management.OK},
			{Kind: management.Fan, Name: "Fan 1", Reading: "8400 RPM", Health: management.OK},
		},
	}
}

// newInterface starts a pretend management interface with an admin
// account, managing a server.
func newInterface(t *testing.T, uuid, serial string) *redfishtest.Interface {
	t.Helper()
	return redfishtest.New(t, "admin", "secret", server(uuid, serial))
}

// interfaceFixture is a fixture whose waits for power are short, with flags.
func interfaceFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.machines.UseFlags(flags.New(f.db.Core))
	f.machines.powerTimeout, f.machines.powerPoll = 2*time.Second, 10*time.Millisecond
	return f
}

// previewInterface previews connecting the interface i as admin.
func (f *fixture) previewInterface(t *testing.T, i *redfishtest.Interface) (changes.Preview, error) {
	t.Helper()
	handle := f.give(t, Credentials{Username: "admin", Password: "secret"})
	return f.engine.Preview(t.Context(), f.grace, ConnectInterfaceKind,
		ConnectInterfaceParameters{Address: i.Address(), Credentials: handle, RequestedBy: f.grace})
}

// connectInterface previews, approves and starts connecting the interface
// i, and returns the machine it belongs to.
func (f *fixture) connectInterface(t *testing.T, i *redfishtest.Interface) Machine {
	t.Helper()
	p, err := f.previewInterface(t, i)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	report := f.approveAndStart(t, p)
	if report.State != changes.Succeeded {
		t.Fatalf("connecting the interface: %+v", report.Steps)
	}
	return f.interfaceMachine(t, i)
}

// approveAndStart approves a change if it needs it, and starts it.
func (f *fixture) approveAndStart(t *testing.T, p changes.Preview) changes.Report {
	t.Helper()
	if len(p.ApprovalReasons) > 0 {
		if err := f.engine.Approve(t.Context(), p.ChangeID, f.grace, "123456", "testing"); err != nil {
			t.Fatalf("approve: %v", err)
		}
	}
	report, err := f.engine.Start(t.Context(), p.ChangeID, f.grace)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	return report
}

// previewAndRun previews a change, approves it if it needs it, starts it,
// and returns both the preview and the report.
func (f *fixture) previewAndRun(t *testing.T, kind string, parameters any) (changes.Preview, changes.Report) {
	t.Helper()
	p, err := f.engine.Preview(t.Context(), f.grace, kind, parameters)
	if err != nil {
		t.Fatalf("preview %s: %v", kind, err)
	}
	return p, f.approveAndStart(t, p)
}

// interfaceMachine returns the machine whose interface i is.
func (f *fixture) interfaceMachine(t *testing.T, i *redfishtest.Interface) Machine {
	t.Helper()
	mi, err := f.machines.interfaceAt(t.Context(), i.Address(), Redfish)
	if err != nil || mi == nil {
		t.Fatalf("the interface at %s: %v", i.Address(), err)
	}
	m, err := f.machines.Machine(t.Context(), mi.MachineID)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// observe reads every machine once, and waits for the hardware reads.
func (f *fixture) observe(t *testing.T) {
	t.Helper()
	_ = f.machines.ObserveOnce(t.Context())
	f.machines.pendingWork.Wait()
}

func (f *fixture) flag(t *testing.T, subject string) (flags.Level, string) {
	t.Helper()
	for _, fl := range f.flagged(t) {
		if fl.Subject == subject {
			return fl.Level, fl.Message
		}
	}
	return "", ""
}

// outside returns the outside changes recorded on a machine, as "fact:
// before -> after".
func (f *fixture) outside(t *testing.T, id int64) []string {
	t.Helper()
	rows, err := f.db.Superuser.Query(t.Context(),
		"SELECT fact || ': ' || before || ' -> ' || after FROM history.outside_changes WHERE machine_id = $1 ORDER BY id", id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestConnectingAnInterfaceRecordsANewMachineAndForgetsTheCredentials(t *testing.T) {
	f := interfaceFixture(t)
	metal := newInterface(t, "4c4c4544-0042-3510-8051-b4c04f4e3132", "B51QN12")

	p, err := f.previewInterface(t, metal)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(p.Steps))
	for i, s := range p.Steps {
		names[i] = s.Name
	}
	want := []string{
		"Record the machine B51QN12, system UUID 4c4c4544-0042-3510-8051-b4c04f4e3132, serial number B51QN12, known through the Redfish interface at " +
			metal.Address() + ", trusting its certificate, SHA-256 " + metal.Fingerprint(),
		"Create Lanvoy's own account, lanvoy, with the Administrator role, on the Redfish interface at " + metal.Address(),
		"Give Grace Example, who asked, the whole scope on B51QN12",
		"Forget the credentials given to connect the management interface",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("steps:\n got %q\nwant %q", names, want)
	}
	if !p.Access || len(p.ApprovalReasons) == 0 {
		t.Errorf("connecting an interface is no access change: %+v", p)
	}

	report := f.approveAndStart(t, p)
	if report.State != changes.Succeeded {
		t.Fatalf("report: %+v", report.Steps)
	}
	m := f.interfaceMachine(t, metal)
	if m.HostName != "B51QN12" || m.State != Observed || m.OSReached || m.SerialNumber != "B51QN12" || m.Address != "" {
		t.Errorf("machine: %+v", m)
	}
	password, role, ok := metal.Password(AccountName)
	if !ok || role != redfish.Administrator || len(password) != 20 {
		t.Errorf("Lanvoy's account: %q, %q, %v", password, role, ok)
	}
	if n := f.count(t, "SELECT count(*) FROM engine.given_credentials"); n != 0 {
		t.Errorf("%d given credentials kept", n)
	}
	if n := f.count(t, "SELECT count(*) FROM accounts.scopes WHERE machine_id = $1 AND person_id = $2 AND level = 'whole'", m.ID, f.grace); n != 1 {
		t.Errorf("the scope of who asked: %d", n)
	}
	var sealed []byte
	if err := f.db.Superuser.QueryRow(t.Context(), "SELECT password FROM live.machine_interfaces WHERE machine_id = $1", m.ID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(sealed), password) {
		t.Error("Lanvoy's password is kept in plain text")
	}
	if _, err := f.engine.Preview(t.Context(), f.grace, AdoptKind, MachineParameters{Machine: m.ID}); err == nil ||
		!strings.Contains(err.Error(), "connect it over SSH first") {
		t.Errorf("adopting a machine without an operating system: %v", err)
	}
}

func TestAnInterfaceJoinsTheMachineLanvoyManagesOverSSH(t *testing.T) {
	for _, tc := range []struct {
		name   string
		uuid   func(f *fixture) string
		serial string
		match  string
	}{
		{"the same system UUID", func(f *fixture) string { return f.lab1.facts.SystemUUID }, "", "its system UUID, "},
		{"the UUID's fields in the other byte order", func(f *fixture) string { return swapUUID(f.lab1.facts.SystemUUID) }, "", "its system UUID, "},
		{"the serial number", func(*fixture) string { return newHandle() }, "CZ2045ABCD", "its serial number, CZ2045ABCD, matches"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := interfaceFixture(t)
			f.lab1.facts.SerialNumber = "CZ2045ABCD"
			f.connect(t, f.debianKey())
			i := newInterface(t, tc.uuid(f), tc.serial)
			p, err := f.previewInterface(t, i)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(p.Steps[0].Name, "as the interface of lab-1, which Lanvoy knows already: "+tc.match) {
				t.Fatalf("record step: %s", p.Steps[0].Name)
			}
			if r := f.approveAndStart(t, p); r.State != changes.Succeeded {
				t.Fatalf("report: %+v", r.Steps)
			}
			m := f.interfaceMachine(t, i)
			if m.HostName != "lab-1" || !m.OSReached || f.count(t, "SELECT count(*) FROM live.machines") != 1 {
				t.Errorf("not one machine: %+v", m)
			}
		})
	}
}

func TestAPlaceholderSerialNumberJoinsNothing(t *testing.T) {
	f := interfaceFixture(t)
	f.lab1.facts.SerialNumber = "To Be Filled By O.E.M."
	f.connect(t, f.debianKey())
	m := f.connectInterface(t, newInterface(t, newHandle(), "To Be Filled By O.E.M."))
	if m.OSReached || f.count(t, "SELECT count(*) FROM live.machines") != 2 {
		t.Errorf("a placeholder joined: %+v", m)
	}
}

func TestConnectingOverSSHJoinsAMachineKnownThroughItsInterface(t *testing.T) {
	f := interfaceFixture(t)
	i := newInterface(t, f.lab1.facts.SystemUUID, "")
	known := f.connectInterface(t, i)
	if known.HostName != f.lab1.facts.SystemUUID {
		t.Fatalf("without a host name or a serial number, the label is the UUID: %q", known.HostName)
	}

	p, err := f.previewConnect(t, f.give(t, f.debianKey()))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(p.Steps[0].Name, ", as "+known.HostName+", which Lanvoy knows through its management interface: its system UUID matches") {
		t.Fatalf("record step: %s", p.Steps[0].Name)
	}
	if r := f.approveAndStart(t, p); r.State != changes.Succeeded {
		t.Fatalf("report: %+v", r.Steps)
	}
	m, err := f.machines.Machine(t.Context(), known.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !m.OSReached || m.HostName != "lab-1" || m.Address != f.lab1.address || m.Management == nil || !m.ConnectedAt.Equal(known.ConnectedAt) {
		t.Errorf("joined machine: %+v", m)
	}
	if n := f.count(t, "SELECT count(*) FROM live.machines"); n != 1 {
		t.Errorf("%d machines", n)
	}
	f.observe(t)
	if m, _ = f.machines.Machine(t.Context(), known.ID); !m.Reachable || m.Distribution != "debian" {
		t.Errorf("read after joining: %+v", m)
	}
}

func TestAnInterfaceWithoutAUsableUUIDOrBesideAnotherIsRefused(t *testing.T) {
	f := interfaceFixture(t)
	if _, err := f.previewInterface(t, newInterface(t, "00000000-0000-0000-0000-000000000000", "X1")); err == nil ||
		!strings.Contains(err.Error(), "reports no usable system UUID") {
		t.Errorf("zeros: %v", err)
	}
	f.connectInterface(t, newInterface(t, f.lab1.facts.SystemUUID, ""))
	_, err := f.previewInterface(t, newInterface(t, f.lab1.facts.SystemUUID, ""))
	if err == nil || !strings.Contains(err.Error(), "has a management interface at") {
		t.Errorf("a second interface for the same machine: %v", err)
	}
}

func TestOnlyThePinnedCertificateIsTrustedUntilTheInterfaceIsConnectedAgain(t *testing.T) {
	f := interfaceFixture(t)
	i := newInterface(t, newHandle(), "B51QN12")
	m := f.connectInterface(t, i)
	f.observe(t)

	i.NewCertificate(t)
	f.observe(t)
	level, message := f.flag(t, certificateFlag(m.ID))
	if level != flags.ActNow || !strings.Contains(message, "shows another certificate than the one Lanvoy trusts") {
		t.Fatalf("flag: %s %q", level, message)
	}
	if m = f.interfaceMachine(t, i); !strings.Contains(m.Management.ReadError, "another certificate") {
		t.Errorf("read error: %q", m.Management.ReadError)
	}
	if _, err := f.engine.Preview(t.Context(), f.grace, PowerOnKind, PowerParameters{Machines: []int64{m.ID}}); err == nil {
		t.Error("Lanvoy switched the power through an interface it does not trust")
	}

	p, err := f.previewInterface(t, i)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Steps[0].Name, ", again, as B51QN12's") || !strings.Contains(p.Steps[0].Name, i.Fingerprint()) {
		t.Fatalf("connecting again: %s", p.Steps[0].Name)
	}
	if r := f.approveAndStart(t, p); r.State != changes.Succeeded {
		t.Fatalf("report: %+v", r.Steps)
	}
	if level, _ := f.flag(t, certificateFlag(m.ID)); level != "" {
		t.Error("the flag stays after connecting again")
	}
	f.observe(t)
	if m = f.interfaceMachine(t, i); m.Management.ReadError != "" || !m.Management.Reachable {
		t.Errorf("after connecting again: %+v", m.Management)
	}
}

func TestReadsRecordThePowerTheHardwareAndWhatChangedOutsideLanvoy(t *testing.T) {
	f := interfaceFixture(t)
	i := newInterface(t, newHandle(), "B51QN12")
	f.connectInterface(t, i)
	f.observe(t)

	m := f.interfaceMachine(t, i)
	if m.Management.State.Power != management.PowerOff || m.Management.Hardware == nil || m.Management.Hardware.Disks[0].Name != "Disk 0" {
		t.Fatalf("first read: %+v", m.Management)
	}
	if got := f.outside(t, m.ID); len(got) != 0 {
		t.Fatalf("the first read is no outside change: %q", got)
	}

	i.Update(func(s *redfishtest.System) {
		s.Power = management.PowerOn
		s.Hardware.Disks = append(s.Hardware.Disks, management.Disk{Name: "Disk 1", CapacityBytes: 960197124096, Health: management.OK})
		s.Hardware.Firmware[0].Version = "1.12.0"
	})
	f.observe(t)
	if got, want := f.outside(t, m.ID), []string{"power: off -> on"}; !slices.Equal(got, want) {
		t.Fatalf("within the hour: got %q, want %q", got, want)
	}
	f.clock.Advance(HardwareInterval)
	f.observe(t)
	want := []string{
		"power: off -> on",
		"disks: Disk 0 MZ7L3480 S6KMNA0 480103981056 bytes -> Disk 0 MZ7L3480 S6KMNA0 480103981056 bytes; Disk 1 960197124096 bytes",
		"firmware BIOS: 1.10.2 -> 1.12.0",
	}
	if got := f.outside(t, m.ID); !slices.Equal(got, want) {
		t.Fatalf("after the hour:\n got %q\nwant %q", got, want)
	}
}

func TestUnhealthyPartsAreFlaggedAtOnce(t *testing.T) {
	f := interfaceFixture(t)
	i := newInterface(t, newHandle(), "B51QN12")
	m := f.connectInterface(t, i)
	f.observe(t)

	i.Update(func(s *redfishtest.System) {
		s.Health = management.Critical
		s.Hardware.Sensors[1].Health = management.Critical
		s.Hardware.Disks[0].Health = management.Warning
	})
	f.observe(t)
	level, message := f.flag(t, hardwareFlag(m.ID))
	if level != flags.ActNow || message != "B51QN12's management interface reports trouble: disk Disk 0 (warning); fan Fan 1 (critical)." {
		t.Fatalf("critical: %s %q", level, message)
	}

	i.Update(func(s *redfishtest.System) {
		s.Health = management.Warning
		s.Hardware.Sensors[1].Health = management.OK
	})
	f.observe(t)
	if level, message := f.flag(t, hardwareFlag(m.ID)); level != flags.Attention || !strings.Contains(message, "disk Disk 0 (warning).") {
		t.Fatalf("warning: %s %q", level, message)
	}

	i.Update(func(s *redfishtest.System) {
		s.Hardware.Disks[0].Health = management.OK
	})
	f.clock.Advance(HardwareInterval)
	f.observe(t)
	if level, message := f.flag(t, hardwareFlag(m.ID)); level != flags.Attention || !strings.Contains(message, "trouble: the system (warning).") {
		t.Fatalf("a system in trouble in no part Lanvoy reads: %s %q", level, message)
	}

	i.Update(func(s *redfishtest.System) { s.Health = management.OK })
	f.observe(t)
	if level, _ := f.flag(t, hardwareFlag(m.ID)); level != "" {
		t.Error("a healthy machine stays flagged")
	}
}

func TestAnInterfaceThatStopsAnsweringIsLostAndRegained(t *testing.T) {
	f := interfaceFixture(t)
	i := newInterface(t, newHandle(), "B51QN12")
	m := f.connectInterface(t, i)
	f.observe(t)

	i.Update(func(s *redfishtest.System) { s.Fail = map[string]int{m.Management.SystemPath: 503} })
	for range MissedReadsAllowed {
		f.observe(t)
	}
	if m = f.interfaceMachine(t, i); m.Management.Reachable {
		t.Fatal("still reachable")
	}
	if _, err := f.engine.Preview(t.Context(), f.grace, ForceOffKind, PowerParameters{Machines: []int64{m.ID}}); err == nil ||
		!strings.Contains(err.Error(), "actions through it wait until it answers") {
		t.Errorf("an action through an unreachable interface: %v", err)
	}
	i.Update(func(s *redfishtest.System) { s.Fail = nil })
	f.observe(t)
	if n := f.count(t, "SELECT count(*) FROM history.machine_reachability WHERE machine_id = $1 AND event IN ('interface lost', 'interface regained')", m.ID); n != 2 {
		t.Errorf("%d reach events", n)
	}
}

func TestAnotherSystemAtTheAddressIsNotRead(t *testing.T) {
	f := interfaceFixture(t)
	i := newInterface(t, newHandle(), "B51QN12")
	f.connectInterface(t, i)
	i.Update(func(s *redfishtest.System) { s.Hardware.UUID = newHandle() })
	f.observe(t)
	if m := f.interfaceMachine(t, i); !strings.Contains(m.Management.ReadError, "another system answers at") {
		t.Errorf("read error: %q", m.Management.ReadError)
	}
}

func TestPowerOnNeedsNoApprovalAndForcingOffDoes(t *testing.T) {
	f := interfaceFixture(t)
	i := newInterface(t, newHandle(), "B51QN12")
	m := f.connectInterface(t, i)
	f.observe(t)

	p, report := f.previewAndRun(t, PowerOnKind, PowerParameters{Machines: []int64{m.ID}})
	if len(p.ApprovalReasons) != 0 || report.State != changes.Succeeded {
		t.Fatalf("power on: %v %+v", p.ApprovalReasons, report.Steps)
	}
	if p.Steps[0].Name != "Power on B51QN12 through its management interface, and wait until it reports the power on" {
		t.Errorf("power on: %s", p.Steps[0].Name)
	}
	p, report = f.previewAndRun(t, ForceOffKind, PowerParameters{Machines: []int64{m.ID}})
	if len(p.ApprovalReasons) == 0 || report.State != changes.Succeeded {
		t.Fatalf("force off: %v %+v", p.ApprovalReasons, report.Steps)
	}
	if got := p.Steps[0].Effects.Stops; !slices.Equal(got, []string{"everything running on B51QN12, without shutting down: unsaved data may be lost"}) {
		t.Errorf("force off stops %q", got)
	}
	if got := i.Resets(); !slices.Equal(got, []string{redfish.On, redfish.ForceOff}) {
		t.Errorf("resets: %q", got)
	}
	f.observe(t)
	if got := f.outside(t, m.ID); len(got) != 0 {
		t.Errorf("Lanvoy's own power changes recorded as outside changes: %q", got)
	}
	if m = f.interfaceMachine(t, i); m.Management.State.Power != management.PowerOff {
		t.Errorf("power: %q", m.Management.State.Power)
	}
}

func TestUndoingAPowerOnShutsDown(t *testing.T) {
	f := interfaceFixture(t)
	i := newInterface(t, newHandle(), "B51QN12")
	m := f.connectInterface(t, i)
	p, _ := f.previewAndRun(t, PowerOnKind, PowerParameters{Machines: []int64{m.ID}})
	undo, err := f.engine.Undo(t.Context(), p.ChangeID, f.grace)
	if err != nil {
		t.Fatal(err)
	}
	if undo.Steps[0].Name != "Shut down B51QN12 by pressing its power button through its management interface, and wait until it reports the power off" {
		t.Errorf("undo: %s", undo.Steps[0].Name)
	}
}

func TestAShutdownThatNobodyAnswersFailsWithoutForcingOff(t *testing.T) {
	f := interfaceFixture(t)
	i := newInterface(t, newHandle(), "B51QN12")
	m := f.connectInterface(t, i)
	i.Update(func(s *redfishtest.System) { s.Power, s.Listens = management.PowerOn, false })
	_, report := f.previewAndRun(t, ShutDownKind, PowerParameters{Machines: []int64{m.ID}})
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "Lanvoy never forces it off on its own") {
		t.Fatalf("report: %+v", report.Steps)
	}
	if got := i.Resets(); !slices.Equal(got, []string{redfish.GracefulShutdown}) {
		t.Errorf("resets: %q", got)
	}
}

func TestAnAdoptedMachineShutsDownAndRestartsThroughItsOperatingSystem(t *testing.T) {
	f := interfaceFixture(t)
	f.connect(t, f.debianKey())
	i := newInterface(t, f.lab1.facts.SystemUUID, "")
	f.lab1.powered(i)
	m := f.connectInterface(t, i)
	if _, err := f.db.Superuser.Exec(t.Context(), "UPDATE live.machines SET state = 'adopted' WHERE id = $1", m.ID); err != nil {
		t.Fatal(err)
	}
	f.observe(t)
	boot := f.lab1.facts.BootID

	p, report := f.previewAndRun(t, ShutDownKind, PowerParameters{Machines: []int64{m.ID}})
	if report.State != changes.Succeeded || p.Steps[0].Name != "Shut down lab-1 through its operating system, and wait until its management interface reports the power off" {
		t.Fatalf("shut down: %s %+v", p.Steps[0].Name, report.Steps)
	}
	if len(i.Resets()) != 0 {
		t.Errorf("the interface pressed the button: %q", i.Resets())
	}
	f.observe(t)
	m, _ = f.machines.Machine(t.Context(), m.ID)
	if m.ReadError != "its management interface reports the power off" {
		t.Errorf("why lab-1 does not answer: %q", m.ReadError)
	}

	p, report = f.previewAndRun(t, PowerOnKind, PowerParameters{Machines: []int64{m.ID}})
	if report.State != changes.Succeeded || p.Steps[0].Name != "Power on lab-1 through its management interface, and wait until its operating system answers" {
		t.Fatalf("power on: %s %+v", p.Steps[0].Name, report.Steps)
	}
	if f.lab1.facts.BootID == boot {
		t.Fatal("lab-1 did not start anew")
	}
	f.observe(t)
	if got := f.outside(t, m.ID); len(got) != 0 {
		t.Fatalf("powering on recorded as an outside change: %q", got)
	}
	p, report = f.previewAndRun(t, RestartKind, RestartParameters{Machines: []int64{m.ID}})
	if report.State != changes.Succeeded || p.Steps[0].Name != "Restart lab-1 and wait until it answers" {
		t.Fatalf("restart: %s %+v", p.Steps[0].Name, report.Steps)
	}
	for range MissedReadsAllowed {
		f.observe(t)
	}
	if got := f.outside(t, m.ID); len(got) != 0 {
		t.Errorf("Lanvoy's own power changes recorded as outside changes: %q", got)
	}
}

func TestAShutdownWhoseConnectionEndsBeforeItsStatusSucceeds(t *testing.T) {
	f := interfaceFixture(t)
	f.connect(t, f.debianKey())
	i := newInterface(t, f.lab1.facts.SystemUUID, "")
	f.lab1.powered(i)
	f.lab1.dropsAtPoweroff = true
	m := f.connectInterface(t, i)
	if _, err := f.db.Superuser.Exec(t.Context(), "UPDATE live.machines SET state = 'adopted' WHERE id = $1", m.ID); err != nil {
		t.Fatal(err)
	}
	f.observe(t)
	if _, report := f.previewAndRun(t, ShutDownKind, PowerParameters{Machines: []int64{m.ID}}); report.State != changes.Succeeded {
		t.Fatalf("shut down: %+v", report.Steps)
	}
	if system := i.System(); system.Power != management.PowerOff || len(i.Resets()) != 0 {
		t.Errorf("power %s, resets %q", system.Power, i.Resets())
	}
}

func TestAnObservedMachineRestartsThroughItsInterface(t *testing.T) {
	f := interfaceFixture(t)
	f.connect(t, f.debianKey())
	i := newInterface(t, f.lab1.facts.SystemUUID, "")
	f.lab1.powered(i)
	m := f.connectInterface(t, i)
	p, report := f.previewAndRun(t, RestartKind, RestartParameters{Machines: []int64{m.ID}})
	if report.State != changes.Succeeded || p.Steps[0].Name != "Restart lab-1 cleanly through its management interface, and wait until it reports the power on" {
		t.Fatalf("restart: %s %+v", p.Steps[0].Name, report.Steps)
	}
	if got := i.Resets(); !slices.Equal(got, []string{redfish.GracefulRestart}) {
		t.Errorf("resets: %q", got)
	}
}

func TestIdentities(t *testing.T) {
	if got := swapUUID("00112233-4455-6677-8899-aabbccddeeff"); got != "33221100-5544-7766-8899-aabbccddeeff" {
		t.Errorf("swapped: %s", got)
	}
	for serial, usable := range map[string]bool{
		"B51QN12": true, "": false, "To Be Filled By O.E.M.": false, "Default string": false, "0000000000": false, "XXXXXXXX": false,
	} {
		if usableSerial(serial) != usable {
			t.Errorf("%q usable: %v", serial, !usable)
		}
	}
	for uuid, usable := range map[string]bool{
		"4c4c4544-0042-3510-8051-b4c04f4e3132": true, "00000000-0000-0000-0000-000000000000": false,
		"ffffffff-ffff-ffff-ffff-ffffffffffff": false, "not a uuid": false,
	} {
		if usableUUID(uuid) != usable {
			t.Errorf("%q usable: %v", uuid, !usable)
		}
	}
}
