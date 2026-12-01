//go:build lab

package machines

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/inventory"
	"github.com/Alexandru-Arhip/lanvoy/internal/ipmi"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/redfish"
)

// The lab's management interfaces, which lab.sh starts: sushy-tools, at port
// 80 followed by the last number of the machine's address.
const (
	labMetalInterface = "192.168.150.1:8016"
	labOneInterface   = "192.168.150.1:8011"
)

// labInterfaceCredentials returns the account lab.sh gives every lab
// interface.
func labInterfaceCredentials(t *testing.T) Credentials {
	t.Helper()
	password, err := os.ReadFile(filepath.Join("..", "..", ".dev", "lab_bmc_password"))
	if err != nil {
		t.Fatalf("read the lab interfaces' password; run make lab-up first: %v", err)
	}
	return Credentials{Username: "admin", Password: strings.TrimSpace(string(password))}
}

// domain returns what libvirt says of a lab machine: its state or its UUID.
func domain(t *testing.T, command, name string) string {
	t.Helper()
	out, err := exec.CommandContext(context.WithoutCancel(t.Context()), "virsh", "--connect", "qemu:///system", command, name).CombinedOutput()
	if err != nil {
		t.Fatalf("virsh %s %s: %v: %s", command, name, err, out)
	}
	return strings.TrimSpace(string(out))
}

// labConnectInterface connects a lab interface with the lab's account.
func labConnectInterface(t *testing.T, svc *Service, engine *changes.Engine, grace int64, address string) changes.Preview {
	t.Helper()
	handle, err := svc.GiveCredentials(t.Context(), labInterfaceCredentials(t))
	if err != nil {
		t.Fatalf("give credentials: %v", err)
	}
	var p changes.Preview
	labRun(t, engine, grace, func() (changes.Preview, error) {
		p, err = engine.Preview(t.Context(), grace, ConnectInterfaceKind, ConnectInterfaceParameters{Address: address, Credentials: handle})
		for _, s := range p.Steps {
			t.Logf("preview: %d. %s", s.Position, s.Name)
		}
		return p, err
	})
	return p
}

