package machines

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// pretendDisk is a disk of the machine a pretend boot image wipes.
type pretendDisk struct {
	name, tran string
	data       []byte
	// What it supports: sanitize, or for NVMe a format alone.
	sanitize, format bool
	// refuses: its own erase fails at once; fails: an overwrite fails;
	// keeps: its erase says it succeeded and changes nothing.
	refuses, fails, keeps bool
	// polls is how many reads of its status its wipe takes.
	polls int

	method, note, state, problem string
	progress, left               int
	before                       string
	// stale: the kernel still lists the partition table the disk's own
	// erase removed, until the disk is read anew.
	stale bool
}

// wipeImage is a pretend boot image that wipes its machine's disks as
// Lanvoy's job does, a step at each read of where the wipe stands.
type wipeImage struct {
	mu    sync.Mutex
	uuid  string
	disks []*pretendDisk
	// hold, when set, keeps each wipe running, until closed.
	hold chan struct{}
	// starts lists the starts of the machine's interface.
	starts   func() []string
	started  int
	switched bool
}

// newDisk makes a 48 MiB disk holding data and a partition table.
func newDisk(name, tran string) *pretendDisk {
	data := make([]byte, 48<<20)
	_, _ = rand.Read(data)
	copy(data[512:], "EFI PART")
	return &pretendDisk{name: name, tran: tran, data: data, polls: 2}
}

func (w *wipeImage) open(hostKey ssh.PublicKey) sshconn.Machine {
	return &wipeSession{image: w, hostKey: hostKey}
}

func (w *wipeImage) disk(name string) *pretendDisk {
	for _, d := range w.disks {
		if d.name == name {
			return d
		}
	}
	return nil
}

type wipeSession struct {
	image   *wipeImage
	hostKey ssh.PublicKey
}

func (s *wipeSession) HostKey() ssh.PublicKey { return s.hostKey }
func (s *wipeSession) Close() error           { return nil }
func (s *wipeSession) Shell(context.Context, int, int) (sshconn.Shell, error) {
	return nil, errors.New("no shell")
}
func (s *wipeSession) Follow(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("nothing to follow")
}
func (s *wipeSession) Stream(ctx context.Context, script string, r io.Reader) ([]byte, error) {
	in, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return s.Run(ctx, script, in)
}

var startArguments = regexp.MustCompile(`job\.sh" '([^']*)' '([^']*)' '[^']*' '[^']*' '([^']*)'`)

func (s *wipeSession) Run(_ context.Context, script string, stdin []byte) ([]byte, error) {
	w := s.image
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case strings.Contains(script, "--- lsblk"):
		return w.read(), nil
	case strings.Contains(script, "nvme id-ctrl"):
		return w.probe(), nil
	case strings.Contains(script, "sha256sum"):
		name := regexp.MustCompile(`dev=/dev/(\S+)`).FindStringSubmatch(script)[1]
		return w.samples(w.disk(name), string(stdin))
	case strings.Contains(script, ".before") && strings.Contains(script, "cat >"):
		name := regexp.MustCompile(`wipe/(\S+)\.before`).FindStringSubmatch(script)[1]
		w.disk(name).before = string(stdin)
		return nil, nil
	case strings.Contains(script, "systemd-run"):
		m := startArguments.FindStringSubmatch(script)
		w.start(w.disk(m[1]), m[2], m[3])
		return nil, nil
	case strings.Contains(script, "sanitize-log"):
		return w.status(), nil
	case strings.Contains(script, "poweroff"):
		w.switched = true
		return nil, nil
	case strings.Contains(script, "--rereadpt"):
		for _, name := range strings.Fields(string(stdin)) {
			w.disk(name).stale = false
		}
		return nil, nil
	}
	return nil, fmt.Errorf("the pretend image runs no such script: %.60s", script)
}

