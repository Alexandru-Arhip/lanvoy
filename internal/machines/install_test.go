package machines

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/install"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/redfish/redfishtest"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

type fakeImages struct{ path string }

func (i fakeImages) Path(context.Context, string) (string, error) { return i.path, nil }
func (i fakeImages) Proxy(context.Context) (string, error)        { return "", nil }
func (i fakeImages) Size(context.Context, string) (int64, error) {
	info, err := os.Stat(i.path)
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// copiedAnswer is what the pretend installer reads from its copy.
type copiedAnswer struct {
	Release, HostName, Domain, Address, Repository string
	DNSServers                                     []string
	Card                                           install.Card
	Disk, Mirror                                   install.Disk
	LanvoyKey                                      string
	EmergencyKeys                                  []string
	HostKey                                        []byte
	Restart, ScreenConsole                         bool
}

// answerAsCopy writes the answer itself as the copy of the installer.
func answerAsCopy(_ context.Context, _, dst string, a install.Answer) error {
	var dns []string
	for _, d := range a.DNSServers {
		dns = append(dns, d.String())
	}
	body, err := json.Marshal(copiedAnswer{
		Release: a.Release.ID, HostName: a.HostName, Domain: a.Domain, Address: a.Address.String(), Repository: a.Repository,
		DNSServers: dns, Card: a.Card, Disk: a.Disk, Mirror: a.Mirror, LanvoyKey: string(ssh.MarshalAuthorizedKey(a.LanvoyKey)),
		EmergencyKeys: a.EmergencyKeys, HostKey: a.HostKey, Restart: a.Restart, ScreenConsole: a.ScreenConsole,
	})
	if err != nil {
		return err
	}
	return os.WriteFile(dst, body, 0o600)
}

// installer is the pretend installer: once the machine starts from a copy
// of an installer, it installs the system the answer describes and switches
// the machine off, unless told it never finishes. The system answers on its
// address once the machine starts from its disk, unless told it is silent.
type installer struct {
	*bootImageDialer
	t      *testing.T
	never  bool
	silent bool
	// sudoLater: the installed system lacks sudo for this many checks.
	sudoLater int
	// elsewhere installs the system on another disk than the one chosen.
	elsewhere bool
	// onInstalled, where set, gets each system installed before it starts.
	onInstalled func(*pretendMachine)
	mu          sync.Mutex
	answers     []copiedAnswer
	machines    map[string]*pretendMachine
}

func (d *installer) Dial(ctx context.Context, address, username string, auth sshconn.Auth, hostKey ssh.PublicKey) (sshconn.Machine, error) {
	starts := d.i.Starts()
	n := len(starts)
	installing := n > 0 && strings.HasSuffix(starts[n-1], ".iso")
	if n > 1 && starts[n-1] == "" && strings.HasSuffix(starts[n-2], ".iso") {
		m := d.installed(starts[n-2])
		if m != nil && m.address == address && !d.silent {
			return (&pretendDialer{machines: map[string]*pretendMachine{address: m}}).Dial(ctx, address, username, auth, hostKey)
		}
		// The other machines answer as they did.
		installing = m == nil || m.address == address
	}
	if installing {
		return nil, fmt.Errorf("reach %s: connection refused", address)
	}
	return d.bootImageDialer.Dial(ctx, address, username, auth, hostKey)
}

// installed returns the system installed from the copy at address, or nil.
func (d *installer) installed(address string) *pretendMachine {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.machines[address]
}

// runs runs what the machine starts from: from a copy of an installer, which
// it fetches as the interface does, it installs the system, and reports
// whether it finished, switching the machine off.
func (d *installer) runs(address string) bool {
	if !strings.HasSuffix(address, ".iso") {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	u, _ := url.Parse(address)
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, u.Path, nil)
	r.RemoteAddr = d.from
	w := httptest.NewRecorder()
	d.media.ServeHTTP(w, r)
	var a copiedAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
		d.t.Errorf("the copy holds no answer: %v", err)
		return false
	}
	d.answers = append(d.answers, a)
	if d.never {
		return false
	}
	m := pretendInstalled(d.t, a, d.uuid)
	if d.elsewhere {
		m.whereInstalled = fmt.Sprintf("disk sdb PH0002 4000787030016\ncard %s %s \n", a.Card.MAC, a.Address)
	}
	m.power = d.i
	m.sudoLater = d.sudoLater
	if d.onInstalled != nil {
		d.onInstalled(m)
	}
	if d.machines == nil {
		d.machines = map[string]*pretendMachine{}
	}
	d.machines[address] = m
	return true
}

