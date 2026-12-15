package requirements

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// system writes a stand-in for a machine's /proc and /sys under a folder:
// files by path, and links by path to their targets.
func system(t *testing.T, files, links map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for path, content := range files {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for path, target := range links {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, full); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func cpuinfo(n int) string {
	return strings.Repeat("processor\t: 0\nmodel name\t: QEMU Virtual CPU\n\n", n)
}

func TestTheLabsVirtualMachineFallsShortOfProduction(t *testing.T) {
	t.Parallel()
	// The lab's image: Btrfs, whose mount has numbers of its own, on a
	// virtual disk the system takes for one that rotates.
	root := system(t, map[string]string{
		"proc/cpuinfo": cpuinfo(2),
		"proc/meminfo": "MemTotal:        2014232 kB\nMemFree:         1000000 kB\n",
		"proc/self/mountinfo": "25 1 0:28 /@ / rw,relatime shared:1 - btrfs /dev/vda2 rw,ssd\n" +
			"30 25 0:29 / /tmp rw - tmpfs tmpfs rw\n",
		"sys/devices/pci0000:00/virtio2/block/vda/vda2/partition": "2\n",
		"sys/block/vda/size":             "16777216\n",
		"sys/block/vda/queue/rotational": "1\n",
	}, map[string]string{
		"sys/class/block/vda2": "../../devices/pci0000:00/virtio2/block/vda/vda2",
	})
	m, err := Measure(root)
	if err != nil {
		t.Fatal(err)
	}
	if m.Processors != 2 || m.Memory != 2014232*1024 || m.Disk != 8<<30 || m.SSD {
		t.Errorf("the machine measures %+v", m)
	}
	want := []string{
		"2 processors; production needs 4",
		"2 GB of memory; production needs 8 GB",
		"A disk of 8 GB; production needs 128 GB",
		"A disk that is not an SSD; production needs an SSD",
	}
	if got := Shortfalls(m); !slices.Equal(got, want) {
		t.Errorf("the shortfalls are %q, want %q", got, want)
	}
}

func TestAProductionMachineThroughADeviceMapperFallsShortOfNothing(t *testing.T) {
	t.Parallel()
	// An encrypted root on an NVMe disk: the mount's numbers lead to the
	// mapper, the mapper to the partition, the partition to its disk.
	root := system(t, map[string]string{
		"proc/cpuinfo":        cpuinfo(8),
		"proc/meminfo":        "MemTotal:        7960000 kB\n",
		"proc/self/mountinfo": "28 1 253:0 / / rw,relatime shared:1 - ext4 /dev/mapper/root rw\n",
		"sys/devices/virtual/block/dm-0/slaves/nvme0n1p3":               "",
		"sys/devices/pci0000:00/nvme/nvme0/nvme0n1/nvme0n1p3/partition": "3\n",
		"sys/block/nvme0n1/size":                                        "1000215216\n",
		"sys/block/nvme0n1/queue/rotational":                            "0\n",
	}, map[string]string{
		"sys/dev/block/253:0":       "../../devices/virtual/block/dm-0",
		"sys/class/block/nvme0n1p3": "../../devices/pci0000:00/nvme/nvme0/nvme0n1/nvme0n1p3",
	})
	m, err := Measure(root)
	if err != nil {
		t.Fatal(err)
	}
	if m.Processors != 8 || m.Disk != 1000215216*512 || !m.SSD {
		t.Errorf("the machine measures %+v", m)
	}
	// 7.6 GiB counts as the 8 GB the machine was sold with.
	if got := Shortfalls(m); len(got) != 0 {
		t.Errorf("a production machine falls short by %q", got)
	}
}

func TestAMachineWithoutARootDeviceIsNotMeasured(t *testing.T) {
	t.Parallel()
	root := system(t, map[string]string{
		"proc/cpuinfo":        cpuinfo(4),
		"proc/meminfo":        "MemTotal:        8000000 kB\n",
		"proc/self/mountinfo": "28 1 0:30 / / rw - overlay overlay rw\n",
	}, nil)
	if _, err := Measure(root); err == nil {
		t.Error("a root without a device measures")
	}
}

// flagger remembers the flag as the flags service would hold it.
type flagger struct {
	level   flags.Level
	message string
	raised  bool
}

func (f *flagger) Raise(_ context.Context, subject string, level flags.Level, message string) error {
	if subject != FlagSubject {
		return nil
	}
	f.level, f.message, f.raised = level, message, true
	return nil
}

func (f *flagger) Clear(_ context.Context, subject string) error {
	if subject == FlagSubject {
		f.raised = false
	}
	return nil
}

func TestTheMachineFlagsWhatFallsShortAndClearsItOnceNothingDoes(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"proc/cpuinfo":        cpuinfo(4),
		"proc/meminfo":        "MemTotal:        4000000 kB\n",
		"proc/self/mountinfo": "25 1 8:1 / / rw - ext4 /dev/sda1 rw\n",
		"sys/devices/ata/block/sda/sda1/partition": "1\n",
		"sys/block/sda/size":                       "250069680\n",
		"sys/block/sda/queue/rotational":           "0\n",
	}
	links := map[string]string{"sys/dev/block/8:1": "../../devices/ata/block/sda/sda1"}
	f := &flagger{}
	if err := Check(t.Context(), system(t, files, links), f); err != nil {
		t.Fatal(err)
	}
	if want := "The Lanvoy machine falls short of its production requirements. 4 GB of memory; production needs 8 GB. An evaluation can leave this flag."; !f.raised || f.level != flags.Attention || f.message != want {
		t.Errorf("the flag is %+v, want %q, for attention", f, want)
	}
	files["proc/meminfo"] = "MemTotal:        16000000 kB\n"
	if err := Check(t.Context(), system(t, files, links), f); err != nil || f.raised {
		t.Errorf("with the memory added the flag stays: %+v, %v", f, err)
	}
}
