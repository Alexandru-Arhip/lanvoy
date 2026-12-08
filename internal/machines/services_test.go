package machines

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// pretendUnit is a systemd service on a pretend machine.
type pretendUnit struct {
	SystemService
	// with are the units that systemd restarts along with it.
	with []SystemService
	// journal is its log, oldest first; followers, the readings of it open.
	journal   []string
	followers []chan string
	// failRestart is what it logs when a restart fails; empty when it
	// works. crashes: restarted, it dies at once, and systemd starts it
	// again. cutsOff: restarted, the machine stops answering, as an SSH
	// daemon that does not come back.
	failRestart string
	crashes     bool
	cutsOff     bool
	restarts    int
}

// unit is a pretend service unit: a daemon of type kind in state, with the
// unit file state given.
func unit(name, kind, active, sub, unitFile string) *pretendUnit {
	return &pretendUnit{SystemService: SystemService{Unit: name, Description: "The " + strings.TrimSuffix(name, ".service") + " daemon",
		Type: kind, Active: active, Sub: sub, UnitFile: unitFile, Result: "success"}}
}

// withUnits gives the pretend machine its services, its system running.
func (p *pretendMachine) withUnits(units ...*pretendUnit) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.systemState = "running"
	p.units = map[string]*pretendUnit{}
	for _, u := range units {
		p.units[u.Unit] = u
	}
}

// changeUnit changes a pretend unit, as the machine itself would.
func (p *pretendMachine) changeUnit(name string, change func(u *pretendUnit)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change(p.units[name])
}

// logLine adds a line to a unit's log, and sends it to its readings. The
// caller holds p.mu.
func (u *pretendUnit) logLine(line string) {
	line = "2026-11-25T09:00:00+00:00 lab-1 " + strings.TrimSuffix(u.Unit, ".service") + "[42]: " + line
	u.journal = append(u.journal, line)
	for _, ch := range u.followers {
		ch <- line
	}
}

// log adds a line to a unit's log, as the unit itself would.
func (p *pretendMachine) log(name, line string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.units[name].logLine(line)
}

// servicesOutput prints the system's state and every unit, as
// readServicesShell does; nothing for a machine without units.
func (p *pretendMachine) servicesOutput() []byte {
	if p.units == nil {
		return nil
	}
	out := fmt.Appendf(nil, "service_state=%s\n", p.systemState)
	for _, name := range slices.Sorted(maps.Keys(p.units)) {
		u := p.units[name]
		condition := "yes"
		if u.Skipped {
			condition = "no"
		}
		ended := "no"
		if u.Ended {
			ended = "yes"
		}
		unwanted := "no"
		if u.Unwanted {
			unwanted = "yes"
		}
		out = fmt.Appendf(out, "service=%s|%s|%s|%s|%s|%s|%s|%s|%s|%s\n", u.Unit, u.Type, u.Active, u.Sub, u.UnitFile, condition, u.Result, ended, unwanted, u.Description)
	}
	return append(out, "services_read=yes\n"...)
}