// pretendInstalled is the system an installer installs from its answer, on
// the machine whose system UUID is uuid.
func pretendInstalled(t *testing.T, a copiedAnswer, uuid string) *pretendMachine {
	t.Helper()
	prefix := netip.MustParsePrefix(a.Address)
	m := newPretendMachine(t, prefix.Addr().String(), a.HostName, nil)
	m.facts.SystemUUID = uuid
	m.hostKey, _ = ssh.NewSignerFromKey(ed25519.PrivateKey(a.HostKey))
	lanvoyKey, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(a.LanvoyKey))
	var emergency []ssh.PublicKey
	for _, k := range a.EmergencyKeys {
		key, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(k))
		emergency = append(emergency, key)
	}
	m.users = map[string]*pretendUser{
		AccountName:      {keys: []ssh.PublicKey{lanvoyKey}, sudo: true},
		EmergencyAccount: {keys: emergency, sudo: true},
	}
	m.whereInstalled = fmt.Sprintf("disk %s %s %d\n", a.Disk.Name, a.Disk.SerialNumber, a.Disk.SizeBytes)
	if a.Mirror.Name != "" {
		m.whereInstalled += fmt.Sprintf("disk %s %s %d\n", a.Mirror.Name, a.Mirror.SerialNumber, a.Mirror.SizeBytes)
	}
	m.whereInstalled += fmt.Sprintf("card %s %s \n", a.Card.MAC, a.Address)
	return m
}