func (w *wipeImage) read() []byte {
	var devices []string
	devices = append(devices, `{"name": "sr0", "type": "rom", "size": 118120448, "model": "Virtual CD", "serial": null, "tran": "usb", "rota": false, "label": "LANVOY_BOOT", "fstype": "iso9660", "pttype": null}`)
	var signatures []string
	for _, d := range w.disks {
		labeled := bytes.Equal(d.data[512:520], []byte("EFI PART")) || d.stale
		pttype := "null"
		if labeled {
			pttype = `"gpt"`
			signatures = append(signatures, d.name+" gpt PMBR")
		} else {
			signatures = append(signatures, d.name)
		}
		devices = append(devices, fmt.Sprintf(`{"name": %q, "type": "disk", "size": %d, "model": "Pretend %s", "serial": "S-%s", "tran": %q, "rota": false, "label": null, "fstype": null, "pttype": %s}`,
			d.name, len(d.data), strings.ToUpper(d.tran), d.name, d.tran, pttype))
	}
	return []byte(fmt.Sprintf("product_uuid=%s\nproduct_serial=MX2041\nsys_vendor=Pretend Inc.\nproduct_name=Server 1000\nreached=eno1\ncard=eno1 52:54:00:aa:00:01\n"+
		"--- lsblk\n{\"blockdevices\": [%s]}\n--- signatures\n%s\n", w.uuid, strings.Join(devices, ",\n"), strings.Join(signatures, "\n")))
}

func (w *wipeImage) probe() []byte {
	var b strings.Builder
	for _, d := range w.disks {
		fmt.Fprintf(&b, "--- disk %s %s\n", d.name, d.tran)
		switch d.tran {
		case "nvme":
			sanicap, oacs := 0, 0
			if d.sanitize {
				sanicap = 3
			}
			if d.format {
				oacs = 2
			}
			fmt.Fprintf(&b, "controller %s 1\n--- id-ctrl\n{\"oacs\":%d,\"fna\":0,\"sanicap\":%d}\n--- id-ns\n{\"flbas\":0}\n", strings.TrimSuffix(d.name, "n1"), oacs, sanicap)
		case "sata":
			b.WriteString("--- hdparm\n")
			if d.sanitize {
				b.WriteString("\t   *\tSANITIZE feature set\n\t   *\tCRYPTO_SCRAMBLE_EXT command\n")
			}
		}
	}
	return []byte(b.String())
}

func (w *wipeImage) samples(d *pretendDisk, in string) ([]byte, error) {
	var out strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(in), "\n") {
		var offset, length int64
		if _, err := fmt.Sscan(line, &offset, &length); err != nil {
			return nil, err
		}
		sum := sha256.Sum256(d.data[offset : offset+length])
		fmt.Fprintf(&out, "%d %s\n", offset, hex.EncodeToString(sum[:]))
	}
	return []byte(out.String()), nil
}

func (w *wipeImage) start(d *pretendDisk, method, note string) {
	w.started++
	d.method, d.note, d.problem, d.progress, d.left = method, note, "", 0, d.polls
	secure := method != "overwrite"
	switch {
	case secure && d.refuses:
		d.state, d.problem = "failed", "NVMe status: Invalid Field in Command"
	case strings.HasPrefix(method, "sanitize"):
		d.state = "started"
	default:
		d.state = "running"
	}
}

// status advances each wipe by one read, and tells where each stands as
// statusScript does.
func (w *wipeImage) status() []byte {
	var b strings.Builder
	held := false
	if w.hold != nil {
		select {
		case <-w.hold:
		default:
			held = true
		}
	}
	for _, d := range w.disks {
		if d.method == "" {
			continue
		}
		if (d.state == "running" || d.state == "started") && !held {
			d.left--
			d.progress = 100 * (d.polls - d.left) / d.polls
			if d.left <= 0 {
				w.finish(d)
			}
		}
		state := d.state
		if strings.HasPrefix(d.method, "sanitize") && state != "failed" {
			state = "started"
		}
		fmt.Fprintf(&b, "--- disk %s\nmethod=%s\nnote=%s\nstate=%s\nprogress=%d\n", d.name, d.method, d.note, state, d.progress)
		if d.problem != "" {
			fmt.Fprintf(&b, "error=%s\n", d.problem)
		}
		fmt.Fprintf(&b, "--- before\n%s", d.before)
		if state == "started" {
			code := 2
			if d.state == "done" {
				code = 1
			}
			fmt.Fprintf(&b, "--- sanitize\n{\"%s\":{\"sprog\":%d,\"sstat\":{\"status\":\"(%d) Sanitize\"}}}\n",
				d.name, d.progress*65535/100, code)
		}
	}
	return []byte(b.String())
}

