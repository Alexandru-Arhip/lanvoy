package machines

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/history"
	"github.com/Alexandru-Arhip/lanvoy/internal/inventory"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/redfish/redfishtest"
)

// withAssets has the fixture keep machines' assets in the inventory, which
// tells it when a machine's asset is out of use, as Lanvoy wires them.
func (f *fixture) withAssets(t *testing.T) *inventory.Service {
	t.Helper()
	if f.machines.flags == nil {
		f.machines.UseFlags(flags.New(f.db.Core))
	}
	inv := inventory.New(f.db.Core)
	inv.UseFlags(f.machines.flags)
	inv.OnOutOfUse(func(ctx context.Context, machine, person int64) {
		if err := f.machines.LeaveIfDone(ctx, machine, person); err != nil {
			t.Errorf("machine %d leaving: %v", machine, err)
		}
	})
	f.machines.UseAssets(inv)
	return inv
}

func assetOf(t *testing.T, inv *inventory.Service, machine int64) inventory.Asset {
	t.Helper()
	id, err := inv.AssetOf(t.Context(), machine)
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		return inventory.Asset{}
	}
	a, err := inv.Asset(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (f *fixture) machineAt(t *testing.T, address string) Machine {
	t.Helper()
	m, err := f.machines.machineAt(t.Context(), address)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// lab2Hardware is what readHardwareShell prints on a server with two
// processors, 64 GiB, two disks and a CD as virtual media, and two cards.
const lab2Hardware = `processor=Intel(R) Xeon(R) Silver 4210 CPU @ 2.20GHz|10|20
processor=Intel(R) Xeon(R) Silver 4210 CPU @ 2.20GHz|10|20
memory_bytes=68719476736
disk=NAME="sda" TYPE="disk" SIZE="480103981056" MODEL="MZ7L3480" SERIAL="S6KMNA0" ROTA="0" TRAN="sata"
disk=NAME="sr0" TYPE="rom" SIZE="1073741312" MODEL="Virtual CD" SERIAL="" ROTA="1" TRAN="usb"
disk=NAME="sdb" TYPE="disk" SIZE="4000787030016" MODEL="ST4000NM000A" SERIAL="WS20ABCD" ROTA="1" TRAN="sas"
hardware_card=eno1|AC:1F:6B:00:00:01|1000|up
hardware_card=eno2|ac:1f:6b:00:00:02|-1|down
hardware_read=yes
`

func TestOnlyAPhysicalMachineGetsAnAssetWithTheHardwareItsSystemReads(t *testing.T) {
	f := newFixture(t)

	// lab-2 runs on hardware, without an interface. Connected before
	// Lanvoy kept assets, it gets its asset at its next read, and its
	// system tells its hardware.
	f.lab2.facts.Virtualization, f.lab2.facts.Maker, f.lab2.facts.Model, f.lab2.facts.SerialNumber = "none", "Supermicro", "SYS-1029P-WTR", "S41907"
	f.lab2.hardware = lab2Hardware
	if report := f.connectAt(t, f.lab2.address, f.debianKey()); report.State != changes.Succeeded {
		t.Fatalf("connecting lab-2: %+v", report.Steps)
	}
	inv := f.withAssets(t)
	f.observe(t)

	// lab-1 is a KVM guest: no asset.
	f.lab1.facts.Virtualization, f.lab1.facts.Maker, f.lab1.facts.Model = "kvm", "QEMU", "Standard PC (Q35 + ICH9, 2009)"
	if report := f.connect(t, f.debianKey()); report.State != changes.Succeeded {
		t.Fatalf("connecting lab-1: %+v", report.Steps)
	}
	f.observe(t)
	guest := f.machineAt(t, f.lab1.address)
	if guest.Physical() || guest.Virtualization != "kvm" || assetOf(t, inv, guest.ID).ID != 0 {
		t.Errorf("the guest: physical %v, on %q, asset %+v", guest.Physical(), guest.Virtualization, assetOf(t, inv, guest.ID))
	}

	metal := f.machineAt(t, f.lab2.address)
	a := assetOf(t, inv, metal.ID)
	if !metal.Physical() || a.Name != "lab-2" || a.Kind != "server" || a.Maker != "Supermicro" || a.Model != "SYS-1029P-WTR" ||
		a.SerialNumber != "S41907" || a.State != "in use" {
		t.Errorf("lab-2's asset: %+v", a)
	}
	hw := metal.Hardware
	if hw == nil {
		t.Fatal("no hardware read")
	}
	want := []management.Processor{
		{Name: "CPU 1", Model: "Intel(R) Xeon(R) Silver 4210 CPU @ 2.20GHz", Cores: 10, Threads: 20},
		{Name: "CPU 2", Model: "Intel(R) Xeon(R) Silver 4210 CPU @ 2.20GHz", Cores: 10, Threads: 20},
	}
	if len(hw.Processors) != 2 || hw.Processors[0] != want[0] || hw.Processors[1] != want[1] || hw.MemoryGiB != 64 {
		t.Errorf("processors %+v, %v GiB", hw.Processors, hw.MemoryGiB)
	}
	disks := []management.Disk{
		{Name: "sda", Model: "MZ7L3480", SerialNumber: "S6KMNA0", CapacityBytes: 480103981056, Media: "SSD"},
		{Name: "sdb", Model: "ST4000NM000A", SerialNumber: "WS20ABCD", CapacityBytes: 4000787030016, Media: "HDD"},
	}
	if len(hw.Disks) != 2 || hw.Disks[0] != disks[0] || hw.Disks[1] != disks[1] {
		t.Errorf("disks %+v", hw.Disks)
	}
	cards := []management.NetworkCard{
		{Name: "eno1", MAC: "ac:1f:6b:00:00:01", SpeedMbps: 1000, Link: "LinkUp"},
		{Name: "eno2", MAC: "ac:1f:6b:00:00:02", Link: "LinkDown"},
	}
	if len(hw.NetworkCards) != 2 || hw.NetworkCards[0] != cards[0] || hw.NetworkCards[1] != cards[1] {
		t.Errorf("cards %+v", hw.NetworkCards)
	}

	// Its asset is kept, not made again, at each read; one that disagrees
	// is flagged.
	a.Model = "SYS-1029P"
	if err := inv.EditAsset(t.Context(), f.grace, a.ID, a.AssetInput); err != nil {
		t.Fatal(err)
	}
	f.observe(t)
	if again := assetOf(t, inv, metal.ID); again.ID != a.ID || f.count(t, "SELECT count(*) FROM facts.assets") != 1 {
		t.Errorf("the asset after a read: %+v", again)
	}
	if _, message := f.flag(t, fmt.Sprintf("asset disagreement:%d", a.ID)); !strings.Contains(message, "model SYS-1029P-WTR, not SYS-1029P") {
		t.Errorf("the disagreement: %q", message)
	}
}

func TestAMachineAnsweringWithAnotherSystemUUIDKeepsItsAssetOnceConfirmed(t *testing.T) {
	f := interfaceFixture(t)
	inv := f.withAssets(t)
	before := newHandle()
	i := newInterface(t, before, "B51QN12")
	m := f.connectInterface(t, i)
	a := assetOf(t, inv, m.ID)
	if a.ID == 0 || a.Maker != "Dell Inc." || a.Model != "PowerEdge R650" || a.SerialNumber != "B51QN12" {
		t.Fatalf("the interface's machine's asset: %+v", a)
	}
	other := f.connectInterface(t, newInterface(t, newHandle(), "C61RN23"))

	// A new motherboard: Lanvoy's own account answers with another system
	// UUID, and nothing reaches the machine until someone confirms.
	after := newHandle()
	i.Update(func(s *redfishtest.System) { s.Hardware.UUID = after })
	f.observe(t)
	m = f.interfaceMachine(t, i)
	if m.Answered == nil || *m.Answered != (AnsweredIdentity{UUID: after, Through: "its management interface"}) {
		t.Fatalf("answered %+v", m.Answered)
	}
	if level, message := f.flag(t, identityFlag(m.ID)); level != flags.ActNow || !strings.Contains(message, "with system UUID "+after+", not "+before) {
		t.Errorf("the flag: %s %q", level, message)
	}
	if err := f.machines.ConfirmIdentity(t.Context(), f.grace, m.ID, newHandle()); err == nil || !strings.Contains(err.Error(), "answers with system UUID "+after+" now") {
		t.Errorf("confirming another system UUID: %v", err)
	}

	// Answering with its own identity again, it is asked nothing more.
	i.Update(func(s *redfishtest.System) { s.Hardware.UUID = before })
	f.observe(t)
	if m = f.interfaceMachine(t, i); m.Answered != nil {
		t.Errorf("answered %+v", m.Answered)
	}
	if level, _ := f.flag(t, identityFlag(m.ID)); level != "" {
		t.Errorf("still flagged %s", level)
	}
	if err := f.machines.ConfirmIdentity(t.Context(), f.grace, m.ID, after); err == nil || !strings.Contains(err.Error(), "answers with its own identity") {
		t.Errorf("confirming a machine with its own identity: %v", err)
	}

	// Another machine's system UUID is refused.
	i.Update(func(s *redfishtest.System) { s.Hardware.UUID = other.Management.UUID })
	f.observe(t)
	if err := f.machines.ConfirmIdentity(t.Context(), f.grace, m.ID, other.Management.UUID); err == nil ||
		!strings.Contains(err.Error(), "is "+other.HostName+"'s") {
		t.Errorf("confirming another machine's system UUID: %v", err)
	}

	i.Update(func(s *redfishtest.System) { s.Hardware.UUID = after })
	f.observe(t)
	if err := f.machines.ConfirmIdentity(t.Context(), f.grace, m.ID, strings.ToUpper(after)); err != nil {
		t.Fatalf("confirming: %v", err)
	}
	f.observe(t)
	m = f.interfaceMachine(t, i)
	if m.SystemUUID != after || m.Management.UUID != after || m.Answered != nil || !m.Management.Reachable || m.Management.ReadError != "" {
		t.Errorf("the machine confirmed: %s, interface %s, answered %+v, reachable %v, %q",
			m.SystemUUID, m.Management.UUID, m.Answered, m.Management.Reachable, m.Management.ReadError)
	}
	if level, _ := f.flag(t, identityFlag(m.ID)); level != "" {
		t.Errorf("still flagged %s", level)
	}
	if kept := assetOf(t, inv, m.ID); kept.ID != a.ID {
		t.Errorf("the asset: %d, before %d", kept.ID, a.ID)
	}
	entries, err := history.List(t.Context(), f.db.Core, history.Filter{Thing: history.Thing{Kind: history.MachineThing, ID: m.ID}})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.Kind == history.IdentityChange {
			found = e.PersonID == f.grace && e.Summary == "system UUID "+before+" → "+after+", confirmed as the same machine"
		}
	}
	if !found {
		t.Errorf("the history: %+v", entries)
	}
}

func TestAWipedMachineLeavesOnceItsAssetIsSpareAndComesBackConnected(t *testing.T) {
	f, m, _ := wipeFixture(t, newDisk("sda", "sata"))
	inv := f.withAssets(t)
	f.observe(t)
	a := assetOf(t, inv, m.ID)
	if a.ID == 0 {
		t.Fatal("no asset")
	}
	address := m.Management.Address

	// Spare while it is not wiped, it stays.
	a.State = "spare"
	if err := inv.EditAsset(t.Context(), f.grace, a.ID, a.AssetInput); err != nil {
		t.Fatal(err)
	}
	if still, _ := f.machines.Machine(t.Context(), m.ID); !still.GoneAt.IsZero() {
		t.Fatal("a machine not wiped left")
	}

	// Wiped, it leaves at once.
	if _, report := f.previewAndRun(t, WipeKind, wipeParameters(m)); report.State != changes.Succeeded {
		t.Fatalf("wiping: %+v", report.Steps)
	}
	gone, err := f.machines.Machine(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gone.GoneAt.IsZero() || gone.Management != nil {
		t.Errorf("the machine wiped: gone %v, interface %+v", gone.GoneAt, gone.Management)
	}
	if list, _ := f.machines.Machines(t.Context()); len(list) != 0 {
		t.Errorf("%d machines listed", len(list))
	}
	if released := assetOf(t, inv, m.ID); released.ID != 0 {
		t.Errorf("the asset still records the machine: %+v", released)
	}
	if n := f.count(t, "SELECT count(*) FROM accounts.scopes WHERE machine_id = $1", m.ID); n != 0 {
		t.Errorf("%d scopes left", n)
	}
	if n := f.count(t, "SELECT count(*) FROM history.machine_departures WHERE machine_id = $1 AND reason = 'wiped on 2026-11-25, with its asset MX2041 spare'", m.ID); n != 1 {
		t.Errorf("%d departures recorded", n)
	}
	f.observe(t)

	// Connected again, it is the same machine, with its asset.
	handle := f.give(t, Credentials{Username: "admin", Password: "secret"})
	p, err := f.engine.Preview(t.Context(), f.grace, ConnectInterfaceKind, ConnectInterfaceParameters{Address: address, Credentials: handle, RequestedBy: f.grace})
	if err != nil {
		t.Fatal(err)
	}
	if report := f.approveAndStart(t, p); report.State != changes.Succeeded {
		t.Fatalf("connecting again: %+v", report.Steps)
	}
	back, err := f.machines.Machine(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !back.GoneAt.IsZero() || back.Management == nil {
		t.Errorf("the machine connected again: gone %v, interface %+v", back.GoneAt, back.Management)
	}
	if relinked := assetOf(t, inv, m.ID); relinked.ID != a.ID {
		t.Errorf("the asset: %d, before %d", relinked.ID, a.ID)
	}
}

func TestAWipedMachineLeavesOnceItsAssetIsRetiredAndOneWithASystemStays(t *testing.T) {
	f, m, _ := wipeFixture(t, newDisk("sda", "sata"))
	inv := f.withAssets(t)
	f.observe(t)
	if _, report := f.previewAndRun(t, WipeKind, wipeParameters(m)); report.State != changes.Succeeded {
		t.Fatalf("wiping: %+v", report.Steps)
	}
	if wiped, _ := f.machines.Machine(t.Context(), m.ID); !wiped.GoneAt.IsZero() {
		t.Fatal("a machine whose asset is in use left")
	}
	a := assetOf(t, inv, m.ID)
	a.State = "retired"
	if err := inv.EditAsset(t.Context(), f.grace, a.ID, a.AssetInput); err != nil {
		t.Fatal(err)
	}
	if gone, _ := f.machines.Machine(t.Context(), m.ID); gone.GoneAt.IsZero() {
		t.Error("the machine stays")
	}
	entries, err := history.List(t.Context(), f.db.Core, history.Filter{Thing: history.Thing{Kind: history.MachineThing, ID: m.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if e := entries[0]; e.Kind != history.MachineGone || e.PersonID != f.grace || !strings.HasSuffix(e.Summary, "with its asset MX2041 retired") {
		t.Errorf("the last entry: %+v", e)
	}

	// A machine with a system stays, whatever its asset's state.
	g := interfaceFixture(t)
	ginv := g.withAssets(t)
	built := g.connectInterface(t, newInterface(t, newHandle(), "D71SN34"))
	for _, sql := range []string{
		`INSERT INTO live.machine_access (machine_id, username, private_key, host_key) VALUES ($1, 'lanvoy', '\x00', 'ssh-ed25519 AAAA')`,
		"UPDATE live.machines SET wiped_at = now() WHERE id = $1",
	} {
		if _, err := g.db.Superuser.Exec(t.Context(), sql, built.ID); err != nil {
			t.Fatal(err)
		}
	}
	b := assetOf(t, ginv, built.ID)
	b.State = "retired"
	if err := ginv.EditAsset(t.Context(), g.grace, b.ID, b.AssetInput); err != nil {
		t.Fatal(err)
	}
	if kept, _ := g.machines.Machine(t.Context(), built.ID); !kept.GoneAt.IsZero() {
		t.Error("a machine with a system left")
	}
}

func TestASystemAnsweringWithAnotherSystemUUIDTakesItAndItsSerialNumberOnceConfirmed(t *testing.T) {
	f := newFixture(t)
	inv := f.withAssets(t)
	f.lab1.facts.Virtualization, f.lab1.facts.SerialNumber = "none", "S41907"
	if report := f.connect(t, f.debianKey()); report.State != changes.Succeeded {
		t.Fatalf("connecting lab-1: %+v", report.Steps)
	}
	m := f.machineAt(t, f.lab1.address)
	a := assetOf(t, inv, m.ID)
	before := m.SystemUUID

	// The same disks in a new motherboard: its host key and Lanvoy's key
	// still work, with another system UUID and serial number.
	after := newHandle()
	f.lab1.mu.Lock()
	f.lab1.facts.SystemUUID, f.lab1.facts.SerialNumber = after, "To Be Filled By O.E.M."
	f.lab1.mu.Unlock()
	f.observe(t)
	m = f.machineAt(t, f.lab1.address)
	if m.Answered == nil || *m.Answered != (AnsweredIdentity{UUID: after, SerialNumber: "To Be Filled By O.E.M.", Through: "its system"}) ||
		!strings.Contains(m.ReadError, "another machine answers at") {
		t.Fatalf("answered %+v, read error %q", m.Answered, m.ReadError)
	}
	if err := f.machines.ConfirmIdentity(t.Context(), f.grace, m.ID, after); err != nil {
		t.Fatal(err)
	}
	f.observe(t)
	m = f.machineAt(t, f.lab1.address)
	// A placeholder is no serial number.
	if m.SystemUUID != after || m.SerialNumber != "" || m.Answered != nil || m.ReadError != "" {
		t.Errorf("the machine confirmed: %s, %q, answered %+v, %q", m.SystemUUID, m.SerialNumber, m.Answered, m.ReadError)
	}
	// The asset keeps its entered serial number.
	if kept := assetOf(t, inv, m.ID); kept.ID != a.ID || kept.SerialNumber != "S41907" {
		t.Errorf("the asset: %+v", kept)
	}
	if n := f.count(t, "SELECT count(*) FROM history.identity_changes WHERE before_uuid = $1 AND after_uuid = $2 AND before_serial = 'S41907' AND after_serial = ''",
		before, after); n != 1 {
		t.Errorf("%d identity changes recorded", n)
	}
}

// TestTheHardwareReadRunsOnThisComputer runs readHardwareShell as a machine
// does, here, where the tests run: it ends, and tells the memory.
func TestTheHardwareReadRunsOnThisComputer(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "sh", "-c", readHardwareShell).Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	parts, values := map[string][]string{}, map[string]string{}
	for line := range strings.Lines(string(out)) {
		key, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
		if hardwareLines[key] {
			parts[key] = append(parts[key], value)
		} else {
			values[key] = value
		}
	}
	hw := parseHardware(parts, values["memory_bytes"])
	t.Logf("this computer runs on %q: %+v", values["virtualization"], *hw)
	if values["hardware_read"] != "yes" || hw.MemoryGiB <= 0 {
		t.Errorf("the read: %s", out)
	}
}