// servicesRun answers the scripts of system services. The caller holds p.mu.
func (p *pretendMachine) servicesRun(privileged bool, script string, stdin []byte) ([]byte, bool, error) {
	input := strings.Split(strings.TrimRight(string(stdin), "\n"), "\n")
	switch script {
	case readServicesShell:
		return p.servicesOutput(), true, nil
	case restartsWithScript:
		u, ok := p.units[input[0]]
		if !ok {
			return nil, true, nil
		}
		var out []byte
		for _, w := range u.with {
			out = fmt.Appendf(out, "Id=%s Type=%s ActiveState=%s SubState=%s \n", w.Unit, w.Type, w.Active, w.Sub)
		}
		return out, true, nil
	case unitStateScript:
		u, ok := p.units[input[0]]
		if !ok {
			return []byte("ActiveState=inactive\nSubState=dead\nResult=success\nNRestarts=0\n"), true, nil
		}
		return fmt.Appendf(nil, "ActiveState=%s\nSubState=%s\nResult=%s\nNRestarts=%d\n", u.Active, u.Sub, u.Result, u.restarts), true, nil
	case asRoot(AccountName, unitLogScript):
		if !privileged {
			return nil, true, errors.New("exit status 1: sudo: a password is required")
		}
		u, ok := p.units[input[0]]
		n, _ := strconv.Atoi(input[len(input)-1])
		if !ok {
			return []byte("-- No entries --\n"), true, nil
		}
		var out []byte
		for _, line := range u.journal[max(0, len(u.journal)-n):] {
			out = fmt.Appendf(out, "%s\n", line)
		}
		return out, true, nil
	case asRoot(AccountName, restartScript):
		if !privileged {
			return nil, true, errors.New("exit status 1: sudo: a password is required")
		}
		u, ok := p.units[input[0]]
		if !ok {
			return nil, true, fmt.Errorf("exit status 5: Failed to restart %s: Unit %s not found.", input[0], input[0])
		}
		if u.failRestart != "" {
			u.Active, u.Sub, u.Result = "failed", "failed", "exit-code"
			u.logLine(u.failRestart)
			return nil, true, fmt.Errorf("exit status 1: Job for %s failed because the control process exited with error code.", u.Unit)
		}
		if u.Daemon() {
			u.Active, u.Sub = "active", "running"
		} else {
			u.Active, u.Sub = "inactive", "dead"
		}
		u.Result = "success"
		u.logLine("Started " + u.Description + ".")
		out := fmt.Appendf(nil, "%d\n", u.restarts)
		if u.crashes {
			u.restarts++
			u.logLine("Main process exited, code=killed, status=11/SEGV")
		}
		if u.cutsOff {
			p.answers = false
		}
		return out, true, nil
	}
	return nil, false, nil
}

// followPattern finds the unit and the number of lines in logsScript.
var followPattern = regexp.MustCompile(`journalctl -u '([^']+)' -n (\d+) -f`)

