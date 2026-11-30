package boot

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// probeOutput is what probeScript prints for a server's disks: an NVMe disk
// with sanitize, one whose controller holds two namespaces, one with a
// format alone, a SATA disk with sanitize, one with block erase alone, one
// without, a SAS disk with sanitize, and a virtual disk.
const probeOutput = `--- disk nvme0n1 nvme
controller nvme0 1
--- id-ctrl
{"vid":5197,"oacs":23,"fna":4,"sanicap":3}
--- id-ns
{"nsze":1875385008,"flbas":0}
--- disk nvme1n1 nvme
controller nvme1 2
--- id-ctrl
{"oacs":6,"fna":4,"sanicap":3}
--- id-ns
{"flbas":33}
--- disk nvme2n1 nvme
controller nvme2 1
--- id-ctrl
{"oacs":2,"fna":0,"sanicap":0}
--- id-ns
{"flbas":1}
--- disk sda sata
--- hdparm
Commands/features:
	Enabled	Supported:
	   *	SANITIZE feature set
	   *	CRYPTO_SCRAMBLE_EXT command
	   *	BLOCK_ERASE_EXT command
--- disk sdb sata
--- hdparm
	   *	SANITIZE feature set
	   *	BLOCK_ERASE_EXT command
	   *	OVERWRITE_EXT command
--- disk sdc sata
--- hdparm
	   *	SMART feature set
--- disk sdd sas
--- sg_opcodes
  48      3             Sanitize, cryptographic erase
  48      2             Sanitize, block erase
--- disk vda virtio
`

