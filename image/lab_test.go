//go:build lab

// Package image holds the lab test of the Lanvoy machine image, which mkosi
// builds from the files beside it. See CONTRIBUTING.md.
package image

import (
	"encoding/json"
	"net"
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

	"github.com/Alexandru-Arhip/lanvoy/internal/labtest"
)

const (
	// address is lab-image's, from lab/network.xml.
	address = "192.168.150.13"

	// serialPort is where lab/image.xml puts the machine's first serial port.
	serialPort = "127.0.0.1:4555"

	// rootPartition is the GPT type of an x86-64 root partition.
	rootPartition = "4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709"
)

// TestLabImage boots the Lanvoy machine image as a company would, sets it up
// through its serial console, signs in over HTTPS, checks that only HTTPS
// listens and that no login prompt appears, restarts it, checks that its
// first boot filled the disk, and boots it again without a TPM.
func TestLabImage(t *testing.T) {
	// What runs inside cannot be seen from outside, past the firewall: the
	// image holds no server to sign in with.
	for _, p := range imagePackages(t) {
		if slices.Contains(loginServers, p) {
			t.Errorf("the image holds %s", p)
		}
	}

	d := labtest.NewDomain(t, "lanvoy-lab-image")
	console := boot(t, d)

	// The first boot prepares the machine and shows setup; nothing serves yet.
	console.WaitForWithin("Set up this Lanvoy machine.", 3*time.Minute)
	if labtest.Serves(t, address) {
		t.Error("Lanvoy answers over HTTPS before setup")
	}

	// Setup at the serial console starts Lanvoy, with the certificate whose
	// fingerprint the console shows.
	grace := labtest.NewAdmin(address, "grace", "correct horse battery")
	_, shownFingerprint := console.SetUp(grace)
	labtest.WaitForHTTPS(t, address)
	if served := labtest.ServedFingerprint(t, address); served != shownFingerprint {
		t.Errorf("Lanvoy serves the certificate %s, the console shows %s", served, shownFingerprint)
	}
	grace.SignIn(t)

	// Only HTTPS listens.
	if open := openPorts(t, address); !slices.Equal(open, []int{443}) {
		t.Errorf("the open TCP ports are %v, want 443 alone", open)
	}

	// A restart brings the console's address back, and Lanvoy with it.
	d.Virsh("reboot", d.Name)
	console.WaitForWithin("Open Lanvoy in a browser at:", 3*time.Minute)
	labtest.WaitForHTTPS(t, address)
	grace.SignIn(t)
	if loginPrompt.MatchString(console.Shown()) {
		t.Error("the serial port showed a login prompt")
	}
	console.End()

	// The first boot grew the root partition to fill the 8 GB disk.
	d.Stop()
	if size := rootSize(t, d); size < 7<<30 {
		t.Errorf("the root partition holds %d bytes, want nearly all of the 8 GB disk", size)
	}

	// Without a TPM, the machine says why Lanvoy cannot run, and no console
	// starts.
	d.Redefine(labtest.WithoutTPM(d.Definition()))
	console = boot(t, d)
	console.WaitForWithin("Lanvoy needs a TPM 2.0", 3*time.Minute)
	time.Sleep(20 * time.Second)
	if shown := console.Shown(); strings.Contains(shown, "Open Lanvoy in a browser at:") || loginPrompt.MatchString(shown) {
		t.Error("a console started on a machine without a TPM")
	}
	console.End()
}

// loginServers are Debian's packages that let someone sign in over the
// network.
var loginServers = []string{"openssh-server", "dropbear", "dropbear-bin", "tinysshd", "telnetd", "inetutils-telnetd", "rsh-server"}

// imagePackages lists the packages in the image, from mkosi's manifest.
func imagePackages(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile("../bin/image/lanvoy.manifest")
	if err != nil {
		t.Fatalf("read the image's manifest: %v", err)
	}
	var manifest struct {
		Packages []struct{ Name string }
	}
	if err := json.Unmarshal(data, &manifest); err != nil || len(manifest.Packages) == 0 {
		t.Fatalf("read the image's manifest: %v, %d packages", err, len(manifest.Packages))
	}
	names := make([]string, len(manifest.Packages))
	for i, p := range manifest.Packages {
		names[i] = p.Name
	}
	return names
}

// loginPrompt is what agetty shows; Lanvoy's machine has none.
var loginPrompt = regexp.MustCompile(`(?m)login: *$`)

// boot starts the machine and connects to its serial port before it shows
// anything there.
func boot(t *testing.T, d *labtest.Domain) *labtest.Console {
	t.Helper()
	d.Start()
	deadline := time.Now().Add(30 * time.Second)
	for {
		conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", serialPort)
		if err == nil {
			// A serial terminal's Enter sends a carriage return.
			return labtest.NewConsole(t, conn, conn, "\r", conn.Close)
		}
		if time.Now().After(deadline) {
			t.Fatalf("reach the serial port at %s: %v", serialPort, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// openPorts lists the TCP ports open at host, trying every one at once in
// batches; a port the firewall drops counts as closed once its time is up.
func openPorts(t *testing.T, host string) []int {
	t.Helper()
	ports := make(chan int)
	var mu sync.Mutex
	var open []int
	var wg sync.WaitGroup
	for range 1000 {
		wg.Go(func() {
			dialer := &net.Dialer{Timeout: 700 * time.Millisecond}
			for port := range ports {
				conn, err := dialer.DialContext(t.Context(), "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
				if err == nil {
					_ = conn.Close()
					mu.Lock()
					open = append(open, port)
					mu.Unlock()
				}
			}
		})
	}
	for port := 1; port <= 65535; port++ {
		ports <- port
	}
	close(ports)
	wg.Wait()
	slices.Sort(open)
	return open
}

// rootSize returns the size of the root partition on the machine's disk,
// read from a copy of the disk.
func rootSize(t *testing.T, d *labtest.Domain) int64 {
	t.Helper()
	dir := t.TempDir()
	disk, raw := filepath.Join(dir, "disk.qcow2"), filepath.Join(dir, "disk.raw")
	d.Virsh("vol-download", "--pool", "lanvoy-lab", d.Name+".qcow2", disk)
	if out, err := exec.CommandContext(t.Context(), "qemu-img", "convert", "-f", "qcow2", "-O", "raw", disk, raw).CombinedOutput(); err != nil {
		t.Fatalf("convert the disk: %v %s", err, out)
	}
	_ = os.Remove(disk)
	out, err := exec.CommandContext(t.Context(), "sfdisk", "--json", raw).Output()
	if err != nil {
		t.Fatalf("read the partition table: %v", err)
	}
	var table struct {
		PartitionTable struct {
			SectorSize int64 `json:"sectorsize"`
			Partitions []struct {
				Type string
				Size int64
			}
		}
	}
	if err := json.Unmarshal(out, &table); err != nil {
		t.Fatalf("read the partition table: %v", err)
	}
	for _, p := range table.PartitionTable.Partitions {
		if strings.EqualFold(p.Type, rootPartition) {
			return p.Size * table.PartitionTable.SectorSize
		}
	}
	t.Fatalf("the disk has no root partition: %s", out)
	return 0
}