// follow follows a unit's log, as logsScript does: its latest lines, then
// each new one, until closed.
func (p *pretendMachine) follow(script string) (io.ReadCloser, error) {
	if m := containerFollowPattern.FindStringSubmatch(script); m != nil {
		return p.followContainer(m[1], m[2])
	}
	m := followPattern.FindStringSubmatch(script)
	if m == nil {
		return nil, fmt.Errorf("the pretend machine does not follow the script %q", script)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	u, ok := p.units[m[1]]
	if !ok {
		return nil, fmt.Errorf("the pretend machine has no unit %s", m[1])
	}
	n, _ := strconv.Atoi(m[2])
	ch := make(chan string, 1000)
	for _, line := range u.journal[max(0, len(u.journal)-n):] {
		ch <- line
	}
	u.followers = append(u.followers, ch)
	r, w := io.Pipe()
	go func() {
		for line := range ch {
			if _, err := w.Write([]byte(line + "\n")); err != nil {
				for range ch {
				}
				return
			}
		}
		_ = w.Close()
	}()
	return &pretendFollow{PipeReader: r, p: p, u: u, ch: ch}, nil
}

// pretendFollow is a reading of a pretend unit's log.
type pretendFollow struct {
	*io.PipeReader
	p    *pretendMachine
	u    *pretendUnit
	ch   chan string
	once sync.Once
}

func (f *pretendFollow) Close() error {
	f.once.Do(func() {
		f.p.mu.Lock()
		f.u.followers = slices.DeleteFunc(f.u.followers, func(c chan string) bool { return c == f.ch })
		close(f.ch)
		f.p.mu.Unlock()
		_ = f.PipeReader.Close()
	})
	return nil
}

// servicesRead parses a read of services kept in testdata.
func servicesRead(t *testing.T, name string) *SystemServices {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var state string
	var lines []string
	for line := range strings.Lines(string(data)) {
		key, value, _ := strings.Cut(strings.TrimRight(line, "\n"), "=")
		switch key {
		case "service_state":
			state = value
		case "service":
			lines = append(lines, value)
		}
	}
	return parseServices(state, lines)
}

func unitNames(s *SystemServices) []string {
	var names []string
	for _, u := range s.Units {
		names = append(names, u.Unit)
	}
	return names
}

func TestTheServicesReadKeepsDaemonsAndFailedUnits(t *testing.T) {
	t.Parallel()
	// Read on lab-1, a Debian 13 cloud image: its daemons, without the jobs
	// that ran once at boot.
	lab1 := servicesRead(t, "services-lab-1.txt")
	want := []string{"cloud-init-main.service", "dbus.service", "getty@tty1.service", "polkit.service", "serial-getty@ttyS0.service", "ssh.service",
		"systemd-journald.service", "systemd-logind.service", "systemd-networkd.service",
		"systemd-resolved.service", "systemd-timesyncd.service", "systemd-udevd.service", "unattended-upgrades.service"}
	if lab1.State != "running" || !slices.Equal(unitNames(lab1), want) {
		t.Errorf("lab-1's services: %s %q", lab1.State, unitNames(lab1))
	}
	if ssh, ok := lab1.Unit("ssh.service"); !ok || ssh.State() != ServiceRunning || ssh.AtBoot() != "yes" || !ssh.Restartable() ||
		ssh.Description != "OpenBSD Secure Shell server" {
		t.Errorf("ssh: %+v", ssh)
	}
	if dbus, _ := lab1.Unit("dbus.service"); dbus.AtBoot() != "when another unit needs it" {
		t.Errorf("dbus starts at boot: %s", dbus.AtBoot())
	}
	// A person's own service manager and its folder, which run while they
	// are signed in, are none of the machine's services, even once they
	// failed: removing an account kills its manager.
	sessions := parseServices("degraded", []string{
		"user@1003.service|notify-reload|failed|failed|static|yes|signal|no|no|User Manager for UID 1003",
		"user-runtime-dir@1003.service|oneshot|failed|failed|static|yes|exit-code|no|no|User Runtime Directory /run/user/1003",
		"user@1000.service|notify-reload|active|running|static|yes|success|no|no|User Manager for UID 1000",
		"user-sync@1003.service|simple|failed|failed|enabled|yes|signal|no|no|A daemon named like them",
	})
	if names := unitNames(sessions); !slices.Equal(names, []string{"user-sync@1003.service"}) {
		t.Errorf("with people's sessions, the services are %q", names)
	}
	// cloud-init's daemon starts at boot and ends on its own once the
	// machine is set up: no daemon stopped by hand.
	if ci, _ := lab1.Unit("cloud-init-main.service"); ci.State() != ServiceEnded || ci.needsAttention() || ci.stoppedThoughEnabled() {
		t.Errorf("cloud-init: %+v", ci)
	}

	// On lab-pve, a Proxmox VE member of a cluster of one in a virtual
	// machine: corosync and smartmontools are enabled, and skipped.
	pve := servicesRead(t, "services-lab-pve.txt")
	for _, name := range []string{"corosync.service", "smartmontools.service"} {
		if u, ok := pve.Unit(name); !ok || u.State() != ServiceSkipped || u.Restartable() || u.needsAttention() {
			t.Errorf("%s: %+v, shown %v", name, u, ok)
		}
	}
	for _, name := range []string{"pveproxy.service", "pvedaemon.service", "pve-cluster.service", "proxmox-backup-proxy.service"} {
		if u, ok := pve.Unit(name); !ok || u.State() != ServiceRunning {
			t.Errorf("%s: %+v, shown %v", name, u, ok)
		}
	}
	if u, _ := pve.Unit("netavark-dhcp-proxy.service"); u.State() != ServiceEnded {
		t.Errorf("netavark's proxy, which ends when idle: %+v", u)
	}
	// Enabled for firewalld, which Proxmox VE does not install: nothing
	// that runs pulls it in.
	if u, _ := pve.Unit("netavark-firewalld-reload.service"); u.State() != ServiceStopped || u.needsAttention() ||
		u.AtBoot() != "no: nothing that runs pulls it in" {
		t.Errorf("netavark's firewalld reload: %+v, starts at boot %q", u, u.AtBoot())
	}
	for _, u := range pve.Units {
		if !u.Daemon() {
			t.Errorf("a job that ran once and did not fail is shown: %s", u.Unit)
		}
	}

	// Those that need attention come first: a failed job, a daemon stopped
	// though it starts at boot, a failed daemon.
	mixed := parseServices("degraded", []string{
		"ssh.service|notify|active|running|enabled|yes|success|no|no|OpenBSD Secure Shell server",
		"cron.service|simple|inactive|dead|enabled|yes|success|no|no|Regular background program processing daemon",
		"exim4.service|forking|inactive|dead|disabled|yes|success|no|no|exim Mail Transport Agent",
		"systemd-networkd-wait-online.service|oneshot|failed|failed|enabled|yes|timeout|no|no|Wait for Network to be Configured",
		"apparmor.service|oneshot|active|exited|enabled|yes|success|no|no|Load AppArmor profiles",
		"chrony.service|notify|failed|failed|enabled|yes|exit-code|no|no|chrony, an NTP client/server",
		"bad name|notify|active|running|enabled|yes|success|no|no|Not a unit",
		"pvestatd.service|forking|activating|start|enabled|yes|success|no|no|PVE Status Daemon",
	})
	want = []string{"chrony.service", "cron.service", "systemd-networkd-wait-online.service", "pvestatd.service", "ssh.service"}
	if !slices.Equal(unitNames(mixed), want) {
		t.Errorf("the order: %q", unitNames(mixed))
	}
	states := map[string]string{"chrony.service": ServiceFailed, "cron.service": ServiceStopped, "pvestatd.service": ServiceStarting}
	for name, state := range states {
		if u, _ := mixed.Unit(name); u.State() != state {
			t.Errorf("%s is %s, want %s", name, u.State(), state)
		}
	}
	if job, _ := mixed.Unit("systemd-networkd-wait-online.service"); !job.Restartable() || job.Daemon() {
		t.Errorf("a failed job: %+v", job)
	}
}

func TestTheServicesScriptReadsWhatSystemdShows(t *testing.T) {
	t.Parallel()
	// The script itself, against stand-ins for systemctl, journalctl and
	// sudo that answer as systemd does.
	fake, err := filepath.Abs("testdata/fake-systemd")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "sh", "-c", readServicesShell)
	cmd.Env = append(os.Environ(), "PATH="+fake+":"+os.Getenv("PATH"))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the script: %v %s", err, out)
	}
	want := "service_state=running\n" +
		"service=apparmor.service|oneshot|active|exited|enabled|yes|success|no|no|Load AppArmor profiles\n" +
		// Ended on its own: its journal's last line says it deactivated.
		"service=cloud-init-main.service|notify|inactive|dead|enabled|yes|success|yes|no|Cloud-init: Single Process\n" +
		// Checked, and its conditions not met: skipped.
		"service=corosync.service|notify|inactive|dead|enabled|no|success|no|no|Corosync Cluster Engine\n" +
		// Enabled for a unit that does not run.
		"service=fw-reload.service|simple|inactive|dead|enabled|yes|success|no|yes|Reload with a firewall\n" +
		// Never started since boot, its conditions never checked: stopped.
		"service=never.service|simple|inactive|dead|enabled|yes|success|no|no|Never started since boot\n" +
		"service=ssh.service|notify|active|running|enabled|yes|success|no|no|OpenBSD Secure Shell server\n" +
		// Stopped by hand: systemd's last line says so.
		"service=stopped.service|simple|inactive|dead|enabled|yes|success|no|no|Stopped by hand\n" +
		"services_read=yes\n"
	if string(out) != want {
		t.Errorf("the script printed:\n%s\nwant:\n%s", out, want)
	}
}

