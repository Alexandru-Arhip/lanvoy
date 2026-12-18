// Command lanvoy-installer installs the Lanvoy machine onto a disk, from the
// installer's medium, on the machine's screen and its first serial port, as
// design/architecture.md describes under "Installing". The installer's
// system starts it in place of a login prompt on each; the two share the
// right to write.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/Alexandru-Arhip/lanvoy/internal/installer"
)

// version is the installer's, which the build sets.
var version = "dev"

const (
	// medium is where the installer's medium is mounted, read only.
	medium = "/run/lanvoy-installer/medium"
	// lock is held by whichever console writes.
	lock = "/run/lanvoy-installer/lock"
	// done names the disk the installer wrote onto, for the other console.
	done = "/run/lanvoy-installer/done"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	err := installer.Run(ctx, installer.Config{
		Root: "/", In: os.Stdin, Out: os.Stdout, Version: version,
		Open: open, Claim: claim, Done: markDone, BootEntry: bootEntry, Restart: restart,
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Printf("\nThe installer stopped: %v.\nIt starts again in a moment.\n", err)
		time.Sleep(5 * time.Second)
		os.Exit(1)
	}
}

// open mounts the installer's medium, unless the other console did, and
// opens the image on it.
func open() (io.ReadCloser, installer.Image, error) {
	if err := os.MkdirAll(medium, 0o700); err != nil {
		return nil, installer.Image{}, err
	}
	description := filepath.Join(medium, "lanvoy-image.json")
	if _, err := os.Stat(description); err != nil {
		if err := waitForMedium(); err != nil {
			return nil, installer.Image{}, err
		}
		out, err := exec.CommandContext(context.Background(), "mount", "-o", "ro", "-t", "iso9660", //nolint:gosec // The medium's fixed label and folder.
			"/dev/disk/by-label/"+installer.Label, medium).CombinedOutput()
		if err != nil && !strings.Contains(string(out), "already mounted") {
			return nil, installer.Image{}, fmt.Errorf("mount the installer's medium: %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	data, err := os.ReadFile(description) //nolint:gosec // The medium's own file.
	if err != nil {
		return nil, installer.Image{}, err
	}
	var img installer.Image
	if err := json.Unmarshal(data, &img); err != nil {
		return nil, installer.Image{}, fmt.Errorf("read %s: %w", description, err)
	}
	f, err := os.Open(filepath.Join(medium, "lanvoy.raw.zst"))
	if err != nil {
		return nil, installer.Image{}, err
	}
	decoder, err := zstd.NewReader(f)
	if err != nil {
		_ = f.Close()
		return nil, installer.Image{}, err
	}
	return &image{decoder: decoder, file: f}, img, nil
}

// waitForMedium waits for the system to name the installer's medium by its
// label, which it does once it has read the CD or the USB stick; a slow
// stick takes a while.
func waitForMedium() error {
	link := "/dev/disk/by-label/" + installer.Label
	for i := 0; ; i++ {
		if _, err := os.Stat(link); err == nil {
			return nil
		}
		if i == 4 {
			fmt.Printf("Waiting for the installer's USB stick or disc to be read.\n")
		}
		if i == 240 {
			return errors.New("the installer's USB stick or disc was not found within two minutes. " +
				"Write the installer's ISO onto the stick whole, with an image writer such as dd or balenaEtcher: " +
				"a stick that holds it as a file, as Ventoy's do, is not read")
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// image is the medium's image, uncompressed as it is read.
type image struct {
	decoder *zstd.Decoder
	file    *os.File
}

func (i *image) Read(p []byte) (int, error) { return i.decoder.Read(p) }

func (i *image) Close() error {
	i.decoder.Close()
	return i.file.Close()
}

// claim waits for the right to write, then says which disk the other
// console installed onto, if it did.
func claim() (string, func(), error) {
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return "", nil, err
	}
	release := func() { _ = f.Close() }
	installed, err := os.ReadFile(done)
	if errors.Is(err, os.ErrNotExist) {
		return "", release, nil
	}
	if err != nil {
		release()
		return "", nil, err
	}
	return strings.TrimSpace(string(installed)), release, nil
}

func markDone(disk string) error {
	return os.WriteFile(done, []byte(disk+"\n"), 0o600)
}

// bootEntry adds a firmware boot entry for the image's EFI system partition,
// its first, which the firmware then starts first.
func bootEntry(disk string) error {
	out, err := exec.CommandContext(context.Background(), "efibootmgr", "--quiet", "--create", "--disk", "/dev/"+disk, "--part", "1", //nolint:gosec // A disk the system listed.
		"--label", "Lanvoy", "--loader", `\EFI\BOOT\BOOTX64.EFI`).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func restart() error {
	return exec.CommandContext(context.Background(), "systemctl", "reboot").Run()
}