func TestLabTheBlankMachineThroughItsInterface(t *testing.T) {
	svc, engine, grace, _ := labFixture(t)
	ctx := t.Context()
	uuid := domain(t, "domuuid", "lanvoy-lab-metal")
	if state := domain(t, "domstate", "lanvoy-lab-metal"); state != "shut off" {
		t.Fatalf("lab-metal is %s; make lab-up leaves it shut off", state)
	}
	t.Cleanup(func() {
		if domain(t, "domstate", "lanvoy-lab-metal") != "shut off" {
			virsh(t, "destroy", "lanvoy-lab-metal")
		}
	})

	// An engineer entered lab-metal's asset before it was connected, with
	// its serial number, and another maker and model than it reads.
	serial := strings.ToUpper(strings.ReplaceAll(uuid, "-", ""))
	inv := svc.assets.(*inventory.Service)
	entered, err := inv.AddAsset(ctx, grace, inventory.AssetInput{Name: "Metal box", Kind: "server", Tag: "IT-0716",
		Maker: "Dell Inc.", Model: "PowerEdge R650", SerialNumber: strings.ToLower(serial)})
	if err != nil {
		t.Fatal(err)
	}

	labConnectInterface(t, svc, engine, grace, labMetalInterface)
	mi, err := svc.interfaceAt(ctx, labMetalInterface, Redfish)
	if err != nil || mi == nil {
		t.Fatalf("the interface: %v", err)
	}
	m, err := svc.Machine(ctx, mi.MachineID)
	if err != nil {
		t.Fatal(err)
	}
	// sushy-tools gives its own name as the maker, and no model.
	a := labAsset(t, svc, m.ID)
	flag := labFlag(t, svc, fmt.Sprintf("asset disagreement:%d", entered))
	t.Logf("lab-metal: maker %q, model %q; its asset %d, flagged %q", m.Maker, m.Model, a.ID, flag)
	if a.ID != entered || !m.Physical() || flag != "The asset Metal box (IT-0716) disagrees with "+serial+", which reads maker Sushy Emulator, not Dell Inc." {
		t.Errorf("lab-metal's asset: %+v, flagged %q", a, flag)
	}
	if m.SystemUUID != uuid || m.HostName != serial || m.OSReached || m.State != Observed {
		t.Fatalf("lab-metal: %+v", m)
	}
	var kept int
	if err := svc.db.QueryRow(ctx, "SELECT count(*) FROM engine.given_credentials").Scan(&kept); err != nil || kept != 0 {
		t.Errorf("given credentials kept: %d, %v", kept, err)
	}
	// Lanvoy signs in with its own account; the given one still works, and
	// Lanvoy holds it no more.
	lanvoy, err := svc.dialInterface(ctx, mi)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := lanvoy.SignsIn(ctx); !ok || err != nil {
		t.Fatalf("Lanvoy's own account: %v, %v", ok, err)
	}
	lanvoy.Close()
	given := labInterfaceCredentials(t)
	admin := redfish.New(labMetalInterface, given.Username, given.Password, mi.Certificate)
	if ok, _ := admin.SignsIn(ctx, mi.SystemPath); !ok {
		t.Error("the given account no longer signs in")
	}
	admin.Close()

	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatal(err)
	}
	svc.pendingWork.Wait()
	m, _ = svc.Machine(ctx, m.ID)
	hw := m.Management.Hardware
	if m.Management.State.Power != management.PowerOff || hw == nil {
		t.Fatalf("read: %+v", m.Management)
	}
	if m.Maker != "Sushy Emulator" {
		t.Errorf("the maker read: %q", m.Maker)
	}
	t.Logf("hardware: %+v", *hw)
	// sushy-tools gives the cores as a string, as some interfaces do.
	if len(hw.Processors) != 2 || hw.Processors[0].Cores != 1 || hw.MemoryGiB != 4 || len(hw.Disks) != 1 || hw.Disks[0].CapacityBytes != 20<<30 ||
		len(hw.NetworkCards) != 1 || hw.NetworkCards[0].MAC != "52:54:00:4c:41:06" || hw.UUID != uuid || hw.SerialNumber != serial {
		t.Errorf("lab-metal's hardware: %+v", *hw)
	}
	if !slices.Contains(hw.Firmware, management.Firmware{Name: "BIOS", Version: "1.0.0"}) {
		t.Errorf("firmware: %+v", hw.Firmware)
	}

	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, PowerOnKind, PowerParameters{Machines: []int64{m.ID}})
	})
	if state := domain(t, "domstate", "lanvoy-lab-metal"); state != "running" {
		t.Fatalf("after powering on, lab-metal is %s", state)
	}
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, ForceOffKind, PowerParameters{Machines: []int64{m.ID}})
	})
	if state := domain(t, "domstate", "lanvoy-lab-metal"); state != "shut off" {
		t.Fatalf("after forcing off, lab-metal is %s", state)
	}
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if changes := labOutsideChanges(t, svc, m.ID); len(changes) != 0 {
		t.Errorf("Lanvoy's own power changes recorded as outside changes: %q", changes)
	}

	// Someone powers it on outside Lanvoy.
	virsh(t, "start", "lanvoy-lab-metal")
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := labOutsideChanges(t, svc, m.ID); !slices.Equal(got, []string{"power: off -> on"}) {
		t.Errorf("outside changes: %q", got)
	}
}

// labMetalIPMI is lab-metal's IPMI interface, ipmi_sim, which lab.sh starts
// at UDP port 62 followed by the last number of the machine's address.
const labMetalIPMI = "192.168.150.1:6216"

// labIPMISensor sets the value a sensor of lab-metal's IPMI interface reads
// next; ipmi_sim reads its file every second.
func labIPMISensor(t *testing.T, name, value string) {
	t.Helper()
	path := filepath.Join("..", "..", ".dev", "ipmi", "lab-metal", "sensors", name)
	if err := os.WriteFile(path, []byte(value+"\n"), 0o644); err != nil { //nolint:gosec // ipmi_sim reads it in its container.
		t.Fatalf("set the sensor %s; run make lab-up first: %v", name, err)
	}
	time.Sleep(2 * time.Second)
}