func TestAUnitsNameTakesNoCommand(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, name := range []string{"ssh.service", "getty@tty1.service", `systemd-fsck@dev-disk-by\x2duuid-1.service`} {
		if _, err := f.machines.restartServiceAction(fmt.Appendf(nil, `{"machine": 1, "unit": %q}`, name)); err != nil {
			t.Errorf("the unit %s: %v", name, err)
		}
	}
	for _, name := range []string{"a'; reboot; '.service", "x $(reboot).service", "ssh.service; reboot"} {
		if _, err := f.machines.restartServiceAction(fmt.Appendf(nil, `{"machine": 1, "unit": %q}`, name)); err == nil {
			t.Errorf("the unit %q is taken", name)
		}
		if _, ok := parseService(name + "|notify|active|running|enabled|yes|success|no|no|A daemon"); ok {
			t.Errorf("a read of the unit %q is kept", name)
		}
	}
}

// servicesFixture is lab-1, adopted, with its services, flagged.
func servicesFixture(t *testing.T) (*fixture, Machine) {
	t.Helper()
	f := newFixture(t)
	f.machines.UseFlags(flags.New(f.db.Core))
	f.machines.serviceSettle = 10 * time.Millisecond
	f.lab1.withUnits(
		unit("ssh.service", "notify", "active", "running", "enabled"),
		&pretendUnit{SystemService: SystemService{Unit: "chrony.service", Description: "chrony, an NTP client/server",
			Type: "notify", Active: "failed", Sub: "failed", UnitFile: "enabled", Result: "exit-code"}},
		unit("cron.service", "simple", "inactive", "dead", "enabled"),
		&pretendUnit{SystemService: SystemService{Unit: "smartmontools.service", Description: "Self Monitoring and Reporting Technology (SMART) Daemon",
			Type: "notify", Active: "inactive", Sub: "dead", UnitFile: "enabled", Skipped: true, Result: "success"}},
		&pretendUnit{SystemService: SystemService{Unit: "systemd-networkd-wait-online.service", Description: "Wait for Network to be Configured",
			Type: "oneshot", Active: "failed", Sub: "failed", UnitFile: "enabled", Result: "timeout"}},
		unit("exim4.service", "forking", "inactive", "dead", "disabled"),
		unit("apparmor.service", "oneshot", "active", "exited", "enabled"),
	)
	lab1, _ := f.adopted(t)
	// Connecting reads them already.
	if s := f.machine(t, lab1.ID).Services; s == nil || len(s.Units) == 0 {
		t.Fatalf("lab-1's services after connecting: %+v", s)
	}
	f.observeOnce(t)
	return f, f.machine(t, lab1.ID)
}

