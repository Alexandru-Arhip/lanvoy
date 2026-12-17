//go:build lab

// Package image holds the lab test of the Lanvoy machine image, which mkosi
// builds from the files beside it. See CONTRIBUTING.md.
package image

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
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

	"filippo.io/age"

	"github.com/Alexandru-Arhip/lanvoy/internal/labtest"
)

const (
	// address is lab-image's from DHCP, which lab/network.xml reserves.
	address = "192.168.150.13"

	// staticAddress is the one the test sets by hand at the console, outside
	// the lab's DHCP range.
	staticAddress = "192.168.150.20"

	// serialPort is where lab/image.xml puts the machine's first serial port.
	serialPort = "127.0.0.1:4555"

	// rootPartition is the GPT type of an x86-64 root partition, and
	// espPartition that of an EFI system partition.
	rootPartition = "4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709"
	espPartition  = "C12A7328-F81F-11D2-BA4B-00A0C93EC93B"
)

// TestLabImage boots the Lanvoy machine image as a company would, sets it up
// through its serial console, signs in over HTTPS, backs it up, updates it,
// checks that
// only HTTPS listens and that no login prompt appears, restarts it, checks
// that its first boot filled the disk, restores the backup onto a new machine,
// and boots it again without a TPM.
func TestLabImage(t *testing.T) {
	// What runs inside cannot be seen from outside, past the firewall: the
	// image holds no server to sign in with.
	for _, p := range imagePackages(t) {
		if slices.Contains(loginServers, p) {
			t.Errorf("the image holds %s", p)
		}
	}

	// The image lists only Lanvoy's repository, and trusts only its key.
	root := rootFileSystem(t)
	if got := root.list(t, "/etc/apt/sources.list.d"); !slices.Equal(got, []string{"lanvoy.sources"}) {
		t.Errorf("the image's apt sources are %v, want Lanvoy's alone", got)
	}
	if got := root.list(t, "/usr/share/keyrings"); !slices.Contains(got, "lanvoy-archive-keyring.pgp") {
		t.Errorf("the image's keyrings are %v, want Lanvoy's among them", got)
	}
	if got := root.list(t, "/etc/apt"); slices.Contains(got, "sources.list") || slices.Contains(got, "trusted.gpg") {
		t.Errorf("/etc/apt holds %v, want no other sources or trusted keys", got)
	}
	// Debian's keyring, which apt depends on, grants nothing: apt's global
	// trust is an empty folder.
	if trust := root.read(t, "/etc/apt/apt.conf.d/50lanvoy-trust"); !strings.Contains(trust, `Dir::Etc::TrustedParts "/etc/apt/trusted-by-nothing.gpg.d/";`) {
		t.Errorf("apt's trust reads:\n%s", trust)
	}
	if got := root.list(t, "/etc/apt/trusted-by-nothing.gpg.d"); len(got) != 0 {
		t.Errorf("apt's global trust holds %v, want nothing", got)
	}
	if sources := root.read(t, "/etc/apt/sources.list.d/lanvoy.sources"); !strings.Contains(sources, "URIs: http://192.168.150.1:8080/") ||
		!strings.Contains(sources, "Signed-By: /usr/share/keyrings/lanvoy-archive-keyring.pgp") {
		t.Errorf("the image's source reads:\n%s", sources)
	}

	repo := startRepository(t)
	d := labtest.NewDomain(t, "lanvoy-lab-image")
	console := boot(t, d)

	// The machine starts from the installer, which writes Lanvoy onto its
	// empty disk; it then starts from the disk.
	testInstaller(t, d, console)

	// The first boot prepares the machine and shows setup; nothing serves yet.
	console.WaitForWithin("This Lanvoy machine is not set up.", 3*time.Minute)
	console.WaitFor("- booting from the internal disk alone, every other medium turned off;")
	if labtest.Serves(t, address) {
		t.Error("Lanvoy answers over HTTPS before setup")
	}

	// An address set by hand at the console replaces the one DHCP gave,
	// before setup makes the certificate that names it.
	console.SetAddress(staticAddress+"/24", "192.168.150.1", "192.168.150.1")
	console.WaitFor("This machine's address is " + staticAddress + ".")

	// Setup at the serial console starts Lanvoy, with the certificate whose
	// fingerprint the console shows.
	grace := labtest.NewAdmin(staticAddress, "grace", "correct horse battery")
	recoveryKey, shownFingerprint := console.SetUp(grace)
	labtest.WaitForHTTPS(t, staticAddress)
	if served := labtest.ServedFingerprint(t, staticAddress); served != shownFingerprint {
		t.Errorf("Lanvoy serves the certificate %s, the console shows %s", served, shownFingerprint)
	}
	if named := labtest.ServedAddresses(t, staticAddress); !slices.Contains(named, staticAddress) || slices.Contains(named, address) {
		t.Errorf("the certificate names %v, want %s and not the address DHCP gave", named, staticAddress)
	}
	if labtest.Serves(t, address) {
		t.Errorf("Lanvoy still answers at %s, the address DHCP gave", address)
	}
	grace.SignIn(t)

	// Backups: the flag says Lanvoy is not backed up until a destination is
	// set and a backup succeeds; the backup holds a real dump of the record
	// and the settings, encrypted to the recovery key, with the checksum the
	// history keeps.
	// The lab's machine falls short of production in all it measures: one
	// flag says so, beside the backups'.
	machine, others := requirementsFlag(grace.Flags(t))
	if len(others) != 1 || !strings.Contains(others[0].Message, "not backed up") {
		t.Errorf("the flags after setup are %+v, want Lanvoy not backed up", others)
	}
	for _, want := range []string{
		"2 processors; production needs 4", "2 GB of memory; production needs 8 GB",
		"A disk of 8 GB; production needs 128 GB", "A disk that is not an SSD",
	} {
		if machine == nil || machine.Level != "attention" || !strings.Contains(machine.Message, want) {
			t.Errorf("the machine's flag is %+v, want it to say %q", machine, want)
		}
	}
	storage := labtest.StartStorage(t)
	destination, _ := json.Marshal(map[string]string{
		"endpoint": storage.Endpoint, "bucket": storage.Bucket, "prefix": "lanvoy/",
		"accessKey": storage.AccessKey, "secretKey": storage.SecretKey, "authority": storage.Authority,
	})
	grace.RunChange(t, http.MethodPost, "/backups/destination", destination)
	if status, body := grace.Do(t, http.MethodPost, "/backups", nil); status != http.StatusAccepted {
		t.Fatalf("back up: %d %s", status, body)
	}
	first := waitForBackup(t, grace)
	checkBackup(t, storage, first, recoveryKey)
	if _, others := requirementsFlag(grace.Flags(t)); len(others) != 0 {
		t.Errorf("the flags after a backup are %+v, want the machine's alone", others)
	}

	testUpdates(t, repo, grace, console, staticAddress)
	testReplacement(t, grace, first)

	// Only HTTPS listens.
	if open := openPorts(t, staticAddress); !slices.Equal(open, []int{443}) {
		t.Errorf("the open TCP ports are %v, want 443 alone", open)
	}

	// A restart brings the console's address back, the one set by hand, and
	// Lanvoy with it.
	d.Virsh("reboot", d.Name)
	console.WaitForWithin("Open Lanvoy in a browser at:", 3*time.Minute)
	console.WaitFor("https://" + staticAddress)
	labtest.WaitForHTTPS(t, staticAddress)
	grace.SignIn(t)
	if loginPrompt.MatchString(console.Shown()) {
		t.Error("the serial port showed a login prompt")
	}
	console.End()

	// The first boot grew the root partition to fill the 8 GB disk.
	d.Stop()
	found := readDisk(t, d)
	if found.partition < 7<<30 || found.fileSystem < 7<<30 {
		t.Errorf("the root partition holds %d bytes and its file system %d, want both nearly all of the 8 GB disk", found.partition, found.fileSystem)
	}
	// Replacing Ada's name deleted the update snapshots taken before it, but
	// the one the machine runs from, after the update undone.
	if len(found.snapshots) > 1 {
		t.Errorf("the root file system keeps the snapshots %v, want the one in use at most", found.snapshots)
	}
	// The updates that succeeded kept what they wrote to the EFI system
	// partition, as a kernel would; undoing the broken one removed it.
	if !slices.Contains(found.bootFiles, "lanvoy-update-0.1.1") || !slices.Contains(found.bootFiles, "lanvoy-update-0.2.0") ||
		slices.Contains(found.bootFiles, "lanvoy-update-0.1.2") {
		t.Errorf("the EFI system partition holds %v, want the files of 0.1.1 and 0.2.0, and not that of 0.1.2", found.bootFiles)
	}

	// A new machine, from the image and with a new TPM, restored from the
	// backup at its serial console: the record, the secrets and the
	// certificate come back, and the data key is sealed to the new TPM, so
	// Grace signs in as before, after a restart too. It keeps the address
	// DHCP gives it.
	grace = grace.At(address)
	for _, command := range []string{"image-down", "image-up"} {
		if out, err := exec.CommandContext(t.Context(), "../lab/lab.sh", command).CombinedOutput(); err != nil {
			t.Fatalf("lab.sh %s: %v %s", command, err, out)
		}
	}
	console = boot(t, d)
	console.RestoreFromBackup(storage, "lanvoy/", recoveryKey)
	console.WaitForWithin("Open Lanvoy in a browser at:", 2*time.Minute)
	labtest.WaitForHTTPS(t, address)
	if served := labtest.ServedFingerprint(t, address); served != shownFingerprint {
		t.Errorf("the restored machine serves the certificate %s, want the backup's %s", served, shownFingerprint)
	}
	grace.SignIn(t)
	// The restore starts the consoles again, so the address may show twice
	// before the restart: only what shows once Lanvoy stopped answering
	// comes from the new boot.
	d.Virsh("reboot", d.Name)
	for deadline := time.Now().Add(2 * time.Minute); labtest.Serves(t, address); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the restored machine still answers 2 minutes after it was told to restart")
		}
	}
	console.Forget()
	console.WaitForWithin("Open Lanvoy in a browser at:", 3*time.Minute)
	labtest.WaitForHTTPS(t, address)
	grace.SignIn(t)
	console.End()
	d.Stop()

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