func TestLabTheBlankMachineOverIPMI(t *testing.T) {
	svc, engine, grace, _ := labFixture(t)
	marks := flags.New(svc.db)
	svc.UseFlags(marks)
	ctx := t.Context()
	uuid := domain(t, "domuuid", "lanvoy-lab-metal")
	if state := domain(t, "domstate", "lanvoy-lab-metal"); state != "shut off" {
		t.Fatalf("lab-metal is %s; make lab-up leaves it shut off", state)
	}
	t.Cleanup(func() {
		labIPMISensor(t, "cpu-temp", "45")
		if domain(t, "domstate", "lanvoy-lab-metal") != "shut off" {
			virsh(t, "destroy", "lanvoy-lab-metal")
		}
	})

	handle, err := svc.GiveCredentials(ctx, labInterfaceCredentials(t))
	if err != nil {
		t.Fatal(err)
	}
	labRun(t, engine, grace, func() (changes.Preview, error) {
		p, err := engine.Preview(ctx, grace, ConnectInterfaceKind, ConnectInterfaceParameters{Protocol: IPMI, Address: labMetalIPMI, Credentials: handle})
		for _, s := range p.Steps {
			t.Logf("preview: %d. %s", s.Position, s.Name)
		}
		return p, err
	})
	mi, err := svc.interfaceAt(ctx, labMetalIPMI, IPMI)
	if err != nil || mi == nil {
		t.Fatalf("the interface: %v", err)
	}
	m, err := svc.Machine(ctx, mi.MachineID)
	if err != nil {
		t.Fatal(err)
	}
	// ipmi_sim speaks cipher suite 3, not 17.
	serial := strings.ToUpper(strings.ReplaceAll(uuid, "-", ""))
	if m.SystemUUID != uuid || m.HostName != serial || m.OSReached || m.State != Observed || mi.CipherSuite != 3 {
		t.Fatalf("lab-metal: %+v, interface %+v", m, mi)
	}
	var kept int
	if err := svc.db.QueryRow(ctx, "SELECT count(*) FROM engine.given_credentials").Scan(&kept); err != nil || kept != 0 {
		t.Errorf("given credentials kept: %d, %v", kept, err)
	}
	lanvoy, err := svc.dialInterface(ctx, mi)
	if err != nil {
		t.Fatalf("Lanvoy's own account: %v", err)
	}
	lanvoy.Close()
	given := labInterfaceCredentials(t)
	admin, err := ipmi.Dial(ctx, labMetalIPMI, given.Username, given.Password)
	if err != nil {
		t.Fatalf("the given account no longer signs in: %v", err)
	}
	admin.Close()

	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatal(err)
	}
	svc.pendingWork.Wait()
	m, _ = svc.Machine(ctx, m.ID)
	hw := m.Management.Hardware
	if m.Management.State.Power != management.PowerOff || m.Management.State.Health != management.OK || hw == nil {
		t.Fatalf("read: %+v", m.Management)
	}
	t.Logf("hardware: %+v", *hw)
	sensors := map[string]string{}
	for _, s := range hw.Sensors {
		sensors[s.Name] = s.Reading
	}
	if hw.UUID != uuid || hw.SerialNumber != serial || hw.Manufacturer != "OpenIPMI" || hw.Model != "ipmi_sim" ||
		len(hw.Firmware) != 1 || hw.Firmware[0].Name != "Management interface" ||
		sensors["CPU Temp"] != "45 °C" || sensors["FAN1"] != "6000 RPM" || sensors["PSU1"] != "present" {
		t.Errorf("lab-metal over IPMI: %+v", *hw)
	}

	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, PowerOnKind, PowerParameters{Machines: []int64{m.ID}})
	})
	if state := domain(t, "domstate", "lanvoy-lab-metal"); state != "running" {
		t.Fatalf("after powering on, lab-metal is %s", state)
	}

	// The processor overheats, as far as ipmi_sim says.
	labIPMISensor(t, "cpu-temp", "95")
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatal(err)
	}
	flag := func() (flags.Level, string) {
		list, err := marks.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range list {
			if f.Subject == hardwareFlag(m.ID) {
				return f.Level, f.Message
			}
		}
		return "", ""
	}
	if level, message := flag(); level != flags.ActNow || !strings.Contains(message, "temperature CPU Temp (critical)") {
		t.Errorf("flag: %s %q", level, message)
	}
	labIPMISensor(t, "cpu-temp", "45")
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if level, _ := flag(); level != "" {
		t.Errorf("the flag stays once the temperature is back: %s", level)
	}

	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, ForceOffKind, PowerParameters{Machines: []int64{m.ID}})
	})
	if state := domain(t, "domstate", "lanvoy-lab-metal"); state != "shut off" {
		t.Fatalf("after forcing off, lab-metal is %s", state)
	}
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := labOutsideChanges(t, svc, m.ID); len(got) != 0 {
		t.Errorf("Lanvoy's own power changes recorded as outside changes: %q", got)
	}
}