func TestAMachinesServicesAreReadAndFlagged(t *testing.T) {
	t.Parallel()
	f, lab1 := servicesFixture(t)
	want := []string{"chrony.service", "cron.service", "systemd-networkd-wait-online.service", "smartmontools.service", "ssh.service"}
	if lab1.Services == nil || lab1.Services.State != "running" || !slices.Equal(unitNames(lab1.Services), want) {
		t.Fatalf("lab-1's services: %+v", lab1.Services)
	}
	flagged := map[string]struct {
		level   flags.Level
		message string
	}{
		"chrony.service": {flags.ActNow, "chrony.service on lab-1 failed (exit-code), so chrony, an NTP client/server does not run. Restart it, or disable it if it is no longer needed."},
		"cron.service": {flags.ActNow, "cron.service on lab-1 is stopped, though it starts at boot, so The cron daemon does not run. " +
			"Restart it, or disable it if it is no longer needed."},
		"systemd-networkd-wait-online.service": {flags.Attention, "systemd-networkd-wait-online.service on lab-1, a job that runs once, failed (timeout). " +
			"Run it again, or reset it on the machine if it needs nothing done."},
	}
	for name, w := range flagged {
		if level, message := f.flag(t, serviceFlag(lab1.ID, name)); level != w.level || message != w.message {
			t.Errorf("%s's flag: %s %q", name, level, message)
		}
	}
	for _, name := range []string{"ssh.service", "smartmontools.service", "exim4.service"} {
		if level, message := f.flag(t, serviceFlag(lab1.ID, name)); level != "" {
			t.Errorf("%s is flagged: %q", name, message)
		}
	}

	// While the machine starts again, its flags stay as they were.
	f.lab1.mu.Lock()
	f.lab1.systemState = "starting"
	f.lab1.mu.Unlock()
	f.lab1.changeUnit("cron.service", func(u *pretendUnit) { u.Active, u.Sub = "active", "running" })
	f.observeOnce(t)
	if level, _ := f.flag(t, serviceFlag(lab1.ID, "cron.service")); level != flags.ActNow {
		t.Error("a flag cleared while the machine was starting")
	}
	// Once it runs, cron's flag clears; a unit that left takes its flag.
	f.lab1.mu.Lock()
	f.lab1.systemState = "degraded"
	delete(f.lab1.units, "chrony.service")
	f.lab1.mu.Unlock()
	f.observeOnce(t)
	for _, name := range []string{"cron.service", "chrony.service"} {
		if level, message := f.flag(t, serviceFlag(lab1.ID, name)); level != "" {
			t.Errorf("%s stays flagged: %q", name, message)
		}
	}
	if level, _ := f.flag(t, serviceFlag(lab1.ID, "systemd-networkd-wait-online.service")); level != flags.Attention {
		t.Error("the failed job's flag cleared")
	}
}