// installFixture is metalFixture, inspected, with the company's emergency
// key, images and the pretend installer.
func installFixture(t *testing.T) (*fixture, *redfishtest.Interface, Machine, *installer) {
	t.Helper()
	f, i, m, d := metalFixture(t)
	f.previewAndRun(t, EmergencyKeysKind, EmergencyKeysParameters{Keys: []string{publicKey(t, "it-safe")}})
	if _, report := f.previewAndRun(t, InspectKind, inspectParameters(m)); report.State != changes.Succeeded {
		t.Fatalf("inspecting: %+v", report.Steps)
	}
	image := filepath.Join(t.TempDir(), "debian-13.iso")
	if err := os.WriteFile(image, []byte("the publisher's image"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.machines.UseImages(fakeImages{path: image})
	f.machines.writeInstaller = answerAsCopy
	f.machines.installTimeout, f.machines.installPoll = 2*time.Second, 20*time.Millisecond
	inst := &installer{bootImageDialer: d, t: t}
	f.machines.dialer = inst
	// The interface keeps its CD first, as lab-metal's does.
	i.Update(func(s *redfishtest.System) { s.SwitchesOff, s.KeepsCDFirst = inst.runs, true })
	return f, i, m, inst
}

// writtenTo previews the installation again and reports whether it counts
// the disk as no longer empty: destroying its data, without confirming it.
func writtenTo(t *testing.T, f *fixture, m Machine) bool {
	t.Helper()
	p, err := f.engine.Preview(t.Context(), f.grace, InstallKind, installParameters(m, "debian-13", "nvme0n1"))
	if err != nil {
		t.Fatal(err)
	}
	destroys := false
	for _, s := range p.Steps {
		if strings.Contains(s.Name, "is still empty") {
			return false
		}
		destroys = destroys || slices.ContainsFunc(s.Effects.Destroys, func(d string) bool { return strings.Contains(d, "nvme0n1") })
	}
	return destroys
}

func installParameters(m Machine, release, disk string) InstallParameters {
	return InstallParameters{Machine: m.ID, Release: release, Disk: disk, Name: "web-1", Subnet: 3,
		Address: netip.MustParseAddr("127.0.0.40"), Repository: install.NoSubscription}
}

func TestInstallingOnAnEmptyDiskNeedsNoApprovalAndBuildsTheMachine(t *testing.T) {
	f, i, m, inst := installFixture(t)
	authority := publicKey(t, "lanvoy-terminal")
	f.machines.UseTerminalAuthority(func(context.Context) (string, error) { return authority, nil })
	p, report := f.previewAndRun(t, InstallKind, installParameters(m, "debian-13", "nvme0n1"))
	if len(p.ApprovalReasons) != 0 {
		t.Errorf("installing on an empty disk needs approval: %v", p.ApprovalReasons)
	}
	if len(p.Steps) != 3 || p.Steps[2].Name != "Let web-1 trust Lanvoy's terminal certificates for the accounts it keeps" {
		t.Errorf("steps: %+v", p.Steps)
	}
	for _, installed := range inst.machines {
		if installed.trustedAuthority != authority {
			t.Errorf("the installed system trusts %q", installed.trustedAuthority)
		}
	}
	if !strings.Contains(p.Steps[0].Name, "confirm that its disk nvme0n1") ||
		!strings.Contains(p.Steps[1].Name, "Install Debian 13 on") || !strings.Contains(p.Steps[1].Name, "as web-1.lab.example at 127.0.0.40/8 on eno1") {
		t.Errorf("steps: %+v", p.Steps)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("installing: %+v", report.Steps)
	}
	built, err := f.machines.Machine(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if built.State != Built || !built.OSReached || built.Address != "127.0.0.40" || built.HostName != "web-1" {
		t.Errorf("the machine: state %s, reached %v, at %s, called %s", built.State, built.OSReached, built.Address, built.HostName)
	}
	a := inst.answers[0]
	if a.Card.MAC != "52:54:00:aa:00:01" || a.Disk.SerialNumber != "PN0001" || a.Domain != "lab.example" ||
		len(a.DNSServers) != 1 || len(a.EmergencyKeys) != 1 || a.Repository != "" || a.Restart || a.ScreenConsole {
		t.Errorf("the answer: %+v", a)
	}
	if starts := i.Starts(); len(starts) != 4 || !strings.HasSuffix(starts[1], "lanvoy-boot.img") || !strings.HasSuffix(starts[2], "debian-13.iso") || starts[3] != "" {
		t.Errorf("starts: %q", starts)
	}
	if system := i.System(); system.CD != "" {
		t.Errorf("the CD still holds %s", system.CD)
	}
	if left, _ := os.ReadDir(f.machines.media.Dir()); len(left) != 0 {
		t.Errorf("copies are left: %v", left)
	}
	if !strings.Contains(fmt.Sprint(f.machines.addresses.(*fakeAddresses).entries()), "give 127.0.0.40 to eno1") {
		t.Errorf("the plan: %v", f.machines.addresses.(*fakeAddresses).entries())
	}
	if !writtenTo(t, f, m) {
		t.Error("installing again counts the disk as empty")
	}
}

func TestInstallingOnADiskThatIsNotEmptyNeedsApproval(t *testing.T) {
	f, _, m, _ := installFixture(t)
	p, report := f.previewAndRun(t, InstallKind, installParameters(m, "proxmox-ve-9", "sdb"))
	if len(p.Steps) != 1 || len(p.Steps[0].Effects.Destroys) != 1 || !strings.Contains(p.Steps[0].Effects.Destroys[0], "sdb (Pretend HDD, 4001 GB HDD") {
		t.Errorf("steps: %+v", p.Steps)
	}
	if !strings.Contains(strings.Join(p.ApprovalReasons, "; "), "destroys everything on") {
		t.Errorf("approval: %v", p.ApprovalReasons)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("installing: %+v", report.Steps)
	}
}

func TestProxmoxIsMirroredOntoASecondDiskWithZFS(t *testing.T) {
	f, _, m, inst := installFixture(t)
	params := installParameters(m, "proxmox-ve-9", "nvme0n1")
	params.Mirror = "sdb"
	p, report := f.previewAndRun(t, InstallKind, params)
	names := stepNames(p.Steps)
	if len(names) != 2 || !strings.Contains(names[0], "confirm that its disk nvme0n1 (Pretend NVMe") || !strings.HasSuffix(names[0], "is still empty") ||
		!strings.Contains(names[1], "Install Proxmox VE 9 on "+m.HostName+"'s disks nvme0n1 (Pretend NVMe") ||
		!strings.Contains(names[1], ") and sdb (Pretend HDD, 4001 GB HDD, serial number PH0002), as a ZFS mirror, as web-1") {
		t.Errorf("the steps: %q", names)
	}
	if destroys := p.Steps[1].Effects.Destroys; len(destroys) != 1 || !strings.Contains(destroys[0], "everything on "+m.HostName+"'s disk sdb") {
		t.Errorf("the effects: %v", destroys)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("installing: %+v", report.Steps)
	}
	if a := inst.answers[0]; a.Mirror.Name != "sdb" || a.Mirror.SerialNumber != "PH0002" {
		t.Errorf("the answer's mirror: %+v", a.Mirror)
	}
	if !writtenTo(t, f, m) {
		t.Error("installing again counts the disk as empty")
	}
}

func TestAMirroredSystemOnOneDiskFailsTheCheck(t *testing.T) {
	f, _, m, inst := installFixture(t)
	inst.onInstalled = func(installed *pretendMachine) {
		installed.whereInstalled = strings.Join(slices.DeleteFunc(strings.SplitAfter(installed.whereInstalled, "\n"),
			func(line string) bool { return strings.HasPrefix(line, "disk sdb") }), "")
	}
	params := installParameters(m, "proxmox-ve-9", "nvme0n1")
	params.Mirror = "sdb"
	_, report := f.previewAndRun(t, InstallKind, params)
	if report.State != changes.Failed || !strings.Contains(report.Steps[len(report.Steps)-1].Reason, "does not run from its disk sdb") {
		t.Errorf("report: %+v", report.Steps)
	}
}

func TestAnInstallationThatDoesNotFinishFailsAndCleansUp(t *testing.T) {
	f, i, m, inst := installFixture(t)
	inst.never = true
	_, report := f.previewAndRun(t, InstallKind, installParameters(m, "debian-13", "nvme0n1"))
	if report.State != changes.Failed {
		t.Fatalf("report: %+v", report.Steps)
	}
	reason := report.Steps[len(report.Steps)-1].Reason
	for _, want := range []string{"the installer did not finish within 2s: " + m.HostName + " is still on", "The console's last output is not at hand", "offers no console"} {
		if !strings.Contains(reason, want) {
			t.Errorf("the reason lacks %q: %s", want, reason)
		}
	}
	if system := i.System(); system.CD != "" || system.Power != management.PowerOn {
		t.Errorf("after failing, the CD holds %q and the power is %s; the machine stays on for its console", system.CD, system.Power)
	}
	if left, _ := os.ReadDir(f.machines.media.Dir()); len(left) != 0 {
		t.Errorf("copies are left: %v", left)
	}
	if entries := f.machines.addresses.(*fakeAddresses).entries(); entries[len(entries)-1] != "take back 127.0.0.40" {
		t.Errorf("the plan: %v", entries)
	}
	if again, _ := f.machines.Machine(t.Context(), m.ID); again.OSReached || again.State == Built {
		t.Errorf("a failed installation is recorded: %+v", again)
	}
	if !writtenTo(t, f, m) {
		t.Error("retrying counts the disk as empty")
	}
}

func TestAnInstalledSystemThatDoesNotAnswerFailsAfterStartingFromItsDisk(t *testing.T) {
	f, i, m, inst := installFixture(t)
	inst.silent = true
	_, report := f.previewAndRun(t, InstallKind, installParameters(m, "debian-13", "nvme0n1"))
	reason := report.Steps[len(report.Steps)-1].Reason
	if report.State != changes.Failed || !strings.Contains(reason, "the installed system did not answer at 127.0.0.40 within 2s") {
		t.Fatalf("report: %+v", report.Steps)
	}
	if starts := i.Starts(); len(starts) != 4 || !strings.HasSuffix(starts[2], "debian-13.iso") || starts[3] != "" {
		t.Errorf("starts: %q; the machine starts from its disk once the installer is done", starts)
	}
	if system := i.System(); system.CD != "" || system.Power != management.PowerOn {
		t.Errorf("after failing, the CD holds %q and the power is %s", system.CD, system.Power)
	}
	if entries := f.machines.addresses.(*fakeAddresses).entries(); entries[len(entries)-1] != "take back 127.0.0.40" {
		t.Errorf("the plan: %v", entries)
	}
}

func TestAnInstallationWaitsUntilSudoWorks(t *testing.T) {
	f, _, m, inst := installFixture(t)
	inst.sudoLater = 3
	if _, report := f.previewAndRun(t, InstallKind, installParameters(m, "debian-13", "nvme0n1")); report.State != changes.Succeeded {
		t.Fatalf("report: %+v", report.Steps)
	}

	f, _, m, inst = installFixture(t)
	inst.sudoLater = 1 << 30
	_, report := f.previewAndRun(t, InstallKind, installParameters(m, "debian-13", "nvme0n1"))
	reason := report.Steps[len(report.Steps)-1].Reason
	if report.State != changes.Failed || !strings.Contains(reason, "the installed system answered at 127.0.0.40, but Lanvoy's own account could not use sudo there within 2s: exit status 127") {
		t.Fatalf("report: %+v", report.Steps)
	}
}

func TestAFailedInstallationReportsTheConsolesLastLinesAndHeldIt(t *testing.T) {
	f, r, m, inst := installFixture(t)
	inst.never = true
	f.machines.installTimeout = 3 * time.Second
	i := newIPMI(t, guidOf(t, m.Management.UUID, "IPMI"))
	password, _, _ := r.Password(AccountName)
	i.AddAccount(AccountName, password)
	_, port, _ := strings.Cut(i.Address(), ":")
	n, _ := strconv.Atoi(port)
	r.Update(func(s *redfishtest.System) { s.SerialOverIPMI, s.IPMIPort = true, n })
	f.clock.Advance(HardwareInterval)
	f.observe(t)

	done := make(chan changes.Report, 1)
	p, err := f.engine.Preview(t.Context(), f.grace, InstallKind, installParameters(m, "debian-13", "nvme0n1"))
	if err != nil {
		t.Fatal(err)
	}
	go func() { done <- f.approveAndStart(t, p) }()
	within(t, "the installation holds the console", i.Attached)
	i.Print("Partitioning disks...\r\n\x1b[1;37mInstalling the base system\x1b[0m\r\nNo network mirror answers\r\n")
	_, err = f.machines.OpenConsole(t.Context(), m.ID)
	if err == nil || !strings.Contains(err.Error(), "the installation of Debian 13 as web-1 holds this console") {
		t.Errorf("opening the held console: %v", err)
	}
	report := <-done
	reason := report.Steps[len(report.Steps)-1].Reason
	if !strings.Contains(reason, "The console's last output:\nPartitioning disks...\nInstalling the base system\nNo network mirror answers") {
		t.Errorf("the reason: %q", reason)
	}
	within(t, "the console let go", func() bool { return !i.Attached() })
}

func TestASystemOnAnotherDiskFailsTheCheck(t *testing.T) {
	f, _, m, inst := installFixture(t)
	inst.elsewhere = true
	_, report := f.previewAndRun(t, InstallKind, installParameters(m, "debian-13", "nvme0n1"))
	if report.State != changes.Failed || !strings.Contains(report.Steps[len(report.Steps)-1].Reason, "does not run from its disk nvme0n1") {
		t.Errorf("report: %+v", report.Steps)
	}
}

func TestWhatProxmoxNeedsFromThePlanIsCheckedAtThePreview(t *testing.T) {
	f, _, m, _ := installFixture(t)
	plan := f.machines.addresses.(*fakeAddresses)
	for name, c := range map[string]struct {
		change func(*fakeSubnet)
		want   string
	}{
		"no DNS domain": {func(s *fakeSubnet) { s.domain = "" }, "give the subnet a DNS domain in the plan"},
		"no DNS server": {func(s *fakeSubnet) { s.dns = nil }, "Proxmox needs a DNS server: give the subnet one in the plan"},
	} {
		plan.mu.Lock()
		before := plan.subnets[3]
		changed := before
		c.change(&changed)
		plan.subnets[3] = changed
		plan.mu.Unlock()
		if _, err := f.engine.Preview(t.Context(), f.grace, InstallKind, installParameters(m, "proxmox-ve-9", "nvme0n1")); err == nil ||
			!strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: the preview gives %v", name, err)
		}
		plan.mu.Lock()
		plan.subnets[3] = before
		plan.mu.Unlock()
	}
	if _, err := f.engine.Preview(t.Context(), f.grace, InstallKind, installParameters(m, "proxmox-ve-9", "nvme0n1")); err != nil {
		t.Errorf("with its DNS domain and server: %v", err)
	}
}

func TestAnInstallationNeedsWhatItInstallsFrom(t *testing.T) {
	f, _, m, _ := installFixture(t)
	for name, change := range map[string]func(*InstallParameters){
		"a disk the inspection did not find":   func(p *InstallParameters) { p.Disk = "sdz" },
		"a release the catalog lacks":          func(p *InstallParameters) { p.Release = "windows-11" },
		"Proxmox without a repository":         func(p *InstallParameters) { p.Release, p.Repository = "proxmox-ve-9", "" },
		"a name with a capital":                func(p *InstallParameters) { p.Name = "Web-1" },
		"an address outside the subnet":        func(p *InstallParameters) { p.Address = netip.MustParseAddr("10.1.1.1") },
		"Debian on a mirror":                   func(p *InstallParameters) { p.Mirror = "sdb" },
		"a mirror on the same disk":            func(p *InstallParameters) { p.Release, p.Mirror = "proxmox-ve-9", "nvme0n1" },
		"a mirror the inspection did not find": func(p *InstallParameters) { p.Release, p.Mirror = "proxmox-ve-9", "sdz" },
	} {
		p := installParameters(m, "debian-13", "nvme0n1")
		change(&p)
		if _, err := f.engine.Preview(t.Context(), f.grace, InstallKind, p); err == nil {
			t.Errorf("%s: previewed", name)
		}
	}
	if _, err := f.db.Core.Exec(t.Context(), "DELETE FROM live.inspections"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Preview(t.Context(), f.grace, InstallKind, installParameters(m, "debian-13", "nvme0n1")); err == nil ||
		!strings.Contains(err.Error(), "inspect it first") {
		t.Errorf("without an inspection: %v", err)
	}
}