// requirementsFlag picks the flag on the Lanvoy machine falling short of
// production out of list, and returns the others.
func requirementsFlag(list []labtest.Flag) (*labtest.Flag, []labtest.Flag) {
	var machine *labtest.Flag
	var others []labtest.Flag
	for i := range list {
		if list[i].Subject == "lanvoy machine" {
			machine = &list[i]
			continue
		}
		others = append(others, list[i])
	}
	return machine, others
}

// backup is a backup, as the API lists it.
type backup struct {
	Object    string
	Succeeded bool
	Size      int64
	SHA256    string `json:"sha256"`
	Reason    string
}

// waitForBackup waits up to two minutes for the first backup to end.
func waitForBackup(t *testing.T, a *labtest.Admin) backup {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		var listing struct{ Backups []backup }
		a.Get(t, "/backups", &listing)
		if len(listing.Backups) > 0 {
			b := listing.Backups[0]
			if !b.Succeeded {
				t.Fatalf("the backup failed: %s", b.Reason)
			}
			return b
		}
		if time.Now().After(deadline) {
			t.Fatal("no backup ended within two minutes")
		}
		time.Sleep(2 * time.Second)
	}
}

// checkBackup reads the backup from the storage, checks it against the
// checksum the history keeps, and opens it with the recovery key.
func checkBackup(t *testing.T, storage *labtest.Storage, b backup, recoveryKey string) {
	t.Helper()
	stored := storage.Object(t, b.Object)
	sum := sha256.Sum256(stored)
	if hex.EncodeToString(sum[:]) != b.SHA256 || int64(len(stored)) != b.Size {
		t.Errorf("the storage holds %d bytes with SHA-256 %x; the history says %d and %s", len(stored), sum, b.Size, b.SHA256)
	}
	identity, err := age.ParseX25519Identity(recoveryKey)
	if err != nil {
		t.Fatalf("read the recovery key: %v", err)
	}
	r, err := age.Decrypt(bytes.NewReader(stored), identity)
	if err != nil {
		t.Fatalf("open the backup with the recovery key: %v", err)
	}
	files := map[string][]byte{}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read the backup's archive: %v", err)
		}
		files[h.Name], _ = io.ReadAll(tr)
	}
	// PGDMP starts pg_dump's archive format.
	if !bytes.HasPrefix(files["record.dump"], []byte("PGDMP")) || !bytes.Contains(files["lanvoy.env"], []byte("LANVOY_LISTEN")) ||
		!bytes.Contains(files["backup.json"], []byte(`"format": 1`)) {
		t.Errorf("the backup holds %d bytes of dump, settings %q and meta %q", len(files["record.dump"]), files["lanvoy.env"], files["backup.json"])
	}
}