func (w *wipeImage) finish(d *pretendDisk) {
	switch {
	case d.method == "overwrite" && d.fails:
		d.state, d.problem = "failed", fmt.Sprintf("dd: error writing '/dev/%s': Input/output error", d.name)
		return
	case d.keeps:
	case d.method == "sanitize-crypto":
		_, _ = rand.Read(d.data)
	default:
		clear(d.data)
	}
	// The disk's own erase writes nothing the kernel sees.
	d.stale = d.method != "overwrite"
	d.state, d.progress = "done", 100
}

// wipeFixture is metalFixture whose boot image wipes the disks given.
func wipeFixture(t *testing.T, disks ...*pretendDisk) (*fixture, Machine, *wipeImage) {
	t.Helper()
	f, i, m, d := metalFixture(t)
	image := &wipeImage{uuid: m.Management.UUID, disks: disks, starts: i.Starts}
	d.open = image.open
	f.machines.wipePoll = 10 * time.Millisecond
	return f, m, image
}

func wipeParameters(m Machine) WipeParameters {
	return WipeParameters{Machine: m.ID, Subnet: 3, Address: netip.MustParseAddr("127.0.0.31"), RequestedBy: 0}
}

func TestWipingErasesEachDiskWithTheStrongestMethodItSupports(t *testing.T) {
	nvme, sata := newDisk("nvme0n1", "nvme"), newDisk("sda", "sata")
	nvme.sanitize = true
	f, m, image := wipeFixture(t, nvme, sata)
	p, report := f.previewAndRun(t, WipeKind, wipeParameters(m))
	if len(p.ApprovalReasons) == 0 || len(p.Steps) != 1 || len(p.Steps[0].Effects.Destroys) != 1 {
		t.Errorf("the preview: %+v", p)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("wiping: %+v", report.Steps)
	}
	did := report.Steps[0].Reason
	for _, want := range []string{
		"nvme0n1 (Pretend NVME, 0 GB NVMe, serial number S-nvme0n1): sanitize, crypto erase, checked at 18 samples",
		"sda (Pretend SATA, 0 GB SSD, serial number S-sda): one overwrite with zeros, checked at 18 samples",
	} {
		if !strings.Contains(did, want) {
			t.Errorf("the report lacks %q: %s", want, did)
		}
	}
	wiped, err := f.machines.Machine(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if wiped.WipedAt.IsZero() || wiped.WipedBy != p.ChangeID || wiped.OSReached {
		t.Errorf("the machine: wiped %v by %d, reached %v", wiped.WipedAt, wiped.WipedBy, wiped.OSReached)
	}
	for _, d := range wiped.Inspection.Report.Disks {
		if !d.Empty {
			t.Errorf("%s does not read as empty", d.Name)
		}
	}
	if power := f.machinePower(t, wiped); power != management.PowerOff {
		t.Errorf("the machine is %s", power)
	}
	if n := f.count(t, "SELECT count(*) FROM live.wipes"); n != 0 {
		t.Errorf("%d wipes still recorded", n)
	}
	_ = image
}

func TestADiskThatRefusesItsOwnEraseIsOverwrittenAndTheReportSaysSo(t *testing.T) {
	nvme := newDisk("nvme0n1", "nvme")
	nvme.sanitize, nvme.refuses = true, true
	f, m, _ := wipeFixture(t, nvme)
	_, report := f.previewAndRun(t, WipeKind, wipeParameters(m))
	if report.State != changes.Succeeded {
		t.Fatalf("wiping: %+v", report.Steps)
	}
	if did := report.Steps[0].Reason; !strings.Contains(did, "one overwrite with zeros, after it refused sanitize, crypto erase: NVMe status: Invalid Field in Command, checked") {
		t.Errorf("the report: %s", did)
	}
}

// notWiped wipes a machine of the disks given, and returns why the change
// failed, checking that nothing of the machine was forgotten.
func notWiped(t *testing.T, disks ...*pretendDisk) string {
	t.Helper()
	f, m, _ := wipeFixture(t, disks...)
	_, report := f.previewAndRun(t, WipeKind, wipeParameters(m))
	if report.State != changes.Failed {
		t.Fatalf("wiping: %+v", report.Steps)
	}
	after, err := f.machines.Machine(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !after.WipedAt.IsZero() {
		t.Error("a machine not wholly wiped is recorded as wiped")
	}
	if n := f.count(t, "SELECT count(*) FROM live.wipes"); n != 0 {
		t.Errorf("%d wipes still recorded", n)
	}
	return report.Steps[0].Reason
}

func TestADiskThatFailsStopsTheChangeNamedNotWiped(t *testing.T) {
	failing, fine := newDisk("sda", "sata"), newDisk("sdb", "sata")
	failing.fails = true
	why := notWiped(t, failing, fine)
	for _, want := range []string{
		"sda (Pretend SATA, 0 GB SSD, serial number S-sda): one overwrite with zeros, not wiped: dd: error writing '/dev/sda': Input/output error",
		"sdb (Pretend SATA, 0 GB SSD, serial number S-sdb): one overwrite with zeros, checked at 18 samples",
	} {
		if !strings.Contains(why, want) {
			t.Errorf("the report lacks %q: %s", want, why)
		}
	}
}

func TestADiskThatKeepsItsDataStopsTheChangeNamedNotWiped(t *testing.T) {
	keeping, fine := newDisk("nvme0n1", "nvme"), newDisk("sdb", "sata")
	keeping.format, keeping.keeps = true, true
	why := notWiped(t, keeping, fine)
	if want := "nvme0n1 (Pretend NVME, 0 GB NVMe, serial number S-nvme0n1): NVMe format, user-data erase, not wiped: 18 of 18 samples still hold what they held before"; !strings.Contains(why, want) {
		t.Errorf("the report lacks %q: %s", want, why)
	}
}

func TestADiskPastItsTimeStopsTheChangeNamedNotWiped(t *testing.T) {
	slow := newDisk("sda", "sata")
	slow.polls = 1 << 30
	f, m, _ := wipeFixture(t, slow)
	// Each look at the clock finds an hour gone.
	now := time.Now()
	f.machines.now = func() time.Time {
		now = now.Add(time.Hour)
		return now
	}
	p, err := f.engine.Preview(t.Context(), f.grace, WipeKind, wipeParameters(m))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.engine.Approve(t.Context(), p.ChangeID, f.grace, "123456", "testing"); err != nil {
		t.Fatal(err)
	}
	// A wipe that waited on the disk would run until this ends.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	report, err := f.engine.Start(ctx, p.ChangeID, f.grace)
	if err != nil {
		t.Fatal(err)
	}
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "one overwrite with zeros, not wiped: it did not finish within 1h0m1s") {
		t.Fatalf("wiping: %s, %+v", report.State, report.Steps)
	}
}

func TestAWipeSaysWhereItStandsAndARetryPicksItUp(t *testing.T) {
	disk := newDisk("sda", "sata")
	f, m, image := wipeFixture(t, disk)
	image.hold = make(chan struct{})
	p, err := f.engine.Preview(t.Context(), f.grace, WipeKind, wipeParameters(m))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.engine.Approve(t.Context(), p.ChangeID, f.grace, "123456", "testing"); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan changes.Report, 1)
	go func() {
		report, _ := f.engine.Start(ctx, p.ChangeID, f.grace)
		done <- report
	}()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		r, err := f.engine.Report(t.Context(), p.ChangeID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(r.Steps[0].Progress, "sda: one overwrite with zeros, running, 0%") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the step says %q", r.Steps[0].Progress)
		}
	}
	stop() // Lanvoy stops while the image wipes on.
	if report := <-done; report.State != changes.Interrupted {
		t.Fatalf("the change is %s: %+v", report.State, report.Steps)
	}
	if n := f.count(t, "SELECT count(*) FROM live.wipes"); n != 1 {
		t.Errorf("%d wipes recorded", n)
	}
	image.mu.Lock()
	started := image.started
	image.mu.Unlock()
	if power := f.machinePower(t, m); power != management.PowerOn {
		t.Errorf("Lanvoy stopping left the machine %s, its wipe ended", power)
	}
	machineStarts := len(image.starts())
	close(image.hold)
	report, err := f.engine.Retry(t.Context(), p.ChangeID, f.grace)
	if err != nil {
		t.Fatal(err)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("retrying: %+v", report.Steps)
	}
	image.mu.Lock()
	defer image.mu.Unlock()
	if image.started != started || len(image.starts()) != machineStarts {
		t.Errorf("the retry started %d more wipes and the machine %d more times, rather than following the running wipe",
			image.started-started, len(image.starts())-machineStarts)
	}
}