func TestEachDiskGetsTheStrongestMethodItSupports(t *testing.T) {
	found := parseProbe(probeOutput)
	for name, want := range map[string]Method{
		"nvme0n1": SanitizeCrypto,
		// A sanitize would erase the controller's other namespace too.
		"nvme1n1": FormatCrypto,
		"nvme2n1": FormatUserData,
		"sda":     SanitizeCrypto,
		"sdb":     SanitizeBlock,
		"sdc":     Overwrite,
		"sdd":     SanitizeCrypto,
		"vda":     Overwrite,
	} {
		p := found[name]
		if p == nil {
			t.Errorf("%s was not read", name)
			continue
		}
		if got := p.choose(); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	if p := found["nvme1n1"]; p.controller != "nvme1" || p.formatIndex != 17 {
		t.Errorf("nvme1n1: controller %s, format %d", p.controller, p.formatIndex)
	}
}

func TestAnNVMeDiskWhoseFormatIsUnknownIsOverwritten(t *testing.T) {
	found := parseProbe("--- disk nvme0n1 nvme\ncontroller nvme0 1\n--- id-ctrl\n{\"oacs\":2,\"fna\":4,\"sanicap\":0}\n--- id-ns\n")
	if got := found["nvme0n1"].choose(); got != Overwrite {
		t.Errorf("an NVMe disk whose namespace format is unknown gets %s", got)
	}
}

func TestSamplesSpanTheDisk(t *testing.T) {
	const size = 960197124096
	samples := samplesOf(size)
	if len(samples) != 1002 {
		t.Fatalf("%d samples", len(samples))
	}
	first, last := samples[0], samples[len(samples)-1]
	if first.Offset != 0 || first.Length != 16<<20 || last.Offset+last.Length != size || last.Length != 16<<20 {
		t.Errorf("the ends: %+v, %+v", first, last)
	}
	for _, s := range samples[1 : len(samples)-1] {
		if s.Length != 1<<20 || s.Offset%(1<<20) != 0 || s.Offset < 16<<20 || s.Offset+s.Length > size-16<<20 {
			t.Fatalf("a sample out of place: %+v", s)
		}
	}
	if small := samplesOf(8 << 20); len(small) != 1 || small[0].Length != 8<<20 {
		t.Errorf("a small disk's samples: %+v", small)
	}
}

// diskMachine plays the image over a disk held in memory, for the samples
// script.
type diskMachine struct {
	sshconn.Machine
	disk    []byte
	scripts []string
	inputs  []string
}

func (m *diskMachine) Run(_ context.Context, script string, stdin []byte) ([]byte, error) {
	m.scripts, m.inputs = append(m.scripts, script), append(m.inputs, string(stdin))
	if !strings.Contains(script, "sha256sum") {
		return nil, nil
	}
	var out bytes.Buffer
	for _, line := range strings.Split(strings.TrimSpace(string(stdin)), "\n") {
		var offset, length int64
		if _, err := fmt.Sscan(line, &offset, &length); err != nil {
			return nil, err
		}
		sum := sha256.Sum256(m.disk[offset : offset+length])
		out.WriteString(strconv.FormatInt(offset, 10) + " " + hex.EncodeToString(sum[:]) + "\n")
	}
	return out.Bytes(), nil
}

func TestAWipedDiskReadsZerosOrOtherContentAtEverySample(t *testing.T) {
	disk := make([]byte, 64<<20)
	_, _ = rand.Read(disk[16<<20:])
	// The first 16 MiB hold zeros before the wipe, and after.
	m := &diskMachine{disk: disk}
	d := Disk{Name: "sda", SizeBytes: int64(len(disk))}
	before, err := ReadSamples(t.Context(), m, d)
	if err != nil {
		t.Fatal(err)
	}
	// An overwrite leaves zeros; a crypto erase, other content.
	clear(disk[:32<<20])
	_, _ = rand.Read(disk[32<<20:])
	after, err := ReadSamples(t.Context(), m, d)
	if err != nil {
		t.Fatal(err)
	}
	if left := Unerased(before, after); len(left) != 0 {
		t.Errorf("samples left as they were: %v", left)
	}
	// A stretch the wipe missed.
	copy(disk[40<<20:41<<20], bytes.Repeat([]byte{7}, 1<<20))
	before, _ = ReadSamples(t.Context(), m, d)
	after, _ = ReadSamples(t.Context(), m, d)
	if left := Unerased(before, after); len(left) == 0 {
		t.Error("a disk left as it was reads as wiped")
	}
}

func TestStartingAWipeKeepsItsSamplesAndStartsItsJob(t *testing.T) {
	m := &diskMachine{}
	w := Wiping{Disk: Disk{Name: "nvme0n1"}, Method: FormatUserData, Controller: "nvme0", LBAF: 2}
	before := []Sample{{Offset: 0, Length: 16, Sum: "ab"}}
	if err := StartWipe(t.Context(), m, w, before, "refused sanitize, crypto erase: 'Invalid Field'; then"); err != nil {
		t.Fatal(err)
	}
	if len(m.scripts) != 2 || m.inputs[0] != "0 16 ab\n" || m.inputs[1] != jobScript {
		t.Fatalf("the scripts: %q, their input: %q", m.scripts, m.inputs)
	}
	if !strings.Contains(m.scripts[1], `--unit="lanvoy-wipe-nvme0n1" /bin/sh "$dir/job.sh" 'nvme0n1' 'format-user' 'nvme0' '2' 'refused sanitize, crypto erase:  Invalid Field ; then'`) {
		t.Errorf("the start: %s", m.scripts[1])
	}
	if err := StartWipe(t.Context(), m, Wiping{Disk: Disk{Name: "sda;reboot"}, Method: Overwrite}, nil, ""); err == nil {
		t.Error("a name for a shell was taken")
	}
}

func TestTheWipeReadsEachDisksStatus(t *testing.T) {
	out := `--- disk nvme0n1
method=sanitize-crypto
note=
state=started
--- before
0 16777216 aa
--- sanitize
{
  "nvme0":{
    "sprog":32768,
    "sstat":{
      "global_erased":0,
      "no_cmplted_passes":0,
      "status":"(2) Sanitize in Progress"
    }
  }
}
--- disk nvme1n1
method=sanitize-block
note=
state=started
--- sanitize
{"nvme1":{"sprog":65535,"sstat":1}}
--- disk nvme2n1
method=sanitize-crypto
note=
state=started
--- sanitize
{"nvme2":{"sprog":0,"sstat":{"status":"(3) Sanitize Failed"}}}
--- disk sda
method=sanitize-crypto
note=
state=started
--- sanitize
Sanitize status:
    State:    SD2 Sanitize in progress
    Progress: 0x2000 (12%)
--- disk sdb
method=sanitize-block
note=
state=started
--- sanitize
Sanitize status:
    State:    SD0 Sanitize Idle
    Last Sanitize Operation Completed Without Error
--- disk sdc
method=overwrite
note=refused sanitize, block erase: SG_IO: bad/missing sense data
state=running
progress=47
--- disk sdd
method=sanitize-crypto
note=
state=started
--- sanitize
Progress indication: 63.21% done
--- disk vda
method=overwrite
note=
state=failed
error=dd: error writing '/dev/vda': Input/output error
`
	got := parseStatuses(out)
	for disk, want := range map[string]WipeStatus{
		"nvme0n1": {Method: SanitizeCrypto, State: Running, Progress: 50},
		"nvme1n1": {Method: SanitizeBlock, State: Done, Progress: 100},
		"nvme2n1": {Method: SanitizeCrypto, State: Failed},
		"sda":     {Method: SanitizeCrypto, State: Running, Progress: 12},
		"sdb":     {Method: SanitizeBlock, State: Done, Progress: 100},
		"sdc":     {Method: Overwrite, State: Running, Progress: 47, Note: "refused sanitize, block erase: SG_IO: bad/missing sense data"},
		"sdd":     {Method: SanitizeCrypto, State: Running, Progress: 63},
		"vda":     {Method: Overwrite, State: Failed},
	} {
		s := got[disk]
		if s.Method != want.Method || s.State != want.State || s.Progress != want.Progress || s.Note != want.Note {
			t.Errorf("%s: %+v, want %+v", disk, s, want)
		}
		if (s.State == Failed) != (s.Error != "") {
			t.Errorf("%s: %s with error %q", disk, s.State, s.Error)
		}
	}
	if b := got["nvme0n1"].Before; len(b) != 1 || b[0].Offset != 0 || b[0].Length != 16<<20 || b[0].Sum != "aa" {
		t.Errorf("the samples kept: %+v", b)
	}
}

// TestTheJobOverwritesADiskInChunks runs the job's overwrite on a file that
// stands for the disk, in chunks of a MiB, the last one short.
func TestTheJobOverwritesADiskInChunks(t *testing.T) {
	dir := t.TempDir()
	disk := filepath.Join(dir, "disk")
	data := make([]byte, 3<<20+512*3)
	_, _ = rand.Read(data)
	if err := os.WriteFile(disk, data, 0o600); err != nil {
		t.Fatal(err)
	}
	script := strings.NewReplacer(
		"dir="+wipeDir, "dir="+dir,
		"dev=/dev/$disk", "dev="+disk+"\nblockdev() { stat -c %s \"$dev\"; }",
		"chunk=1073741824", "chunk=1048576",
		// Files in a test's folder may not take direct writes.
		"oflag=seek_bytes,direct", "oflag=seek_bytes",
	).Replace(jobScript)
	if out, err := exec.CommandContext(t.Context(), "sh", "-c", script, "job", "disk", "overwrite", "", "0", "").CombinedOutput(); err != nil {
		t.Fatalf("the job: %v: %s", err, out)
	}
	wiped, err := os.ReadFile(disk)
	if err != nil {
		t.Fatal(err)
	}
	if len(wiped) != len(data) || !bytes.Equal(wiped, make([]byte, len(data))) {
		t.Errorf("the disk holds %d bytes, not all zeros", len(wiped))
	}
	status, err := os.ReadFile(filepath.Join(dir, "disk.status"))
	if err != nil {
		t.Fatal(err)
	}
	if s := parseStatuses("--- disk disk\n" + string(status))["disk"]; s.State != Done || s.Method != Overwrite || s.Progress != 100 {
		t.Errorf("the status: %+v from %q", s, status)
	}
}

func TestTheWipeScriptsAreShell(t *testing.T) {
	for name, script := range map[string]string{
		"probe": probeScript, "samples": samplesScript, "job": jobScript, "keep": keepScript, "start": startScript, "status": statusScript,
		"refresh": refreshScript,
	} {
		if out, err := exec.CommandContext(t.Context(), "sh", "-n", "-c", script).CombinedOutput(); err != nil {
			t.Errorf("%s: %v: %s", name, err, out)
		}
	}
}