func TestRestartingAServiceChecksItIsStillRunning(t *testing.T) {
	t.Parallel()
	f, lab1 := servicesFixture(t)
	ctx := t.Context()
	params, err := f.machines.RestartServiceParametersFor(ctx, lab1.ID, "cron.service")
	if err != nil || len(params.With) != 0 {
		t.Fatalf("the parameters: %+v %v", params, err)
	}
	p, report := f.previewAndRun(t, RestartServiceKind, params)
	if names := stepNames(p.Steps); len(p.ApprovalReasons) != 0 || len(names) != 1 ||
		names[0] != "Restart cron.service on lab-1 and check it is still running 5 seconds later" {
		t.Errorf("the preview: %q, approval %q", names, p.ApprovalReasons)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the restart: %+v", report.Steps)
	}
	// Its result shows at once, and its flag clears.
	if u, _ := f.machine(t, lab1.ID).Services.Unit("cron.service"); u.State() != ServiceRunning {
		t.Errorf("cron after its restart: %+v", u)
	}
	if level, _ := f.flag(t, serviceFlag(lab1.ID, "cron.service")); level != "" {
		t.Error("cron stays flagged")
	}

	// A failed job runs again, and must end well.
	p, report = f.previewAndRun(t, RestartServiceKind, RestartServiceParameters{Machine: lab1.ID, Unit: "systemd-networkd-wait-online.service"})
	if names := stepNames(p.Steps); report.State != changes.Succeeded ||
		names[0] != "Run systemd-networkd-wait-online.service on lab-1 again, a job that runs once and failed, and check it ends successfully" {
		t.Errorf("running the job again: %q %s %+v", names, report.State, report.Steps)
	}

	// A skipped daemon, a job that did not fail and an unknown unit offer no
	// restart.
	for unit, refusal := range map[string]string{
		"smartmontools.service": "systemd skipped smartmontools.service on lab-1, since its conditions are not met; restarting it would skip it again",
		"apparmor.service":      "lab-1 has no service apparmor.service among those Lanvoy read last",
		"nginx.service":         "lab-1 has no service nginx.service among those Lanvoy read last",
	} {
		if _, err := f.machines.RestartServiceParametersFor(ctx, lab1.ID, unit); err == nil || err.Error() != refusal {
			t.Errorf("restarting %s: %v", unit, err)
		}
	}
	if _, err := f.engine.Preview(ctx, f.grace, RestartServiceKind, RestartServiceParameters{Machine: lab1.ID, Unit: "ssh.service; reboot"}); err == nil {
		t.Error("a unit's name with a command is taken")
	}
}

func TestARestartIsRiskyOnlyWhenOtherUnitsRestartAlongWithIt(t *testing.T) {
	t.Parallel()
	f, lab1 := servicesFixture(t)
	f.lab1.changeUnit("ssh.service", func(u *pretendUnit) {
		u.with = []SystemService{
			{Unit: "ssh-agent-proxy.service", Type: "simple", Active: "active", Sub: "running"},
			{Unit: "ssh-keys-ready.service", Type: "oneshot", Active: "active", Sub: "exited"},
			{Unit: "ssh-audit.service", Type: "simple", Active: "inactive", Sub: "dead"},
		}
	})
	params, err := f.machines.RestartServiceParametersFor(t.Context(), lab1.ID, "ssh.service")
	if err != nil || !slices.Equal(params.With, []string{"ssh-agent-proxy.service"}) {
		t.Fatalf("the parameters: %+v %v", params, err)
	}
	p, err := f.engine.Preview(t.Context(), f.grace, RestartServiceKind, params)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Steps) != 1 || !slices.Equal(p.Steps[0].Effects.Stops, []string{"ssh-agent-proxy.service, which systemd restarts along with ssh.service"}) {
		t.Errorf("what stops: %+v", p.Steps)
	}
	if len(p.ApprovalReasons) == 0 {
		t.Error("a restart that stops another unit needs no approval")
	}
	// Lanvoy reaches lab-1 through ssh: the step says so, and fails when
	// lab-1 does not answer after it.
	if want := "Restart ssh.service on lab-1 and check it is still running 5 seconds later; " +
		"Lanvoy reaches lab-1 through it, so the step fails if Lanvoy cannot reach lab-1 afterwards"; p.Steps[0].Name != want {
		t.Errorf("the step: %q", p.Steps[0].Name)
	}
	f.lab1.changeUnit("ssh.service", func(u *pretendUnit) { u.cutsOff = true })
	report := f.approveAndStart(t, p)
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "after restarting ssh.service, Lanvoy cannot reach lab-1: ") {
		t.Errorf("the report: %s %+v", report.State, report.Steps)
	}
}

