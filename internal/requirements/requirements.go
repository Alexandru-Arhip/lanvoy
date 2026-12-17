// Package requirements measures the Lanvoy machine against the production
// tier of its requirements, as design/architecture.md describes under
// "Requirements": the processors it sees, its memory, and the disk that
// holds its root file system, by size and by whether it is an SSD.
package requirements

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// FlagSubject names the flag the Lanvoy machine raises while it falls short
// of production.
const FlagSubject = "lanvoy machine"

// Flagger raises and clears flags; the flags service is one.
type Flagger interface {
	Raise(ctx context.Context, subject string, level flags.Level, message string) error
	Clear(ctx context.Context, subject string) error
}

// Check measures the machine under root and raises one attention flag
// naming what falls short of production, or clears it when nothing does.
// An evaluation leaves the flag raised, or acknowledges it.
func Check(ctx context.Context, root string, f Flagger) error {
	m, err := Measure(root)
	if err != nil {
		return err
	}
	short := Shortfalls(m)
	if len(short) == 0 {
		return f.Clear(ctx, FlagSubject)
	}
	return f.Raise(ctx, FlagSubject, flags.Attention,
		"The Lanvoy machine falls short of its production requirements. "+strings.Join(short, ". ")+". An evaluation can leave this flag.")
}

// The production tier, and the least each measure counts as meeting it:
// firmware keeps part of the memory, and a disk sold as 128 GB holds a
// little less.
const (
	Processors = 4
	MemoryGB   = 8
	DiskGB     = 128

	memoryAtLeast = 7 << 30
	diskAtLeast   = 115 << 30
)

// Machine is what the Lanvoy machine has.
type Machine struct {
	Processors int
	Memory     int64 // Bytes, as the system counts them.
	Disk       int64 // Bytes, of the disk that holds the root file system.
	SSD        bool
}

// Base reads the processors and memory of the machine under root, from
// /proc, as an installer does before it has a disk to measure.
func Base(root string) (Machine, error) {
	var m Machine
	var err error
	if m.Processors, err = processors(root); err != nil {
		return Machine{}, err
	}
	if m.Memory, err = memory(root); err != nil {
		return Machine{}, err
	}
	return m, nil
}

// Measure reads the machine under root, "/" for the machine itself: its
// processors and memory from /proc, its disk from /sys.
func Measure(root string) (Machine, error) {
	m, err := Base(root)
	if err != nil {
		return Machine{}, err
	}
	disk, err := rootDisk(root)
	if err != nil {
		return Machine{}, err
	}
	sectors, err := readNumber(filepath.Join(root, "sys/block", disk, "size"))
	if err != nil {
		return Machine{}, fmt.Errorf("read the size of %s: %w", disk, err)
	}
	m.Disk = sectors * 512
	rotational, err := readNumber(filepath.Join(root, "sys/block", disk, "queue/rotational"))
	if err != nil {
		return Machine{}, fmt.Errorf("read whether %s rotates: %w", disk, err)
	}
	m.SSD = rotational == 0
	return m, nil
}

// Shortfalls says what m lacks for production, one sentence each, or
// nothing when it meets the tier.
func Shortfalls(m Machine) []string {
	return append(BaseShortfalls(m), DiskShortfalls(m.Disk, m.SSD)...)
}

// BaseShortfalls says what m's processors and memory lack for production.
func BaseShortfalls(m Machine) []string {
	var out []string
	if m.Processors < Processors {
		out = append(out, fmt.Sprintf("%d processors; production needs %d", m.Processors, Processors))
	}
	if m.Memory < memoryAtLeast {
		out = append(out, fmt.Sprintf("%d GB of memory; production needs %d GB", gigabytes(m.Memory), MemoryGB))
	}
	return out
}

// DiskShortfalls says what a disk of size bytes lacks for production.
func DiskShortfalls(size int64, ssd bool) []string {
	var out []string
	if size < diskAtLeast {
		out = append(out, fmt.Sprintf("A disk of %d GB; production needs %d GB", gigabytes(size), DiskGB))
	}
	if !ssd {
		out = append(out, "A disk that is not an SSD; production needs an SSD")
	}
	return out
}

// gigabytes rounds bytes to whole gigabytes, as a disk or memory is sold.
func gigabytes(bytes int64) int64 {
	return int64(math.Round(float64(bytes) / (1 << 30)))
}

func processors(root string) (int, error) {
	f, err := os.Open(filepath.Join(root, "proc/cpuinfo")) //nolint:gosec // The system's own file.
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	n := 0
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		if name, _, ok := strings.Cut(lines.Text(), ":"); ok && strings.TrimSpace(name) == "processor" {
			n++
		}
	}
	return n, lines.Err()
}

func memory(root string) (int64, error) {
	data, err := os.ReadFile(filepath.Join(root, "proc/meminfo")) //nolint:gosec // The system's own file.
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(data)) {
		if rest, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			fields := strings.Fields(rest)
			if len(fields) == 2 && fields[1] == "kB" {
				kb, err := strconv.ParseInt(fields[0], 10, 64)
				return kb * 1024, err
			}
		}
	}
	return 0, errors.New("the system does not say how much memory it has")
}

// rootDisk names the disk that holds the root file system: the device its
// mount comes from, through a device mapper to what lies under it, then the
// disk a partition belongs to.
func rootDisk(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, "proc/self/mountinfo")) //nolint:gosec // The system's own file.
	if err != nil {
		return "", err
	}
	source, numbers := "", ""
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) < 5 || fields[4] != "/" {
			continue
		}
		numbers = fields[2]
		_, after, ok := strings.Cut(line, " - ")
		if rest := strings.Fields(after); ok && len(rest) >= 2 {
			source = rest[1]
		}
	}
	// The device's numbers lead to it, unless the file system has numbers
	// of its own, as Btrfs does; its source then names it.
	path, err := filepath.EvalSymlinks(filepath.Join(root, "sys/dev/block", numbers))
	if err != nil {
		device, ok := strings.CutPrefix(source, "/dev/")
		if !ok {
			return "", fmt.Errorf("the root file system comes from %q, no device", source)
		}
		if path, err = filepath.EvalSymlinks(filepath.Join(root, "sys/class/block", filepath.Base(device))); err != nil {
			return "", fmt.Errorf("find the device %s: %w", device, err)
		}
	}
	for range 8 {
		if below, _ := os.ReadDir(filepath.Join(path, "slaves")); len(below) > 0 {
			if path, err = filepath.EvalSymlinks(filepath.Join(root, "sys/class/block", below[0].Name())); err != nil {
				return "", err
			}
			continue
		}
		if _, err := os.Stat(filepath.Join(path, "partition")); err == nil {
			return filepath.Base(filepath.Dir(path)), nil
		}
		return filepath.Base(path), nil
	}
	return "", fmt.Errorf("the devices under %s go too deep", source)
}

func readNumber(path string) (int64, error) {
	data, err := os.ReadFile(path) //nolint:gosec // The system's own file.
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
}
