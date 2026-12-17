// Package installer writes the Lanvoy machine image onto a disk the person
// picks, as design/architecture.md describes under "Installing": it checks
// the machine, lists the disks it could install onto, never the medium it
// started from, has the person type the chosen disk's name, writes the image
// and verifies it, then says what the firmware must be set to.
package installer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Label is the installer medium's volume name, by which it finds itself.
const Label = "LANVOY_INSTALL"

// secureBootVariable is UEFI's SecureBoot variable, in efivarfs: four bytes
// of attributes, then 1 when Secure Boot is on.
const secureBootVariable = "sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c"

// Disk is a disk the installer can write onto.
type Disk struct {
	Name        string // As the kernel names it, such as sda or nvme0n1.
	Size        int64  // Bytes.
	Model       string
	SSD         bool
	Removable   bool
	Partitioned bool // It holds partitions, which writing erases.
}

// HasTPM2 reports whether the machine under root has a TPM 2.0, which
// Lanvoy needs to run.
func HasTPM2(root string) bool {
	version, err := os.ReadFile(filepath.Join(root, "sys/class/tpm/tpm0/tpm_version_major")) //nolint:gosec // The system's own file.
	return err == nil && strings.TrimSpace(string(version)) == "2"
}

// SecureBoot reports whether the firmware under root has Secure Boot on.
func SecureBoot(root string) bool {
	value, err := os.ReadFile(filepath.Join(root, secureBootVariable)) //nolint:gosec // The system's own file.
	return err == nil && len(value) == 5 && value[4] == 1
}

// MediumDisk names the disk the installer started from: the one holding
// its volume, as a CD or a USB stick.
func MediumDisk(root string) (string, error) {
	path, err := filepath.EvalSymlinks(filepath.Join(root, "dev/disk/by-label", Label))
	if err != nil {
		return "", fmt.Errorf("find the installer's own medium: %w", err)
	}
	return wholeDisk(root, filepath.Base(path))
}

// wholeDisk names the disk a device belongs to: itself, or the disk a
// partition is on.
func wholeDisk(root, device string) (string, error) {
	path, err := filepath.EvalSymlinks(filepath.Join(root, "sys/class/block", device))
	if err != nil {
		return "", fmt.Errorf("find the device %s: %w", device, err)
	}
	if _, err := os.Stat(filepath.Join(path, "partition")); err == nil {
		return filepath.Base(filepath.Dir(path)), nil
	}
	return filepath.Base(path), nil
}

// notDisks are the kinds of block devices that hold no disk to install onto.
var notDisks = []string{"loop", "ram", "zram", "sr", "dm-", "md", "fd", "nbd"}

// Disks lists the disks under root that hold at least least bytes, but the
// medium the installer started from and any the system cannot write.
func Disks(root, medium string, least int64) ([]Disk, error) {
	entries, err := os.ReadDir(filepath.Join(root, "sys/block"))
	if err != nil {
		return nil, err
	}
	var out []Disk
	for _, e := range entries {
		name := e.Name()
		if name == medium || hasPrefix(name, notDisks) {
			continue
		}
		dir := filepath.Join(root, "sys/block", name)
		if readOnly, _ := number(filepath.Join(dir, "ro")); readOnly == 1 {
			continue
		}
		sectors, err := number(filepath.Join(dir, "size"))
		if err != nil {
			return nil, fmt.Errorf("read the size of %s: %w", name, err)
		}
		d := Disk{Name: name, Size: sectors * 512}
		if d.Size < least {
			continue
		}
		model, _ := os.ReadFile(filepath.Join(dir, "device/model")) //nolint:gosec // The system's own file.
		d.Model = strings.TrimSpace(string(model))
		rotational, _ := number(filepath.Join(dir, "queue/rotational"))
		d.SSD = rotational == 0
		removable, _ := number(filepath.Join(dir, "removable"))
		d.Removable = removable == 1
		d.Partitioned = partitioned(dir)
		out = append(out, d)
	}
	return out, nil
}

func hasPrefix(name string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// partitioned reports whether a disk's folder in /sys holds a partition.
func partitioned(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if _, err := os.Stat(filepath.Join(dir, e.Name(), "partition")); err == nil {
			return true
		}
	}
	return false
}

func number(path string) (int64, error) {
	data, err := os.ReadFile(path) //nolint:gosec // The system's own file.
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return 0, errors.New("no number in " + path)
	}
	return n, nil
}
