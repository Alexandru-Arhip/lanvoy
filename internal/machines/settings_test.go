package machines

import (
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
	f.lab1.setTo(func(p *pretendMachine) { p.settings.Console.Boot = "proxmox-boot-tool" })
	if _, err := f.engine.Preview(t.Context(), f.grace, ConsoleKind, ConsoleParameters{Machines: []int64{lab1.ID}, On: true}); err == nil || !strings.Contains(err.Error(), "GRUB alone") {
		t.Errorf("a machine booting through proxmox-boot-tool: %v", err)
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