// fileSystem holds files of the image's root file system, read out of
// bin/image without booting it.
type fileSystem string

// rootFileSystem copies the image's root partition out, checks that it is
// Btrfs, and extracts the apt configuration and keyrings from it with
// btrfs restore, in the tools' container.
func rootFileSystem(t *testing.T) fileSystem {
	t.Helper()
	const image = "../bin/image/lanvoy.raw"
	out, err := exec.CommandContext(t.Context(), "sfdisk", "--json", image).Output()
	if err != nil {
		t.Fatalf("read the image's partitions: %v", err)
	}
	var table struct {
		PartitionTable struct {
			SectorSize int64 `json:"sectorsize"`
			Partitions []struct {
				Type        string
				Start, Size int64
			}
		}
	}
	if err := json.Unmarshal(out, &table); err != nil {
		t.Fatalf("read the image's partitions: %v", err)
	}
	dir := t.TempDir()
	partition := filepath.Join(dir, "root.img")
	found := false
	for _, p := range table.PartitionTable.Partitions {
		if !strings.EqualFold(p.Type, rootPartition) {
			continue
		}
		src, err := os.Open(image)
		if err != nil {
			t.Fatalf("open the image: %v", err)
		}
		defer func() { _ = src.Close() }()
		dst, err := os.Create(partition)
		if err != nil {
			t.Fatalf("copy the root partition: %v", err)
		}
		sector := table.PartitionTable.SectorSize
		if _, err := io.Copy(dst, io.NewSectionReader(src, p.Start*sector, p.Size*sector)); err != nil {
			t.Fatalf("copy the root partition: %v", err)
		}
		_ = dst.Close()
		found = true
	}
	if !found {
		t.Fatal("the image has no root partition")
	}
	if kind, err := exec.CommandContext(t.Context(), "blkid", "-p", "-o", "value", "-s", "TYPE", partition).Output(); err != nil ||
		strings.TrimSpace(string(kind)) != "btrfs" {
		t.Errorf("the root file system is %q, %v; want Btrfs", kind, err)
	}
	files := filepath.Join(dir, "files")
	if err := os.Mkdir(files, 0o750); err != nil {
		t.Fatalf("make a folder: %v", err)
	}
	user := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	if out, err := exec.CommandContext(t.Context(), "docker", "run", "--rm", "--user", user, "--volume", dir+":/work", "lanvoy-image-tools",
		"btrfs", "restore", "-i", "--path-regex", "^/(|etc(|/apt(|/.*))|usr(|/share(|/keyrings(|/.*))))$",
		"/work/root.img", "/work/files").CombinedOutput(); err != nil {
		t.Fatalf("read the root file system: %v %s", err, out)
	}
	return fileSystem(files)
}

