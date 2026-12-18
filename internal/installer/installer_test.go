package installer

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// machine is a stand-in for a machine's /sys, /proc and /dev under a folder.
type machine struct {
	t    *testing.T
	root string
}

func newMachine(t *testing.T) *machine {
	t.Helper()
	m := &machine{t: t, root: t.TempDir()}
	m.file("proc/cpuinfo", strings.Repeat("processor\t: 0\n\n", 2))
	m.file("proc/meminfo", "MemTotal:        4000000 kB\n")
	m.file("sys/class/tpm/tpm0/tpm_version_major", "2\n")
	// An SSD holding partitions, a 32 GB USB stick the installer started
	// from, a disk with nothing on it, a CD, a loop device and a disk the
	// system cannot write.
	m.disk("sda", 1000215216, "Samsung SSD 870", "0", "0", "sda1")
	m.disk("sdb", 62652416, "SanDisk 3.2Gen1", "1", "1", "sdb1")
	m.disk("vdb", 33554432, "", "1", "0", "")
	m.disk("sr0", 2097152, "QEMU DVD-ROM", "1", "1", "")
	m.disk("loop0", 4194304, "", "1", "0", "")
	m.disk("nvme0n1", 500118192, "Locked", "0", "0", "")
	m.file("sys/block/nvme0n1/ro", "1\n")
	m.file("dev/sdb1", "")
	m.link("dev/disk/by-label/"+Label, "../../sdb1")
	m.link("sys/class/block/sdb1", "../../devices/usb/sdb/sdb1")
	m.file("sys/devices/usb/sdb/sdb1/partition", "1\n")
	return m
}

func (m *machine) file(path, content string) {
	m.t.Helper()
	full := filepath.Join(m.root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		m.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		m.t.Fatal(err)
	}
}

func (m *machine) link(path, target string) {
	m.t.Helper()
	full := filepath.Join(m.root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		m.t.Fatal(err)
	}
	if err := os.Symlink(target, full); err != nil {
		m.t.Fatal(err)
	}
}

func (m *machine) disk(name string, sectors int, model, rotational, removable, partition string) {
	m.t.Helper()
	dir := "sys/block/" + name
	m.file(dir+"/size", strconv.Itoa(sectors)+"\n")
	m.file(dir+"/ro", "0\n")
	m.file(dir+"/queue/rotational", rotational+"\n")
	m.file(dir+"/removable", removable+"\n")
	if model != "" {
		m.file(dir+"/device/model", model+"  \n")
	}
	if partition != "" {
		m.file(dir+"/"+partition+"/partition", "1\n")
	}
}

// target makes /dev/name a file of size bytes, all 0xFF, which the run
// writes onto as onto a disk.
func (m *machine) target(name string, size int) string {
	m.t.Helper()
	path := filepath.Join(m.root, "dev", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		m.t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte{0xFF}, size), 0o600); err != nil {
		m.t.Fatal(err)
	}
	return path
}

// randomImage is an image's bytes with its description.
func randomImage(t *testing.T, size int) ([]byte, Image) {
	t.Helper()
	data := make([]byte, size)
	_, _ = rand.Read(data)
	sum := sha256.Sum256(data)
	return data, Image{Version: "0.1.0", Size: int64(size), SHA256: hex.EncodeToString(sum[:])}
}

// run is one installer run on m, with the person's typed lines.
type run struct {
	out       bytes.Buffer
	done      []string
	entries   []string
	restarted bool
	installed string // What the other console installed onto, if anything.
}

func (r *run) config(m *machine, data []byte, img Image, typed ...string) Config {
	return Config{
		Root: m.root, In: strings.NewReader(strings.Join(typed, "\n") + "\n"), Out: &r.out, Version: "0.1.0",
		Open: func() (io.ReadCloser, Image, error) { return io.NopCloser(bytes.NewReader(data)), img, nil },
		Claim: func() (string, func(), error) {
			return r.installed, func() {}, nil
		},
		Done:      func(disk string) error { r.done = append(r.done, disk); return nil },
		BootEntry: func(disk string) error { r.entries = append(r.entries, disk); return nil },
		Restart:   func() error { r.restarted = true; return nil },
	}
}

func TestTheDisksListedAreThoseLanvoyFitsOnButTheMedium(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	medium, err := MediumDisk(m.root)
	if err != nil || medium != "sdb" {
		t.Fatalf("the medium is %q, %v; want sdb, the USB stick's disk", medium, err)
	}
	disks, err := Disks(m.root, medium, 2<<30)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range disks {
		names = append(names, d.Name)
	}
	if !slices.Equal(names, []string{"sda", "vdb"}) {
		t.Errorf("the disks are %q, want sda and vdb", names)
	}
	if d := disks[0]; d.Size != 1000215216*512 || d.Model != "Samsung SSD 870" || !d.SSD || d.Removable || !d.Partitioned {
		t.Errorf("sda is %+v", d)
	}
	if d := disks[1]; d.SSD || d.Partitioned {
		t.Errorf("vdb is %+v", d)
	}
	// A disk smaller than the image is no choice.
	if disks, _ := Disks(m.root, medium, 20<<30); len(disks) != 1 {
		t.Errorf("for a 20 GB image the disks are %+v, want sda alone", disks)
	}
}

