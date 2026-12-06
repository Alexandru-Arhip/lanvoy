package machines

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// now returns a copy of a pretend machine's settings.
func (p *pretendMachine) now() Settings {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.settings
}

// setTo changes a pretend machine's settings, as a person at it would.
func (p *pretendMachine) setTo(change func(*pretendMachine)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change(p)
}

func (f *fixture) undo(t *testing.T, change int64) changes.Report {
	t.Helper()
	p, err := f.engine.Undo(t.Context(), change, f.grace)
	if err != nil {
		t.Fatalf("preview the undo: %v", err)
	}
	if len(p.ApprovalReasons) > 0 {
		if err := f.engine.Approve(t.Context(), p.ChangeID, f.grace, "123456", "the undo"); err != nil {
			t.Fatalf("approve the undo: %v", err)
		}
	}
	report, err := f.engine.Start(t.Context(), p.ChangeID, f.grace)
	if err != nil || report.State != changes.Succeeded {
		t.Fatalf("undo: %s, %v %+v", report.State, err, report.Steps)
	}
	return report
}

func TestRenamingAMachineIsReadBackAndUndone(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	lab1, _ := f.adopted(t)
	params, err := f.machines.RenameParametersFor(t.Context(), lab1.ID, " web-1 ")
	if err != nil || params.From != "lab-1" || params.To != "web-1" {
		t.Fatalf("the parameters: %+v, %v", params, err)
	}
	p, err := f.engine.Preview(t.Context(), f.grace, RenameKind, params)
	if err != nil || len(p.ApprovalReasons) != 0 || p.Steps[0].Name != "Rename lab-1 to web-1" {
		t.Fatalf("the preview: %+v, %q, %v", p.Steps, p.ApprovalReasons, err)
	}
	if report, err := f.engine.Start(t.Context(), p.ChangeID, f.grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("rename: %s, %v %+v", report.State, err, report.Steps)
	}
	if m := f.machine(t, lab1.ID); m.HostName != "web-1" {
		t.Errorf("the machine is %s", m.HostName)
	}
	f.observeOnce(t)
	if got := f.outsideChanges(t, lab1.ID); len(got) != 0 {
		t.Errorf("Lanvoy's own work shows as outside changes: %q", got)
	}
	f.undo(t, p.ChangeID)
	if m := f.machine(t, lab1.ID); m.HostName != "lab-1" {
		t.Errorf("after the undo the machine is %s", m.HostName)
	}

	for _, name := range []string{"Web_1", "web-1.example.org", "lab-1", ""} {
		if _, err := f.engine.Preview(t.Context(), f.grace, RenameKind, RenameParameters{Machine: lab1.ID, From: "lab-1", To: name}); err == nil {
			t.Errorf("the name %q is taken", name)
		}
	}
}

func TestAProxmoxHostIsNotRenamed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.lab1.setTo(func(p *pretendMachine) { p.facts.Products = []Product{{Name: "Proxmox VE", Version: "9.1.1"}} })
	lab1, _ := f.adopted(t)
	_, err := f.engine.Preview(t.Context(), f.grace, RenameKind, RenameParameters{Machine: lab1.ID, From: "lab-1", To: "pve-1"})
	if err == nil || !strings.Contains(err.Error(), "runs Proxmox") {
		t.Errorf("renaming a Proxmox host: %v", err)
	}
}