// labReadUntil reads a console until what it read holds want, within
// timeout, and returns what it read.
func labReadUntil(t *testing.T, r io.Reader, want string, timeout time.Duration) string {
	t.Helper()
	var mu sync.Mutex
	var got strings.Builder
	var failed error
	found := make(chan struct{})
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := r.Read(buf)
			mu.Lock()
			got.Write(buf[:n])
			seen := strings.Contains(got.String(), want)
			mu.Unlock()
			if seen {
				close(found)
				return
			}
			if err != nil {
				mu.Lock()
				failed = err
				mu.Unlock()
				return
			}
		}
	}()
	select {
	case <-found:
	case <-time.After(timeout):
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("the console never showed %q; it showed %q, and ended with %v", want, got.String(), failed)
	}
	mu.Lock()
	defer mu.Unlock()
	return got.String()
}

func TestLabTheBlankMachinesConsole(t *testing.T) {
	svc, engine, grace, _ := labFixture(t)
	ctx := t.Context()
	if state := domain(t, "domstate", "lanvoy-lab-metal"); state != "shut off" {
		t.Fatalf("lab-metal is %s; make lab-up leaves it shut off", state)
	}
	t.Cleanup(func() {
		if domain(t, "domstate", "lanvoy-lab-metal") != "shut off" {
			virsh(t, "destroy", "lanvoy-lab-metal")
		}
	})
	handle, err := svc.GiveCredentials(ctx, labInterfaceCredentials(t))
	if err != nil {
		t.Fatal(err)
	}
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, ConnectInterfaceKind, ConnectInterfaceParameters{Protocol: IPMI, Address: labMetalIPMI, Credentials: handle})
	})
	mi, err := svc.interfaceAt(ctx, labMetalIPMI, IPMI)
	if err != nil || mi == nil {
		t.Fatalf("the interface: %v", err)
	}
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatal(err)
	}
	svc.pendingWork.Wait()
	m, _ := svc.Machine(ctx, mi.MachineID)
	if c := m.Management.Console; c == nil || c.Address != labMetalIPMI || c.Note != "" {
		t.Fatalf("console: %+v", c)
	}

	console, err := svc.OpenConsole(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = console.Close() }()
	// Someone else cannot open it meanwhile.
	given := labInterfaceCredentials(t)
	other, err := ipmi.Dial(ctx, labMetalIPMI, given.Username, given.Password)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.OpenConsole(ctx); !errors.Is(err, ipmi.ErrConsoleHeld) {
		t.Errorf("a second console: %v", err)
	}
	other.Close()

	// lab-metal starts: its firmware, then the UEFI shell, since its disk is
	// empty.
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, PowerOnKind, PowerParameters{Machines: []int64{m.ID}})
	})
	// The firmware waits 15 seconds, while ipmi_sim attaches to the serial
	// port, then starts: its boot manager finds the disk empty.
	shown := labReadUntil(t, console, "Shell> ", 2*time.Minute)
	t.Logf("the console showed: %q", shown[max(0, len(shown)-400):])
	if !strings.Contains(shown, "BdsDxe: starting Boot0002 \"EFI Internal Shell\"") {
		t.Errorf("the firmware's start: %q", shown)
	}
	// ipmi_sim drops the first packet typed; an empty line goes first.
	if _, err := console.Write([]byte("\r")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	if _, err := console.Write([]byte("ver\r")); err != nil {
		t.Fatal(err)
	}
	reply := labReadUntil(t, console, "EDK II", 30*time.Second)
	t.Logf("ver answered: %q", reply)

	_ = console.Close()
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, ForceOffKind, PowerParameters{Machines: []int64{m.ID}})
	})
}

