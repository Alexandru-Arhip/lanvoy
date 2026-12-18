//go:build lab && install

package machines

import (
	"context"
	"fmt"
	"image/png"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/install"
)

// lab-metal as a PC: an NVMe disk with a serial number, an onboard card
// named eno1, a screen, and no management interface, so a USB stick is the
// only way in. The test follows a person's flow from the stick's download,
// and keeps what lab-metal's serial port and screen show, since a PC keeps
// neither. See CONTRIBUTING.md.

const (
	// labMetalSerial is where lab-metal's serial port listens, as lab.sh
	// defines it; ipmi_sim's serial-over-LAN holds it while it runs.
	labMetalSerial = "127.0.0.1:9016"
	// labPCDisk is the serial number of lab-metal's NVMe disk as a PC.
	labPCDisk = "LANVOYPCNVME0001"
)

// labMetalWithoutInterfaces stops lab-metal's Redfish and IPMI interfaces,
// as a PC has none, which also leaves its serial port to the test. They
// start again when the test ends.
func labMetalWithoutInterfaces(t *testing.T) {
	t.Helper()
	ctx := context.WithoutCancel(t.Context())
	containers := []string{"lanvoy-lab-bmc-lab-metal", "lanvoy-lab-ipmi-lab-metal"}
	for _, c := range containers {
		if out, err := exec.CommandContext(ctx, "docker", "stop", c).CombinedOutput(); err != nil {
			t.Fatalf("stop %s; run make lab-up: %v: %s", c, err, out)
		}
	}
	t.Cleanup(func() {
		for _, c := range containers {
			if out, err := exec.CommandContext(ctx, "docker", "start", c).CombinedOutput(); err != nil {
				t.Fatalf("start %s again; lab/lab.sh interfaces starts it: %v: %s", c, err, out)
			}
		}
		labMetalInterfaceAnswers(t)
	})
}

// labMetalAsAPC makes lab-metal, its stick on, a PC: its one disk an NVMe
// disk with a serial number, which Proxmox's installer finds by that number;
// its card Intel's e1000e, which many PCs carry on board, named eno1 by the
// ACPI index its firmware gives it; and a screen, on VNC at 127.0.0.1. As in
// labWipeDisks, the NVMe disk is a SATA one whose device QEMU makes NVMe,
// since libvirt has no NVMe bus. The fixture gives lab-metal its own
// definition back.
func labMetalAsAPC(t *testing.T) {
	t.Helper()
	disk := virshOut(t, "vol-path", "--pool", "lanvoy-lab", "lanvoy-lab-metal.qcow2")
	changed := domain(t, "dumpxml", "lanvoy-lab-metal")
	// The virtio disk goes whole, with the PCI address libvirt gave it.
	target := strings.Index(changed, "<target dev='vda' bus='virtio'/>")
	if target < 0 {
		t.Fatalf("lab-metal's definition has no virtio disk vda:\n%s", changed)
	}
	start := strings.LastIndex(changed[:target], "<disk ")
	end := strings.Index(changed[target:], "</disk>")
	if start < 0 || end < 0 {
		t.Fatalf("lab-metal's definition holds vda outside a disk:\n%s", changed)
	}
	changed = changed[:start] + `<disk type='file' device='disk'>
      <driver name='qemu' type='qcow2' discard='unmap'/>
      <source file='` + disk + `'/>
      <target dev='sdc' bus='sata'/>
      <serial>` + labPCDisk + `</serial>
      <boot order='2'/>
      <alias name='ua-nvme'/>
    </disk>` + changed[target+end+len("</disk>"):]
	for _, edit := range [][2]string{
		{"<domain type='kvm'>", "<domain type='kvm' xmlns:qemu='http://libvirt.org/schemas/domain/qemu/1.0'>"},
		{"<model type='virtio'/>", "<model type='e1000e'/>\n      <acpi index='1'/>"},
		{"</devices>", `  <graphics type='vnc' listen='127.0.0.1' autoport='yes'/>
    <video>
      <model type='vga'/>
    </video>
  </devices>`},
		{"</domain>", `  <qemu:override>
    <qemu:device alias='ua-nvme'>
      <qemu:frontend>
        <qemu:property name='driver' type='string' value='nvme'/>
        <qemu:property name='bus' type='remove'/>
        <qemu:property name='unit' type='remove'/>
      </qemu:frontend>
    </qemu:device>
  </qemu:override>
</domain>`},
	} {
		if n := strings.Count(changed, edit[0]); n != 1 {
			t.Fatalf("lab-metal's definition holds %q %d times, not once", edit[0], n)
		}
		changed = strings.Replace(changed, edit[0], edit[1], 1)
	}
	definition := filepath.Join(t.TempDir(), "lab-metal-pc.xml")
	if err := os.WriteFile(definition, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	virsh(t, "define", definition)
}

// labWatch keeps what lab-metal shows while a test runs, in .dev/lab-pc,
// which the next run empties: all its serial port carries, in serial.log,
// and pictures of its screen, taken when the test asks and when it fails.
type labWatch struct {
	t      *testing.T
	dir    string
	mu     sync.Mutex
	serial []byte
	log    *os.File
}

// labWatchMetal starts keeping what lab-metal shows. Its serial port listens
// only while lab-metal runs, so the watch connects again each time
// lab-metal starts; its firmware waits 15 seconds before it starts anything.
func labWatchMetal(t *testing.T) *labWatch {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", ".dev", "lab-pc"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(dir, "serial.log"))
	if err != nil {
		t.Fatal(err)
	}
	w := &labWatch{t: t, dir: dir, log: log}
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", labMetalSerial)
			if err != nil {
				select {
				case <-ctx.Done():
				case <-time.After(200 * time.Millisecond):
				}
				continue
			}
			stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
			_, _ = io.Copy(w, conn)
			stop()
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		_ = log.Close()
		t.Logf("what lab-metal showed is in %s", dir)
	})
	t.Cleanup(func() {
		if t.Failed() {
			w.screen("failed")
			t.Logf("lab-metal's serial port, its last lines:\n%s", w.tail(80))
		}
	})
	return w
}