func TestTimeServersAreSetOnTheChosenMachinesAndUndone(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.lab2.setTo(func(p *pretendMachine) { p.settings.TimeDaemon = "chrony" })
	lab1, lab2 := f.bothAdopted(t)
	params, err := f.machines.TimeServersParametersFor(t.Context(), []int64{lab1.ID, lab2.ID}, []string{"192.168.150.1", " Time.Example.org ", ""})
	if err != nil || !slices.Equal(params.Servers[0].Servers, []string{"192.168.150.1", "time.example.org"}) || len(params.Before[1].Servers) != 0 {
		t.Fatalf("the parameters: %+v, %v", params, err)
	}
	p, err := f.engine.Preview(t.Context(), f.grace, TimeServersKind, params)
	if err != nil || len(p.ApprovalReasons) != 0 || p.Steps[1].Name != "Set the time servers of lab-2 to 192.168.150.1, time.example.org" {
		t.Fatalf("the preview: %+v, %q, %v", p.Steps, p.ApprovalReasons, err)
	}
	if report, err := f.engine.Start(t.Context(), p.ChangeID, f.grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("set: %s, %v %+v", report.State, err, report.Steps)
	}
	for _, m := range []Machine{lab1, lab2} {
		if got := f.machine(t, m.ID).Settings; got == nil || !slices.Equal(got.TimeServers, []string{"192.168.150.1", "time.example.org"}) {
			t.Errorf("%s records the time servers %+v", m.HostName, got)
		}
	}
	f.observeOnce(t)
	if got := f.outsideChanges(t, lab1.ID); len(got) != 0 {
		t.Errorf("Lanvoy's own work shows as outside changes: %q", got)
	}
	undo := f.undo(t, p.ChangeID)
	if settings := f.lab1.now(); undo.Steps[0].Name != "Give lab-1 back the distribution's time servers" || len(settings.LanvoyTimeServers) != 0 {
		t.Errorf("the undo: %q, leaving %q", undo.Steps[0].Name, settings.LanvoyTimeServers)
	}

	for _, servers := range [][]string{{"a b"}, {"ntp1", "ntp1"}, {"1", "2", "3", "4", "5", "6", "7", "8", "9"}} {
		if _, err := CheckTimeServers(servers); err == nil {
			t.Errorf("the servers %q are taken", servers)
		}
	}
	f.lab1.setTo(func(p *pretendMachine) { p.settings.TimeDaemon = "none" })
	if _, err := f.engine.Preview(t.Context(), f.grace, TimeServersKind, TimeServersParameters{
		Servers: []MachineServers{{Machine: lab1.ID, Servers: []string{"ntp1"}}}, Before: []MachineServers{{Machine: lab1.ID, Servers: []string{}}},
	}); err == nil || !strings.Contains(err.Error(), "neither chrony nor systemd-timesyncd") {
		t.Errorf("a machine without a time daemon: %v", err)
	}
}

func TestTheConsoleGoesToSerialAndLanvoysPartComesOff(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.lab1.setTo(func(p *pretendMachine) {
		p.imageConsole = false
		p.settings.Console = Console{Boot: "grub"}
	})
	lab1, _ := f.adopted(t)
	p, err := f.engine.Preview(t.Context(), f.grace, ConsoleKind, ConsoleParameters{Machines: []int64{lab1.ID}, On: true})
	if err != nil || len(p.ApprovalReasons) != 0 || !strings.HasPrefix(p.Steps[0].Name, "Send the console of lab-1 to serial") {
		t.Fatalf("the preview: %+v, %q, %v", p.Steps, p.ApprovalReasons, err)
	}
	if report, err := f.engine.Start(t.Context(), p.ChangeID, f.grace); err != nil || report.State != changes.Succeeded {
		t.Fatalf("console on: %s, %v %+v", report.State, err, report.Steps)
	}
	if got := f.machine(t, lab1.ID).Settings.Console; got.text() != "on from the next restart, by Lanvoy" {
		t.Errorf("the console reads %q", got.text())
	}
	f.observeOnce(t)
	if got := f.outsideChanges(t, lab1.ID); len(got) != 0 {
		t.Errorf("Lanvoy's own work shows as outside changes: %q", got)
	}
	f.undo(t, p.ChangeID)
	if settings := f.lab1.now(); settings.Console.Lanvoy || settings.Console.Next {
		t.Errorf("after the undo the console is %+v", settings.Console)
	}

	// On a machine whose own settings send it there, taking Lanvoy's part
	// off leaves it on.
	f.lab1.setTo(func(p *pretendMachine) {
		p.imageConsole, p.settings.Console = true, Console{Boot: "grub", Next: true, Now: true, Getty: true}
	})
	f.run(t, ConsoleKind, ConsoleParameters{Machines: []int64{lab1.ID}, On: false})
	if settings := f.lab1.now(); !settings.Console.On() {
		t.Error("taking Lanvoy's part off turned off the machine's own console")
	}

	// A machine booting through proxmox-boot-tool, as Proxmox on ZFS does
	// with systemd-boot, takes it too.
	f.lab1.setTo(func(p *pretendMachine) {
		p.imageConsole, p.settings.Console = false, Console{Boot: "proxmox-boot-tool"}
	})
	if report := f.run(t, ConsoleKind, ConsoleParameters{Machines: []int64{lab1.ID}, On: true}); report.State != changes.Succeeded {
		t.Fatalf("console on through proxmox-boot-tool: %s %+v", report.State, report.Steps)
	}
	if got := f.lab1.now().Console; !got.On() || !got.Lanvoy {
		t.Errorf("through proxmox-boot-tool the console is %+v", got)
	}
}