// labOutsideChanges lists the outside changes on a machine, as "fact:
// before -> after".
func labOutsideChanges(t *testing.T, svc *Service, id int64) []string {
	t.Helper()
	rows, err := svc.db.Query(t.Context(),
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

func TestLabAnInterfaceJoinsTheMachineManagedOverSSH(t *testing.T) {
	svc, engine, grace, m := labConnectWithEngine(t)
	ctx := t.Context()
	t.Cleanup(func() {
		// Whatever happened, lab-1 answers for the tests after this one.
		if domain(t, "domstate", "lanvoy-lab-1") != "running" {
			virsh(t, "start", "lanvoy-lab-1")
		}
		deadline := time.Now().Add(5 * time.Minute)
		for time.Now().Before(deadline) {
			if _, err := svc.readNow(context.WithoutCancel(ctx), m); err == nil {
				return
			}
			time.Sleep(3 * time.Second)
		}
		t.Error("lab-1 did not answer again")
	})

	emergency, _ := newSSHKey(t)
	keyLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(emergency.PublicKey()))) + " lab-emergency"
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, EmergencyKeysKind, EmergencyKeysParameters{Keys: []string{keyLine}})
	})
	labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, AdoptKind, MachineParameters{Machine: m.ID})
	})

	// Over SSH alone, lab-1 is a KVM guest, with no asset; its interface
	// makes it physical, and its asset holds the hardware the interface
	// reads.
	if a := labAsset(t, svc, m.ID); a.ID != 0 {
		t.Errorf("lab-1 over SSH has an asset: %+v", a)
	}
	p := labConnectInterface(t, svc, engine, grace, labOneInterface)
	if want := "as the interface of lab-1, which Lanvoy knows already: its system UUID, " + m.SystemUUID + ", matches"; !strings.Contains(p.Steps[0].Name, want) {
		t.Fatalf("record step: %s", p.Steps[0].Name)
	}
	joined, err := svc.Machine(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	var machines int
	if err := svc.db.QueryRow(ctx, "SELECT count(*) FROM live.machines").Scan(&machines); err != nil || machines != 1 || joined.Management == nil {
		t.Fatalf("not one machine: %d, %+v", machines, joined.Management)
	}
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatal(err)
	}
	svc.pendingWork.Wait()
	boot := joined.BootID
	joined, _ = svc.Machine(ctx, m.ID)
	// The interface tells the maker, not the system, which reads QEMU.
	if a := labAsset(t, svc, m.ID); a.ID == 0 || a.Name != "lab-1" || a.Kind != "server" || a.Maker != "Sushy Emulator" || joined.Maker != "Sushy Emulator" ||
		joined.Management.Hardware == nil || len(joined.Management.Hardware.Processors) == 0 {
		t.Errorf("lab-1's asset: %+v, hardware %+v", a, joined.Management.Hardware)
	}

	report := labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, ShutDownKind, PowerParameters{Machines: []int64{m.ID}})
	})
	if want := "Shut down lab-1 through its operating system, and wait until its management interface reports the power off"; report.Steps[0].Name != want {
		t.Errorf("shut down: %s", report.Steps[0].Name)
	}
	if state := domain(t, "domstate", "lanvoy-lab-1"); state != "shut off" {
		t.Fatalf("after shutting down, lab-1 is %s", state)
	}
	report = labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, PowerOnKind, PowerParameters{Machines: []int64{m.ID}})
	})
	if want := "Power on lab-1 through its management interface, and wait until its operating system answers"; report.Steps[0].Name != want {
		t.Errorf("power on: %s", report.Steps[0].Name)
	}
	report = labRun(t, engine, grace, func() (changes.Preview, error) {
		return engine.Preview(ctx, grace, RestartKind, RestartParameters{Machines: []int64{m.ID}})
	})
	if want := "Restart lab-1 and wait until it answers"; report.Steps[0].Name != want {
		t.Errorf("restart: %s", report.Steps[0].Name)
	}
	if err := svc.ObserveOnce(ctx); err != nil {
		t.Fatal(err)
	}
	after, _ := svc.Machine(ctx, m.ID)
	if after.BootID == boot || !after.Reachable || after.Management.State.Power != management.PowerOn {
		t.Errorf("after the restart: boot %s (was %s), reachable %v, power %s", after.BootID, boot, after.Reachable, after.Management.State.Power)
	}
	if got := labOutsideChanges(t, svc, m.ID); len(got) != 0 {
		t.Errorf("Lanvoy's own power changes recorded as outside changes: %q", got)
	}
	t.Logf("lab-1 started anew: boot %s", after.BootID)
}