func TestAWipeForgetsTheOperatingSystemAndItsAddresses(t *testing.T) {
	f, m, _ := wipeFixture(t, newDisk("sda", "sata"))
	plan := f.machines.addresses.(*fakeAddresses)
	if err := plan.Give(t.Context(), f.grace, netip.MustParseAddr("127.0.0.12"), m.ID, "eno1"); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`INSERT INTO live.machine_access (machine_id, username, private_key, host_key) VALUES ($1, 'lanvoy', '\x00', 'ssh-ed25519 AAAA')`,
		`UPDATE live.machines SET address = '127.0.0.12', host_name = 'web-1', distribution = 'debian', version = '13', state = 'built',
		                         virtualization = 'none', hardware = '{"memoryGiB": 64}' WHERE id = $1`,
	} {
		if _, err := f.db.Superuser.Exec(t.Context(), sql, m.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, report := f.previewAndRun(t, WipeKind, wipeParameters(m)); report.State != changes.Succeeded {
		t.Fatalf("wiping: %+v", report.Steps)
	}
	wiped, err := f.machines.Machine(t.Context(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if wiped.OSReached || wiped.Address != "" || wiped.HostName != "MX2041" || wiped.Distribution != "" || wiped.State != Observed || wiped.Management == nil ||
		wiped.Virtualization != "" || wiped.Hardware != nil {
		t.Errorf("the machine: %+v", wiped)
	}
	if !strings.Contains(fmt.Sprint(plan.entries()), "take back 127.0.0.12") {
		t.Errorf("the plan: %v", plan.entries())
	}
}

func TestWipingFromAUSBStickUsesTheStickUp(t *testing.T) {
	f, m, d := stickFixture(t)
	image := &wipeImage{uuid: m.Management.UUID, disks: []*pretendDisk{newDisk("nvme0n1", "nvme")}}
	f.machines.wipePoll = 10 * time.Millisecond
	k, settings := f.startStick(t, d)
	d.open = image.open
	p, err := f.machines.WipeParametersFor(t.Context(), m.ID, f.grace, 3)
	if err != nil {
		t.Fatal(err)
	}
	if p.Stick != k.ID || p.Address != k.Address {
		t.Fatalf("the wipe goes through stick %d at %s", p.Stick, p.Address)
	}
	preview, report := f.previewAndRun(t, WipeKind, p)
	if !strings.Contains(preview.Steps[0].Name, fmt.Sprintf("running from USB stick %d at %s", k.ID, k.Address)) {
		t.Errorf("the step: %s", preview.Steps[0].Name)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("wiping: %+v", report.Steps)
	}
	image.mu.Lock()
	switched := image.switched
	image.mu.Unlock()
	if !switched {
		t.Error("the image left the machine on")
	}
	if refusal, _ := f.machines.Announce(t.Context(), settings["token"]); !strings.Contains(refusal, "was used already") {
		t.Errorf("the stick, started again, gets %q", refusal)
	}
	if !strings.Contains(fmt.Sprint(f.machines.addresses.(*fakeAddresses).entries()), fmt.Sprintf("release %s from USB stick %d", k.Address, k.ID)) {
		t.Errorf("the plan: %v", f.machines.addresses.(*fakeAddresses).entries())
	}
	if events := f.stickEvents(t, k.ID); !strings.HasPrefix(events[len(events)-2], "used by the wipe of ") {
		t.Errorf("the history: %q", events)
	}
}

func TestAWipeThroughAStickChecksItsNetwork(t *testing.T) {
	f, m, d := stickFixture(t)
	f.startStick(t, d)
	plan := f.machines.addresses.(*fakeAddresses)
	plan.mu.Lock()
	sn := plan.subnets[3]
	sn.vlan = 20
	plan.subnets[3] = sn
	plan.mu.Unlock()
	p, err := f.machines.WipeParametersFor(t.Context(), m.ID, f.grace, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.Preview(t.Context(), f.grace, WipeKind, p); err == nil || !strings.Contains(err.Error(), "VLAN 20's") {
		t.Errorf("the preview gives %v", err)
	}
}

// machinePower reads a machine's power through its interface.
func (f *fixture) machinePower(t *testing.T, m Machine) string {
	t.Helper()
	power, err := f.machines.power(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	return power
}