func TestSettingsChangedByHandAreOutsideChanges(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	m := f.connected(t)
	f.lab1.setTo(func(p *pretendMachine) {
		p.settings.TimeServers = []string{"ntp.example.org"}
		p.settings.Console.Next, p.settings.Console.Now = false, false
	})
	f.observeOnce(t)
	got := f.outsideChanges(t, m.ID)
	for _, want := range []string{"time servers: 0.debian.pool.ntp.org → ntp.example.org", "console: on → off"} {
		if !slices.Contains(got, want) {
			t.Errorf("the outside changes are %q, want %q among them", got, want)
		}
	}
}

func TestTheConsoleScriptsChangeOnlyLanvoysPartOfTheKernelsCommandLine(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	for _, dir := range []string{bin, filepath.Join(root, "etc", "kernel")} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	calls := filepath.Join(root, "calls")
	for _, tool := range []string{"proxmox-boot-tool", "update-grub", "systemctl"} {
		stub := "#!/bin/sh\necho \"" + tool + " $*\" >>" + calls + "\n"
		if err := os.WriteFile(filepath.Join(bin, tool), []byte(stub), 0o755); err != nil { //nolint:gosec // A test's stub runs.
			t.Fatal(err)
		}
	}
	file := func(name string) string { return filepath.Join(root, "etc", name) }
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(file(name), []byte(text), 0o644); err != nil { //nolint:gosec // A test's file.
			t.Fatal(err)
		}
	}
	read := func(name string) string {
		data, _ := os.ReadFile(file(name))
		return string(data)
	}
	run := func(script string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "sh", "-c", strings.ReplaceAll(script, "/etc/", root+"/etc/"))
		cmd.Env = append(os.Environ(), "PATH="+bin+":/usr/bin:/bin")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	write("kernel/proxmox-boot-uuids", "1234-ABCD\n")
	const own = "root=ZFS=rpool/ROOT/pve-1 boot=zfs\n"
	write("kernel/cmdline", own)

	run(consoleOnScript)
	run(consoleOnScript)
	if got := read("kernel/cmdline"); got != "root=ZFS=rpool/ROOT/pve-1 boot=zfs console=tty0 console=ttyS0,115200\n" {
		t.Errorf("the command line on: %q", got)
	}
	if read("kernel/lanvoy-console") == "" || !strings.Contains(read("default/grub.d/90-lanvoy-console.cfg"), "console=ttyS0,115200") {
		t.Error("what Lanvoy added is not noted, or GRUB's setting is missing")
	}
	run(consoleOffScript)
	if got := read("kernel/cmdline"); got != own {
		t.Errorf("the command line off: %q", got)
	}
	if read("kernel/lanvoy-console") != "" || read("default/grub.d/90-lanvoy-console.cfg") != "" {
		t.Error("Lanvoy's part stays")
	}
	if got, _ := os.ReadFile(calls); strings.Count(string(got), "proxmox-boot-tool refresh") != 3 {
		t.Errorf("the boot partitions were refreshed as %q", got)
	}

	// A console the machine's own command line sends to serial stays.
	const serial = "root=ZFS=rpool/ROOT/pve-1 boot=zfs console=ttyS0,57600\n"
	write("kernel/cmdline", serial)
	run(consoleOnScript)
	run(consoleOffScript)
	if got := read("kernel/cmdline"); got != serial {
		t.Errorf("the machine's own console: %q", got)
	}
}