func TestARestartThatDoesNotLastFailsWithTheLatestLogLines(t *testing.T) {
	t.Parallel()
	f, lab1 := servicesFixture(t)
	f.lab1.changeUnit("cron.service", func(u *pretendUnit) {
		for i := range 30 {
			u.logLine(fmt.Sprintf("line %d", i))
		}
		u.crashes = true
	})
	_, report := f.previewAndRun(t, RestartServiceKind, RestartServiceParameters{Machine: lab1.ID, Unit: "cron.service"})
	reason := report.Steps[0].Reason
	if report.State != changes.Failed ||
		!strings.Contains(reason, "cron.service on lab-1: it stopped and systemd started it again within 5 seconds of its restart; its latest log lines:\n") ||
		!strings.HasSuffix(reason, "cron[42]: Main process exited, code=killed, status=11/SEGV") || strings.Count(reason, "\n") != serviceLogLines ||
		strings.Contains(reason, "line 11\n") {
		t.Errorf("a daemon that crashes: %s %q", report.State, reason)
	}

	// A restart systemd refuses fails with what the unit logged, which its
	// flag then shows, until a retry restarts it.
	f.lab1.changeUnit("cron.service", func(u *pretendUnit) { u.crashes, u.failRestart = false, "cron: bad minute in /etc/crontab" })
	_, report = f.previewAndRun(t, RestartServiceKind, RestartServiceParameters{Machine: lab1.ID, Unit: "cron.service"})
	reason = report.Steps[0].Reason
	if report.State != changes.Failed ||
		!strings.Contains(reason, "cron.service on lab-1: restarting it failed: exit status 1: Job for cron.service failed because the control process exited with error code.") ||
		!strings.HasSuffix(reason, "cron: bad minute in /etc/crontab") {
		t.Errorf("a restart that fails: %s %q", report.State, reason)
	}
	if level, message := f.flag(t, serviceFlag(lab1.ID, "cron.service")); level != flags.ActNow || !strings.Contains(message, "failed (exit-code)") {
		t.Errorf("cron's flag: %s %q", level, message)
	}
	f.lab1.changeUnit("cron.service", func(u *pretendUnit) { u.failRestart = "" })
	retried, err := f.engine.Retry(t.Context(), report.ChangeID, f.grace)
	if err != nil || retried.State != changes.Succeeded {
		t.Fatalf("the retry: %v %+v", err, retried.Steps)
	}
	if level, _ := f.flag(t, serviceFlag(lab1.ID, "cron.service")); level != "" {
		t.Error("cron stays flagged once it runs")
	}
}

func TestAServicesLogIsFollowed(t *testing.T) {
	t.Parallel()
	f, lab1 := servicesFixture(t)
	f.lab1.changeUnit("ssh.service", func(u *pretendUnit) {
		for i := range 250 {
			u.logLine(fmt.Sprintf("line %d", i))
		}
	})
	stream, err := f.machines.ServiceLogs(t.Context(), lab1.ID, "ssh.service")
	if err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(stream)
	var first []string
	for len(first) < LogLines && lines.Scan() {
		first = append(first, lines.Text())
	}
	if len(first) != LogLines || !strings.HasSuffix(first[0], "line 50") || !strings.HasSuffix(first[LogLines-1], "line 249") {
		t.Fatalf("the latest lines: %d, from %q to %q", len(first), first[0], first[len(first)-1])
	}
	f.lab1.log("ssh.service", "Accepted publickey for ada")
	if !lines.Scan() || !strings.HasSuffix(lines.Text(), "Accepted publickey for ada") {
		t.Errorf("the new line: %q", lines.Text())
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	f.lab1.mu.Lock()
	open := len(f.lab1.units["ssh.service"].followers)
	f.lab1.mu.Unlock()
	if open != 0 {
		t.Errorf("%d readings stay open after closing", open)
	}

	for _, name := range []string{"exim4.service", "nginx.service", "x'; reboot; '.service"} {
		if _, err := f.machines.ServiceLogs(t.Context(), lab1.ID, name); !errors.Is(err, ErrNoService) {
			t.Errorf("the log of %s: %v", name, err)
		}
	}
}

func TestTheLogsScriptStopsWhenItsInputCloses(t *testing.T) {
	t.Parallel()
	script := logsScript("ssh.service", 200)
	for _, want := range []string{"journalctl -u 'ssh.service' -n 200 -f -o short-iso --no-pager </dev/null 2>&1 &", `cat <&3 >/dev/null; kill "$reader"`, `wait "$reader"`} {
		if !strings.Contains(script, want) {
			t.Errorf("the script lacks %q:\n%s", want, script)
		}
	}
}