// list names what a folder of the image holds.
func (fs fileSystem) list(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(string(fs), dir))
	if err != nil {
		t.Fatalf("list %s in the image: %v", dir, err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}

// read returns a file of the image.
func (fs fileSystem) read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(string(fs), path))
	if err != nil {
		t.Fatalf("read %s in the image: %v", path, err)
	}
	return string(data)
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

// disk is what a copy of the machine's disk shows.
type disk struct {
	// partition is the root partition's size, and fileSystem that of the
	// Btrfs file system in it.
	partition, fileSystem int64
	// bootFiles names what the top of the EFI system partition holds.
	bootFiles []string
	// snapshots names the update snapshots the root file system holds.
	snapshots []string
}

// readDisk reads the root partition and the EFI system partition from a copy
// of the machine's disk.
func readDisk(t *testing.T, d *labtest.Domain) disk {
	t.Helper()
	dir := t.TempDir()
	qcow2, raw := filepath.Join(dir, "disk.qcow2"), filepath.Join(dir, "disk.raw")
	d.Virsh("vol-download", "--pool", "lanvoy-lab", d.Name+".qcow2", qcow2)
	if out, err := exec.CommandContext(t.Context(), "qemu-img", "convert", "-f", "qcow2", "-O", "raw", qcow2, raw).CombinedOutput(); err != nil {
		t.Fatalf("convert the disk: %v %s", err, out)
	}
	_ = os.Remove(qcow2)
	out, err := exec.CommandContext(t.Context(), "sfdisk", "--json", raw).Output()
	if err != nil {
		t.Fatalf("read the partition table: %v", err)
	}
	var table struct {
		PartitionTable struct {
			SectorSize int64 `json:"sectorsize"`
			Partitions []struct {
				Type        string
				Start, Size int64
			}
		}
	}
	if err := json.Unmarshal(out, &table); err != nil {
		t.Fatalf("read the partition table: %v", err)
	}
	var found disk
	sector := table.PartitionTable.SectorSize
	for _, p := range table.PartitionTable.Partitions {
		switch {
		case strings.EqualFold(p.Type, rootPartition):
			// Btrfs keeps its superblock 64 KiB into the partition: its magic
			// at 0x40, the file system's size in bytes at 0x70.
			f, err := os.Open(raw)
			if err != nil {
				t.Fatalf("open the disk: %v", err)
			}
			super := make([]byte, 4096)
			_, err = f.ReadAt(super, p.Start*sector+0x10000)
			_ = f.Close()
			if err != nil {
				t.Fatalf("read the superblock: %v", err)
			}
			if string(super[0x40:0x48]) != "_BHRfS_M" {
				t.Fatal("the root partition holds no Btrfs file system")
			}
			found.partition = p.Size * sector
			found.fileSystem = int64(binary.LittleEndian.Uint64(super[0x70:0x78])) //nolint:gosec // A file system's size fits.
			// The root tree names each subvolume, the snapshots among them;
			// btrfs reads it from a copy of the partition, unmounted.
			out, err := exec.CommandContext(t.Context(), "docker", "run", "--rm", "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
				"--volume", dir+":/work", "lanvoy-image-tools", "sh", "-c", fmt.Sprintf(
					"dd if=/work/disk.raw of=/work/root.img bs=4M iflag=skip_bytes,count_bytes skip=%d count=%d conv=sparse status=none && "+
						"btrfs inspect-internal dump-tree -t root /work/root.img; status=$?; rm -f /work/root.img; exit $status",
					p.Start*sector, p.Size*sector)).CombinedOutput()
			if err != nil {
				t.Fatalf("read the root file system's subvolumes: %v %s", err, out)
			}
			for line := range strings.Lines(string(out)) {
				if _, name, ok := strings.Cut(line, "root ref key "); ok && strings.Contains(name, "-before-") {
					_, name, _ = strings.Cut(name, " name ")
					if name = strings.TrimSpace(name); !slices.Contains(found.snapshots, name) {
						found.snapshots = append(found.snapshots, name)
					}
				}
			}
		case strings.EqualFold(p.Type, espPartition):
			out, err := exec.CommandContext(t.Context(), "docker", "run", "--rm", "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
				"--volume", dir+":/work:ro", "lanvoy-image-tools", "mdir", "-b", "-i", fmt.Sprintf("/work/disk.raw@@%d", p.Start*sector), "::/").CombinedOutput()
			if err != nil {
				t.Fatalf("list the EFI system partition: %v %s", err, out)
			}
			for _, line := range strings.Fields(string(out)) {
				found.bootFiles = append(found.bootFiles, strings.TrimSuffix(strings.TrimPrefix(line, "::/"), "/"))
			}
		}
	}
	if found.partition == 0 || found.bootFiles == nil {
		t.Fatalf("the disk lacks a root or an EFI system partition: %s", out)
	}
	return found
}