func (w *labWatch) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.serial = append(w.serial, b...)
	return w.log.Write(b)
}

// terminalCodes are what a terminal reads as moves and colors, not text.
var terminalCodes = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]|\x1b[()][A-Z0-9]|\r`)

// tail returns the last n lines the serial port carried, as text.
func (w *labWatch) tail(n int) string {
	w.mu.Lock()
	text := terminalCodes.ReplaceAllString(string(w.serial), "")
	w.mu.Unlock()
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// screen keeps a picture of lab-metal's screen as name, and logs where. A
// screen lab-metal off does not have is only logged.
func (w *labWatch) screen(name string) {
	w.t.Helper()
	path, err := w.shoot(name)
	if err != nil {
		w.t.Logf("no picture of lab-metal's screen as %s: %v", name, err)
		return
	}
	w.t.Logf("lab-metal's screen: %s", path)
}

// shoot keeps a picture of lab-metal's screen as name, a PNG or a PPM, as
// libvirt gives it, and returns its path.
func (w *labWatch) shoot(name string) (string, error) {
	file := filepath.Join(w.dir, name)
	out, err := exec.CommandContext(context.WithoutCancel(w.t.Context()), "virsh", "--connect", "qemu:///system",
		"screenshot", "lanvoy-lab-metal", "--file", file).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	extension := ".ppm"
	if strings.Contains(string(out), "image/png") {
		extension = ".png"
	}
	if err := os.Rename(file, file+extension); err != nil {
		return "", err
	}
	return file + extension, nil
}

// every keeps a picture of lab-metal's screen every period, named after name
// and the seconds since, until the returned function, which lists them, is
// called.
func (w *labWatch) every(period time.Duration, name string) func() []string {
	ctx, cancel := context.WithCancel(context.WithoutCancel(w.t.Context()))
	done := make(chan struct{})
	var pictures []string
	go func() {
		defer close(done)
		began := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(period):
			}
			if path, err := w.shoot(fmt.Sprintf("%s-%04ds", name, int(time.Since(began).Seconds()))); err == nil {
				pictures = append(pictures, path)
			}
		}
	}()
	return func() []string {
		cancel()
		<-done
		return pictures
	}
}

// labScreenLines is how many lines of text a picture of lab-metal's screen
// shows at least once the installer writes its messages there: Proxmox's
// scroll after about 24. A screen left at GRUB's "Loading initial ramdisk
// ..." shows 3 at most, the boot image's 6.
const labScreenLines = 12

// textLines counts the lines of text a picture of a text screen shows: the
// runs of pixel rows holding anything brighter than its dark background.
// GRUB's menu, whose frame runs down the screen, counts as one.
func textLines(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	img, err := png.Decode(f)
	if err != nil {
		return 0, fmt.Errorf("%s: the check reads PNG pictures: %w", filepath.Base(path), err)
	}
	b := img.Bounds()
	lines, inLine := 0, false
	for y := b.Min.Y; y < b.Max.Y; y++ {
		lit := false
		for x := b.Min.X; x < b.Max.X && !lit; x++ {
			r, g, bl, _ := img.At(x, y).RGBA()
			lit = r+g+bl > 3*0x4000
		}
		if lit && !inLine {
			lines++
		}
		inLine = lit
	}
	return lines, nil
}

// labPCStick makes a stick, downloads its image as the person who made it,
// writes it onto lab-metal's stick, as dd writes one, and starts lab-metal
// from it; it returns the stick once Lanvoy has read lab-metal through it.
func labPCStick(t *testing.T, svc *Service, grace int64, w *labWatch, round string) Stick {
	t.Helper()
	ctx := t.Context()
	k, err := svc.MakeStick(ctx, grace, 2)
	if err != nil {
		t.Fatal(err)
	}
	labStartFrom(t, labDownload(t, svc, grace, k))
	began := time.Now()
	for {
		if k, err = svc.Stick(ctx, k.ID); err != nil {
			t.Fatal(err)
		}
		if k.Machine != 0 {
			break
		}
		if time.Since(began) > 10*time.Minute {
			t.Fatalf("Lanvoy did not read lab-metal through stick %d; its history: %q", k.ID, labStickEvents(t, svc, k))
		}
		time.Sleep(5 * time.Second)
	}
	t.Logf("stick %d: lab-metal read through it %s after its start", k.ID, time.Since(began).Round(time.Second))
	w.screen(round + "-read")
	return k
}

// labPCInstall installs Proxmox VE as name over the stick waiting on
// lab-metal, onto its NVMe disk, which holds a system or is empty, and
// checks the system installed.
func labPCInstall(t *testing.T, svc *Service, engine *changes.Engine, grace int64, w *labWatch, k Stick, name string, holds bool) {
	t.Helper()
	ctx := t.Context()
	params, err := svc.InstallParametersFor(ctx, k.Machine, grace, "proxmox-ve-9", "nvme0n1", "", name, 2, install.NoSubscription)
	if err != nil {
		t.Fatal(err)
	}
	if params.Stick != k.ID || params.Address != k.Address {
		t.Fatalf("the installation goes over stick %d at %s, not stick %d at %s", params.Stick, params.Address, k.ID, k.Address)
	}
	pictures := w.every(15*time.Second, name)
	p, report := labStep(t, svc, engine, grace, InstallKind, params)
	taken := pictures()
	w.screen(name)
	// From the stick, the screen is the installer's main console: its
	// messages fill the screen at some point, as they did not on the PC.
	most, counts := 0, make([]string, 0, len(taken))
	for _, path := range taken {
		n, err := textLines(path)
		if err != nil {
			t.Fatal(err)
		}
		most = max(most, n)
		counts = append(counts, fmt.Sprintf("%s %d", strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)), n))
	}
	t.Logf("%s: lines of text on the screen: %s", name, strings.Join(counts, ", "))
	if most < labScreenLines {
		t.Errorf("%s: the screen showed at most %d lines of text in %d pictures while the installation ran, not the installer's messages", name, most, len(taken))
	}
	// An empty disk is confirmed through the boot image; a disk that holds
	// a system needs approval to be erased.
	empty := strings.Contains(p.Steps[0].Name, "running from USB stick") && strings.Contains(p.Steps[0].Name, "still empty")
	if empty == holds || holds && len(p.ApprovalReasons) == 0 {
		t.Errorf("%s: steps %+v, approval %v", name, p.Steps, p.ApprovalReasons)
	}
	if report.State != changes.Succeeded {
		for _, s := range report.Steps {
			t.Logf("%s: %s: %s %s", name, s.Name, s.Result, s.Reason)
		}
		t.Fatalf("installing Proxmox VE as %s over stick %d failed", name, k.ID)
	}
	built, err := svc.Machine(ctx, k.Machine)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %s %s at %s, products %v", name, built.Distribution, built.Version, built.Address, built.Products)
	if built.State != Built || built.HostName != name || built.Address != k.Address.String() ||
		!strings.Contains(listed(describe(built.Products, func(p Product) string { return p.Name })), "Proxmox VE") {
		t.Errorf("%s: the machine is %+v", name, built)
	}
	// The answer's disk filter found the NVMe disk by its serial number, and
	// its network filter found eno1, since the system answers at its address.
	out, err := svc.runAsLanvoy(ctx, built, "sudo -n zpool status -P rpool", nil)
	t.Logf("%s: its pool:\n%s", name, out)
	if err != nil || !strings.Contains(string(out), "nvme") {
		t.Errorf("%s: rpool is not on the NVMe disk: %v", name, err)
	}
	labPCSerialConsole(t, svc, built)
	out, _ = svc.runAsLanvoy(ctx, built, "cat /etc/network/interfaces; sudo -n sh -c 'mokutil --sb-state 2>/dev/null || "+
		"od -An -tu1 -j4 -N1 /sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c'", nil)
	t.Logf("%s: its network, and Secure Boot (1 for on):\n%s", name, out)
}

// labPCSerialConsole checks that the installed system's main console is the
// serial port, whatever the installer's was. Its first start keeps the
// command line the installer wrote, since Lanvoy's finish script runs during
// it, so the check restarts it.
func labPCSerialConsole(t *testing.T, svc *Service, m Machine) {
	t.Helper()
	ctx := t.Context()
	run := func(script string) string {
		out, err := svc.runAsLanvoy(ctx, m, script, nil)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	t.Logf("%s: its console settings:\n%s", m.HostName, run("grep -H console /etc/default/grub /etc/default/grub.d/*.cfg /etc/kernel/cmdline 2>/dev/null"))
	t.Logf("%s: its first start's command line: %s", m.HostName, run("cat /proc/cmdline"))
	boot := run("cat /proc/sys/kernel/random/boot_id")
	if boot == "" {
		t.Fatalf("%s: no boot ID", m.HostName)
	}
	_ = run("sudo -n systemctl --no-block reboot")
	began := time.Now()
	for again := ""; again == "" || again == boot; again = run("cat /proc/sys/kernel/random/boot_id") {
		if time.Since(began) > 5*time.Minute {
			t.Fatalf("%s did not come back within 5 minutes of its restart", m.HostName)
		}
		time.Sleep(5 * time.Second)
	}
	command := run("cat /proc/cmdline")
	consoles := regexp.MustCompile(`console=\S+`).FindAllString(command, -1)
	t.Logf("%s: restarted after %s, its command line: %s", m.HostName, time.Since(began).Round(time.Second), command)
	if len(consoles) == 0 || consoles[len(consoles)-1] != "console=ttyS0,115200" {
		t.Errorf("%s: its consoles, the last its main one: %v", m.HostName, consoles)
	}
}

func TestLabLabMetalAsAPCGetsProxmoxFromUSBSticks(t *testing.T) {
	labMetalWithoutInterfaces(t)
	svc, engine, grace, plan := labLanvoy(t)
	labEmergencyKey(t, engine, grace)
	svc.installTimeout = 30 * time.Minute
	ctx := t.Context()
	uuid := domain(t, "domuuid", "lanvoy-lab-metal")
	labStickOn(t)
	labMetalAsAPC(t)
	w := labWatchMetal(t)

	// Lanvoy knows nothing of lab-metal: the stick brings it in, and Lanvoy
	// reads it through the boot image.
	first := labPCStick(t, svc, grace, w, "1")
	inspection, err := svc.Inspection(ctx, first.Machine)
	if err != nil || inspection == nil {
		t.Fatalf("inspection: %v, %v", inspection, err)
	}
	r := inspection.Report
	t.Logf("inspected: %+v, from %+v", r, r.Medium)
	if r.Reached != "eno1" {
		t.Fatalf("the boot image reached Lanvoy through %q, not eno1: this lab's QEMU and libvirt give the card no onboard name from its ACPI index", r.Reached)
	}
	if r.UUID != uuid || r.Medium == nil || !r.Medium.Stick || r.Medium.SizeBytes != 8<<30 || len(r.Disks) != 1 ||
		r.Disks[0].Name != "nvme0n1" || r.Disks[0].SerialNumber != labPCDisk || !r.Disks[0].Empty {
		t.Fatalf("stick %d started on machine %d, which reads %+v", first.ID, first.Machine, r)
	}

	// Proxmox VE installs over the stick onto the empty disk.
	labPCInstall(t, svc, engine, grace, w, first, "pc-pve", false)

	// Then again, from a new stick, over the Proxmox VE the first left, with
	// its ZFS pool rpool.
	second := labPCStick(t, svc, grace, w, "2")
	if second.Machine != first.Machine {
		t.Fatalf("stick %d started on machine %d, not %d", second.ID, second.Machine, first.Machine)
	}
	inspection, err = svc.Inspection(ctx, second.Machine)
	if err != nil || inspection == nil {
		t.Fatalf("inspection: %v, %v", inspection, err)
	}
	if d := inspection.Report.Disks; len(d) != 1 || d[0].Name != "nvme0n1" || d[0].Empty {
		t.Fatalf("the disk Proxmox VE is on reads %+v", d)
	}
	labPCInstall(t, svc, engine, grace, w, second, "pc-pve-again", true)
	t.Logf("the plan: %v", plan.entries())
}