func TestTheChosenDiskGetsTheImageCheckedThenTheFirmwareSettings(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.file("sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c", "\x06\x00\x00\x00\x01")
	data, img := randomImage(t, 3<<20)
	disk := m.target("vdb", 8<<20)
	r := &run{}
	if err := Run(t.Context(), r.config(m, data, img, "sdb", "vdb", "")); err != nil {
		t.Fatal(err)
	}
	out := r.out.String()
	for _, want := range []string{
		"This machine falls short of production, which is enough for an evaluation:\n- 2 processors; production needs 4.\n- 4 GB of memory; production needs 8 GB.",
		fmt.Sprintf("  %-8s %6d GB  %-18s %s\n", "sda", 477, "Samsung SSD 870", "SSD, holds partitions"),
		fmt.Sprintf("  %-8s %6d GB  %-18s %s\n", "vdb", 16, "", "not an SSD, no partitions"),
		`No disk here is named "sdb". Type one of the names above.`,
		"vdb falls short of production, which is enough for an evaluation:\n- A disk of 16 GB; production needs 128 GB.\n- A disk that is not an SSD; production needs an SSD.\n",
		"Writing Lanvoy onto vdb.\n  10%\n", "  100%\n",
		"The disk holds the image, checked against its SHA-256.",
		"The firmware starts vdb first now.",
		"Lanvoy is installed on vdb.",
		"Secure Boot is on. Turn it off in the firmware",
		FirmwareSettings,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the installer does not say %q:\n%s", want, out)
		}
	}
	written, _ := os.ReadFile(disk)
	if !bytes.Equal(written[:len(data)], data) || !bytes.Equal(written[len(written)-tail:], make([]byte, tail)) {
		t.Error("the disk does not hold the image, or its end is not cleared")
	}
	if !slices.Equal(r.done, []string{"vdb"}) || !slices.Equal(r.entries, []string{"vdb"}) || !r.restarted {
		t.Errorf("done %q, boot entries %q, restarted %v", r.done, r.entries, r.restarted)
	}
}

func TestWithoutATPMTheInstallerWritesNothing(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	if err := os.Remove(filepath.Join(m.root, "sys/class/tpm/tpm0/tpm_version_major")); err != nil {
		t.Fatal(err)
	}
	data, img := randomImage(t, 1<<20)
	r := &run{}
	if err := Run(t.Context(), r.config(m, data, img, "")); err != nil {
		t.Fatal(err)
	}
	if out := r.out.String(); !strings.Contains(out, "This machine has no TPM 2.0, which Lanvoy needs") || strings.Contains(out, "The disks") || !r.restarted {
		t.Errorf("without a TPM the installer says:\n%s", out)
	}
}

func TestAnImageThatDiffersOnTheDiskIsNotTakenForInstalled(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	data, img := randomImage(t, 1<<20)
	img.SHA256 = strings.Repeat("0", 64)
	m.target("vdb", 4<<20)
	r := &run{}
	if err := Run(t.Context(), r.config(m, data, img, "vdb", "")); err != nil {
		t.Fatal(err)
	}
	if out := r.out.String(); !strings.Contains(out, "Writing Lanvoy failed: what the disk holds differs from the image") ||
		strings.Contains(out, "Lanvoy is installed") || len(r.done) != 0 || len(r.entries) != 0 {
		t.Errorf("a differing image ends with:\n%s", out)
	}
}

func TestTheOtherConsolesInstallIsNotWrittenAgain(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	data, img := randomImage(t, 1<<20)
	disk := m.target("vdb", 4<<20)
	r := &run{installed: "sda"}
	if err := Run(t.Context(), r.config(m, data, img, "vdb", "")); err != nil {
		t.Fatal(err)
	}
	if out := r.out.String(); !strings.Contains(out, "The installer on the other console installed Lanvoy onto sda.") ||
		!strings.Contains(out, "Lanvoy is installed on sda.") || strings.Contains(out, "Writing Lanvoy") {
		t.Errorf("after the other console's install the installer says:\n%s", out)
	}
	if written, _ := os.ReadFile(disk); written[0] != 0xFF {
		t.Error("the installer wrote vdb though the other console had installed")
	}
}

func TestADiskSmallerThanTheImageIsRefused(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	data, img := randomImage(t, 1<<20)
	path := m.target("vdb", 512<<10)
	err := Write(t.Context(), bytes.NewReader(data), img, path, nil)
	if err == nil || !strings.Contains(err.Error(), "the image needs") {
		t.Errorf("writing onto a disk too small: %v", err)
	}
	// An image shorter than its medium says is no install.
	if err := Write(t.Context(), bytes.NewReader(data[:100]), img, m.target("sda", 4<<20), nil); err == nil ||
		!strings.Contains(err.Error(), "the image holds 100 bytes") {
		t.Errorf("writing a short image: %v", err)
	}
}

func TestWhyTheInstallerStoppedStaysUntilEnter(t *testing.T) {
	in, typed := io.Pipe()
	var out bytes.Buffer
	done := make(chan struct{})
	go func() {
		Stopped(t.Context(), in, &out, errors.New("the disk went away"), time.Hour)
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("the message went before Enter was pressed")
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := io.WriteString(typed, "\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Enter did not start the installer again")
	}
	if want := "The installer stopped: the disk went away.\nPress Enter to start it again.\n"; !strings.Contains(out.String(), want) {
		t.Errorf("it showed %q", out.String())
	}

	// A console that gives no input keeps the message for the pause.
	began := time.Now()
	Stopped(t.Context(), strings.NewReader(""), io.Discard, errors.New("no input"), 300*time.Millisecond)
	if waited := time.Since(began); waited < 300*time.Millisecond {
		t.Errorf("without input, the message stayed %s", waited)
	}

	// Stopping the installer ends the wait at once.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	never, _ := io.Pipe()
	began = time.Now()
	Stopped(ctx, never, io.Discard, errors.New("stopped"), time.Hour)
	if waited := time.Since(began); waited > time.Second {
		t.Errorf("stopped, the installer still waited %s", waited)
	}
}
