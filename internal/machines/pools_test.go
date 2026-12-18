package machines

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/boot"
	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox/proxmoxtest"
)

func TestADiskWhoseModelNamesItsSizeIsNotGivenItTwice(t *testing.T) {
	for want, d := range map[string]boot.Disk{
		"nvme0n1 (PC711 NVMe SK hynix 512GB, NVMe, serial number SS0B)": {Name: "nvme0n1", Model: "PC711 NVMe SK hynix 512GB",
			SerialNumber: "SS0B", SizeBytes: 512110190592, Kind: "NVMe"},
		"sda (Samsung SSD 870 EVO 1TB, SSD)": {Name: "sda", Model: "Samsung SSD 870 EVO 1TB", SizeBytes: 1000204886016, Kind: "SSD"},
		"sdb (Micron 5300 1.92 TB, SSD)":     {Name: "sdb", Model: "Micron 5300 1.92 TB", SizeBytes: 1920383410176, Kind: "SSD"},
		// A model naming another size keeps the disk's own; one naming none
		// is given it.
		"sdc (Pretend 2TB, 512 GB HDD)":   {Name: "sdc", Model: "Pretend 2TB", SizeBytes: 512110190592, Kind: "HDD"},
		"sdd (ST4000NM000A, 4001 GB HDD)": {Name: "sdd", Model: "ST4000NM000A", SizeBytes: 4000787030016, Kind: "HDD"},
		"sde (2 GB HDD)":                  {Name: "sde", SizeBytes: 2 << 30, Kind: "HDD"},
	} {
		if got := inspectedDisk(d); got != want {
			t.Errorf("%q, not %q", got, want)
		}
	}
	for want, d := range map[string]proxmox.NodeDisk{
		"/dev/sda (Samsung SSD 870 EVO 1TB, SSD, serial number S6P)": {Path: "/dev/sda", Model: "Samsung SSD 870 EVO 1TB", Serial: "S6P",
			Size: 1000204886016, Kind: "ssd"},
		"/dev/vdd (QEMU HARDDISK, 2 GB HDD)": {Path: "/dev/vdd", Model: "QEMU HARDDISK", Size: 2 << 30, Kind: "hdd"},
	} {
		if got := memberDiskText(d); got != want {
			t.Errorf("%q, not %q", got, want)
		}
	}
}

// systemDisk is a member's disk its system runs from, on ext4.
func systemDisk() proxmox.NodeDisk {
	return proxmox.NodeDisk{Path: "/dev/vda", Size: 20 << 30, Kind: "hdd", Used: "partitions", Partitions: []proxmox.DiskPartition{
		{Path: "/dev/vda1", Size: 19 << 30, Used: "ext4", Mounted: true}, {Path: "/dev/vda15", Size: 128 << 20, Used: "EFI", Mounted: true}}}
}

// poolFixture is the pretend cluster with its storage, its members' disks
// and the machine of each member, whose wipes reach the cluster; wiped
// keeps what each wipe was given.
type poolFixture struct {
	*fixture
	pc      *proxmoxtest.Cluster
	cluster int64
	mu      sync.Mutex
	wiped   []string
}

// wipes returns what each wipe was given.
func (p *poolFixture) wipes() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.wiped)
}

// newPoolFixture gives lab-1 its system disk, tank's two, two empty ones,
// one holding a filesystem, one LVM holds and a small empty one; and lab-2
// its system disk and two empty ones.
func newPoolFixture(t *testing.T) *poolFixture {
	t.Helper()
	f := newFixture(t)
	pc, id := f.storageCluster(t)
	f.machines.storageWait, f.machines.rebuildPoll = 2*time.Second, 10*time.Millisecond
	pc.Update(func(s *proxmoxtest.State) {
		s.Members[0].Disks = []proxmox.NodeDisk{
			systemDisk(),
			{Path: "/dev/vdb", Size: 2 << 30, Kind: "hdd", Used: "ZFS"},
			{Path: "/dev/vdc", Size: 2 << 30, Kind: "hdd", Used: "ZFS"},
			{Path: "/dev/vdd", Size: 2 << 30, Model: "QEMU HARDDISK", Serial: "QM0004", Kind: "hdd"},
			{Path: "/dev/vde", Size: 2 << 30, Kind: "hdd"},
			{Path: "/dev/vdf", Size: 2 << 30, Kind: "hdd", Used: "partitions", Partitions: []proxmox.DiskPartition{{Path: "/dev/vdf1", Size: 2 << 30, Used: "ext4"}}},
			{Path: "/dev/vdg", Size: 2 << 30, Kind: "hdd", Used: "LVM"},
			{Path: "/dev/vdh", Size: 1 << 30, Kind: "hdd"},
		}
		s.Members[1].Disks = []proxmox.NodeDisk{systemDisk(), {Path: "/dev/vdb", Size: 2 << 30, Kind: "ssd"}, {Path: "/dev/vdc", Size: 2 << 30, Kind: "ssd"}}
	})
	p := &poolFixture{fixture: f, pc: pc, cluster: id}
	for member, m := range map[string]*pretendMachine{"lab-1": f.lab1, "lab-2": f.lab2} {
		m.mu.Lock()
		m.wipe = func(input []byte) (string, error) {
			p.mu.Lock()
			p.wiped = append(p.wiped, string(input))
			p.mu.Unlock()
			return pc.Wipe(member, strings.Split(string(input), "\n")[1])
		}
		m.mu.Unlock()
	}
	return p
}

func (p *poolFixture) member(t *testing.T, name string) int64 {
	t.Helper()
	var id int64
	if err := p.db.Superuser.QueryRow(t.Context(), "SELECT id FROM live.machines WHERE member_name = $1 AND gone_at IS NULL", name).Scan(&id); err != nil {
		t.Fatalf("the member %s: %v", name, err)
	}
	return id
}

func (p *poolFixture) pool(name, member string) *proxmox.Pool {
	for _, m := range p.pc.State().Members {
		if m.Name != member {
			continue
		}
		for _, pl := range m.Pools {
			if pl.Name == name {
				return &pl
			}
		}
	}
	return nil
}

func (p *poolFixture) definition(name string) *proxmox.StorageDefinition {
	for _, d := range p.pc.State().Definitions {
		if d.Name == name {
			return &d
		}
	}
	return nil
}

func (p *poolFixture) flagged(t *testing.T, subject string) string {
	t.Helper()
	list, err := flags.New(p.db.Core).List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range list {
		if f.Subject == subject {
			return f.Message
		}
	}
	return ""
}

func TestAMembersDisksAreOfferedWithWhatKeepsTheOthersFromAPool(t *testing.T) {
	t.Parallel()
	p := newPoolFixture(t)
	disks, err := p.machines.MemberDisks(t.Context(), p.cluster, p.member(t, "lab-1"))
	if err != nil {
		t.Fatal(err)
	}
	type row struct{ path, use, holds, why string }
	var got []row
	for _, d := range disks {
		got = append(got, row{d.Path, d.Use, d.Holds, d.Why})
	}
	want := []row{
		{"/dev/vda", DiskInUse, "", "its partition /dev/vda1 is mounted"},
		{"/dev/vdb", DiskInUse, "", "the pool tank uses it"},
		{"/dev/vdc", DiskInUse, "", "the pool tank uses it"},
		{"/dev/vdd", DiskEmpty, "", ""},
		{"/dev/vde", DiskEmpty, "", ""},
		{"/dev/vdf", DiskHoldsData, "a partition: ext4", ""},
		{"/dev/vdg", DiskInUse, "", "LVM uses it"},
		{"/dev/vdh", DiskEmpty, "", ""},
	}
	if !slices.Equal(got, want) {
		t.Errorf("the disks:\n%v\nwant\n%v", got, want)
	}
	if text := disks[3].Text(); text != "/dev/vdd (QEMU HARDDISK, 2 GB HDD, serial number QM0004)" {
		t.Errorf("a disk reads %q", text)
	}
	if _, err := p.machines.CreatePoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "fast", "", []string{"/dev/vdd", "/dev/vdg"}, true); err == nil ||
		!strings.Contains(err.Error(), "LVM uses it") {
		t.Errorf("a disk in use: %v", err)
	}
	if _, err := p.machines.CreatePoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "logs", "", []string{"/dev/vdd", "/dev/vde"}, true); err == nil ||
		!strings.Contains(err.Error(), "ZFS keeps the name") {
		t.Errorf("a name ZFS keeps: %v", err)
	}
}

func TestLayoutsAreSuggestedAndRefusedByTheirNumberOfDisks(t *testing.T) {
	t.Parallel()
	for n, want := range map[int]string{2: proxmox.Mirror, 3: proxmox.Mirror, 4: proxmox.StripedMirrors, 6: proxmox.StripedMirrors, 1: "", 5: ""} {
		if got, _ := SuggestLayout(n); got != want {
			t.Errorf("for %d disks Lanvoy suggests %q, want %q", n, got, want)
		}
	}
	if _, err := SuggestLayout(5); err == nil || !strings.Contains(err.Error(), "leave one out, or choose RAIDZ") {
		t.Errorf("five disks: %v", err)
	}
	for _, c := range []struct {
		layout string
		n      int
		fits   bool
	}{
		{proxmox.Mirror, 2, true}, {proxmox.StripedMirrors, 4, true}, {proxmox.StripedMirrors, 5, false}, {proxmox.RAIDZ, 2, false},
		{proxmox.RAIDZ, 3, true}, {proxmox.RAIDZ2, 3, false}, {proxmox.RAIDZ3, 4, false}, {proxmox.RAIDZ3, 5, true}, {"single", 1, false}, {"draid", 9, false},
	} {
		if err := layoutFits(c.layout, c.n); (err == nil) != c.fits {
			t.Errorf("%s on %d disks: %v", c.layout, c.n, err)
		}
	}
}

func TestAMirrorIsSuggestedCreatedOnEmptyDisksAndAddedToTheCluster(t *testing.T) {
	t.Parallel()
	p := newPoolFixture(t)
	params, err := p.machines.CreatePoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "fast", "", []string{"/dev/vdd", "/dev/vde"}, true)
	if err != nil {
		t.Fatal(err)
	}
	preview, report := p.previewAndRun(t, CreatePoolKind, params)
	if names := stepNames(preview.Steps); len(names) != 1 || names[0] != "Create the ZFS pool fast on lab-1: a mirror of "+
		"/dev/vdd (QEMU HARDDISK, 2 GB HDD, serial number QM0004) and /dev/vde (2 GB HDD), which Lanvoy suggests: "+
		"Mirrors serve random access quickly and rebuild fast after a failure, which suits guests' disks; then check its health, "+
		"add it to the cluster as the storage fast, for guests' disks and containers, and check that lab-1 can use it" {
		t.Errorf("the steps: %q", names)
	}
	if len(preview.ApprovalReasons) > 0 && len(preview.Steps[0].Effects.Destroys) > 0 {
		t.Errorf("a pool on empty disks destroys %v", preview.Steps[0].Effects.Destroys)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the change: %s %+v", report.State, report.Steps)
	}
	if pool := p.pool("fast", "lab-1"); pool == nil || pool.Health != "ONLINE" || pool.Devices[0].Devices[0].Name != "mirror-0" {
		t.Errorf("the pool: %+v", pool)
	}
	if d := p.definition("fast"); d == nil || d.Type != proxmox.ZFSPool || d.Pool != "fast" || !slices.Equal(d.Nodes, []string{"lab-1"}) {
		t.Errorf("the storage: %+v", d)
	}
	v := p.storageView(t, p.cluster)
	i := slices.IndexFunc(v.Pools, func(e PoolEntry) bool { return e.Name == "fast" })
	if i < 0 || !slices.Equal(v.Pools[i].Storage, []string{"fast"}) {
		t.Errorf("the cluster's read: %+v", v.Pools)
	}
	if _, err := p.machines.CreatePoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "fast", "", []string{"/dev/vdh", "/dev/vdf"}, true); err == nil ||
		!strings.Contains(err.Error(), "has a pool fast already") {
		t.Errorf("a second pool of the name: %v", err)
	}
}

func TestADiskHoldingDataIsWipedOnlyWithApproval(t *testing.T) {
	t.Parallel()
	p := newPoolFixture(t)
	params, err := p.machines.CreatePoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "bulk", proxmox.RAIDZ, []string{"/dev/vdd", "/dev/vde", "/dev/vdf"}, false)
	if err != nil {
		t.Fatal(err)
	}
	preview, report := p.previewAndRun(t, CreatePoolKind, params)
	names := stepNames(preview.Steps)
	if len(names) != 2 || names[0] != "Wipe lab-1's disk /dev/vdf (2 GB HDD), which holds a partition: ext4, with Proxmox VE's wipe over SSH" ||
		!strings.HasSuffix(names[1], "RAIDZ of /dev/vdd (QEMU HARDDISK, 2 GB HDD, serial number QM0004), /dev/vde (2 GB HDD) and /dev/vdf (2 GB HDD); "+
			"RAIDZ keeps more of the disks' space, for backups and bulk storage; random access is slower and a rebuild takes longer; then check its health") {
		t.Errorf("the steps: %q", names)
	}
	if len(preview.ApprovalReasons) == 0 || !slices.Equal(preview.Steps[0].Effects.Destroys, []string{"everything on lab-1's disk /dev/vdf (2 GB HDD)"}) {
		t.Errorf("the wipe's effects: %+v, approval %v", preview.Steps[0].Effects, preview.ApprovalReasons)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the change: %s %+v", report.State, report.Steps)
	}
	if got := p.wipes(); !slices.Equal(got, []string{"lab-1\n/dev/vdf\n"}) {
		t.Errorf("the wipes were given %q", got)
	}
	if pool := p.pool("bulk", "lab-1"); pool == nil || pool.Devices[0].Devices[0].Name != "raidz1-0" {
		t.Errorf("the pool: %+v", pool)
	}
	if p.definition("bulk") != nil {
		t.Error("a pool not to add joined the cluster's storage")
	}
}

func TestAWipeWhoseTaskFailsStopsTheCreate(t *testing.T) {
	t.Parallel()
	p := newPoolFixture(t)
	p.pc.Update(func(s *proxmoxtest.State) {
		s.FailTasks = map[string]string{"/nodes/lab-1/disks/wipedisk": "command 'dd' failed: exit code 1"}
	})
	params, err := p.machines.CreatePoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "bulk", proxmox.Mirror, []string{"/dev/vdd", "/dev/vdf"}, false)
	if err != nil {
		t.Fatal(err)
	}
	_, report := p.previewAndRun(t, CreatePoolKind, params)
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "command 'dd' failed: exit code 1") {
		t.Errorf("the change: %s %+v", report.State, report.Steps)
	}
	if p.pool("bulk", "lab-1") != nil {
		t.Error("the pool was created")
	}
}

// The wipe script prints the task pvesh names last, and fails with what
// pvesh says when it refuses.
func TestTheWipeScriptPrintsItsTaskOrFails(t *testing.T) {
	t.Parallel()
	bin := t.TempDir()
	stub := `#!/bin/sh
[ "$1 $2 $3" = "set /nodes/lab-1/disks/wipedisk --disk" ] || { echo "called as $*" >&2; exit 3; }
case "$4" in
/dev/vdf) printf "wiping block device /dev/vdf\n200+0 records in\nUPID:lab-1:0001:wipedisk:vdf:root@pam:\n" ;;
*) echo "disk/partition '$4' is mounted" >&2; exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "pvesh"), []byte(stub), 0o755); err != nil { //nolint:gosec // A test's stub runs.
		t.Fatal(err)
	}
	run := func(input string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "sh", "-c", wipeScript)
		cmd.Env = append(os.Environ(), "PATH="+bin+":/usr/bin:/bin")
		cmd.Stdin = strings.NewReader(input)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return stderr.String(), err
		}
		return string(out), nil
	}
	if out, err := run("lab-1\n/dev/vdf\n"); err != nil || out != "UPID:lab-1:0001:wipedisk:vdf:root@pam:\n" {
		t.Errorf("a wipe: %q, %v", out, err)
	}
	if out, err := run("lab-1\n/dev/vda1\n"); err == nil || out != "disk/partition '/dev/vda1' is mounted\n" {
		t.Errorf("a refused wipe: %q, %v", out, err)
	}
}

func TestADiskThatChangedSinceThePreviewFailsTheCreate(t *testing.T) {
	t.Parallel()
	p := newPoolFixture(t)
	params, err := p.machines.CreatePoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "fast", proxmox.Mirror, []string{"/dev/vdd", "/dev/vde"}, true)
	if err != nil {
		t.Fatal(err)
	}
	p.pc.Update(func(s *proxmoxtest.State) {
		s.Members[0].Disks[4].Used = "partitions"
		s.Members[0].Disks[4].Partitions = []proxmox.DiskPartition{{Path: "/dev/vde1", Size: 1 << 30, Used: "xfs"}}
	})
	_, report := p.previewAndRun(t, CreatePoolKind, params)
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "/dev/vde (2 GB HDD) holds a partition: xfs now, though it was empty when previewed") {
		t.Errorf("the change: %s %+v", report.State, report.Steps)
	}
	if p.pool("fast", "lab-1") != nil {
		t.Error("the pool was created")
	}
}

func TestADiskTakenIntoUseSinceThePreviewIsNotWiped(t *testing.T) {
	t.Parallel()
	p := newPoolFixture(t)
	params, err := p.machines.CreatePoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "fast", "", []string{"/dev/vdd", "/dev/vdf"}, true)
	if err != nil {
		t.Fatal(err)
	}
	// Proxmox VE would wipe a disk of a pool; Lanvoy refuses.
	p.pc.Update(func(s *proxmoxtest.State) {
		s.Members[0].Disks[5].Partitions = []proxmox.DiskPartition{{Path: "/dev/vdf1", Size: 2 << 30, Used: "ZFS"}}
	})
	_, report := p.previewAndRun(t, CreatePoolKind, params)
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "/dev/vdf (2 GB HDD) is in use now: a ZFS pool uses it") {
		t.Errorf("the change: %s %+v", report.State, report.Steps)
	}
	if disk := p.pc.State().Members[0].Disks[5]; len(disk.Partitions) != 1 {
		t.Errorf("the disk was wiped: %+v", disk)
	}
}

func TestAPoolTheMemberCannotUseFailsItsAddition(t *testing.T) {
	t.Parallel()
	p := newPoolFixture(t)
	p.machines.storageWait = 200 * time.Millisecond
	params, err := p.machines.CreatePoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-2"), "fast", "", []string{"/dev/vdb", "/dev/vdc"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, report := p.previewAndRun(t, CreatePoolKind, params); report.State != changes.Succeeded {
		t.Fatalf("lab-2's pool: %+v", report.Steps)
	}
	p.pc.Update(func(s *proxmoxtest.State) { s.Members[1].Inactive = []string{"fast"} })
	add, err := p.machines.AddPoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-2"), "fast")
	if err != nil {
		t.Fatal(err)
	}
	_, report := p.previewAndRun(t, AddPoolKind, add)
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "lab-2 does not report the storage fast active after 200ms") {
		t.Errorf("the change: %s %+v", report.State, report.Steps)
	}
}

func TestANewPoolIsAddedOnceTheClusterListsItsSpace(t *testing.T) {
	t.Parallel()
	p := newPoolFixture(t)
	// lab-2 can use fast at once; its status daemon sends fast's space half a
	// second later.
	p.pc.Update(func(s *proxmoxtest.State) { s.Members[1].Unreported = []string{"fast"} })
	reported := time.AfterFunc(500*time.Millisecond, func() {
		p.pc.Update(func(s *proxmoxtest.State) { s.Members[1].Unreported = nil })
	})
	t.Cleanup(func() { reported.Stop() })
	params, err := p.machines.CreatePoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-2"), "fast", "", []string{"/dev/vdb", "/dev/vdc"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, report := p.previewAndRun(t, CreatePoolKind, params); report.State != changes.Succeeded {
		t.Fatalf("lab-2's pool: %+v", report.Steps)
	}
	// What Lanvoy last read, which guests are placed by, holds fast's space.
	c, err := p.machines.Cluster(t.Context(), p.cluster)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(c.Status.Storage, func(st proxmox.Storage) bool { return st.Name == "fast" && st.Node == "lab-2" && st.Size > 0 }) {
		t.Errorf("the cluster's storage after the change: %+v", c.Status.Storage)
	}
}

func TestAPoolWhoseSpaceTheClusterNeverListsFailsItsAddition(t *testing.T) {
	t.Parallel()
	p := newPoolFixture(t)
	p.machines.storageWait = 200 * time.Millisecond
	// The cluster lists fast's space on lab-1, never on lab-2.
	first, err := p.machines.CreatePoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "fast", "", []string{"/dev/vdd", "/dev/vde"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, report := p.previewAndRun(t, CreatePoolKind, first); report.State != changes.Succeeded {
		t.Fatalf("lab-1's pool: %+v", report.Steps)
	}
	p.pc.Update(func(s *proxmoxtest.State) { s.Members[1].Unreported = []string{"fast"} })
	params, err := p.machines.CreatePoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-2"), "fast", "", []string{"/dev/vdb", "/dev/vdc"}, true)
	if err != nil {
		t.Fatal(err)
	}
	_, report := p.previewAndRun(t, CreatePoolKind, params)
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "the cluster lists no space for lab-2's storage fast after 200ms") {
		t.Errorf("the change: %s %+v", report.State, report.Steps)
	}
}

func TestAPoolOnASecondMemberJoinsTheStorageOfItsName(t *testing.T) {
	t.Parallel()
	p := newPoolFixture(t)
	// fast on lab-1, added; fast on lab-2, created alone, then added.
	params, err := p.machines.CreatePoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "fast", "", []string{"/dev/vdd", "/dev/vde"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, report := p.previewAndRun(t, CreatePoolKind, params); report.State != changes.Succeeded {
		t.Fatalf("lab-1's pool: %+v", report.Steps)
	}
	params, err = p.machines.CreatePoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-2"), "fast", "", []string{"/dev/vdb", "/dev/vdc"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, report := p.previewAndRun(t, CreatePoolKind, params); report.State != changes.Succeeded {
		t.Fatalf("lab-2's pool: %+v", report.Steps)
	}
	add, err := p.machines.AddPoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-2"), "fast")
	if err != nil {
		t.Fatal(err)
	}
	preview, report := p.previewAndRun(t, AddPoolKind, add)
	if names := stepNames(preview.Steps); len(names) != 1 || names[0] != "Add lab-2 to the storage fast, which uses the pool fast on other members, "+
		"so guests on it can move between them, and check that lab-2 can use it" {
		t.Errorf("the steps: %q", names)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("adding lab-2's pool: %+v", report.Steps)
	}
	if d := p.definition("fast"); d == nil || !slices.Equal(d.Nodes, []string{"lab-1", "lab-2"}) {
		t.Errorf("the storage: %+v", d)
	}
	if _, err := p.machines.AddPoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-2"), "fast"); err == nil || !strings.Contains(err.Error(), "takes lab-2's pool fast already") {
		t.Errorf("adding it twice: %v", err)
	}
	// A storage of the name that is not the pool's refuses it.
	if _, err := p.machines.CreatePoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-2"), "nas", "", []string{"/dev/vdb", "/dev/vdc"}, true); err == nil ||
		!strings.Contains(err.Error(), "the storage nas exists already, and does not use the pool nas") {
		t.Errorf("a pool under the NFS storage's name: %v", err)
	}
	// Destroying lab-1's pool leaves lab-2's storage.
	destroy, err := p.machines.DestroyPoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "fast")
	if err != nil {
		t.Fatal(err)
	}
	preview, err = p.engine.Preview(t.Context(), p.grace, DestroyPoolKind, destroy)
	if err != nil || !strings.HasSuffix(preview.Steps[0].Name, ", after removing lab-1 from the storage fast") {
		t.Errorf("destroying lab-1's pool: %+v %v", preview.Steps, err)
	}
}

// degrade has tank's second disk fail.
func (p *poolFixture) degrade(t *testing.T) {
	t.Helper()
	p.pc.Update(func(s *proxmoxtest.State) {
		s.Members[0].Pools[0].Health = "DEGRADED"
		s.Members[0].Pools[0].Devices = tankDevices("FAULTED")
		s.Members[0].Pools[0].Devices[0].State = "DEGRADED"
	})
	p.observeCluster(t)
}

func (p *poolFixture) observeCluster(t *testing.T) {
	t.Helper()
	if err := p.machines.observeCluster(t.Context(), p.cluster); err != nil {
		t.Fatal(err)
	}
}

// replaceThroughCluster has lab-1's replacements reach the pretend
// cluster, and keeps what each was given.
func (p *poolFixture) replaceThroughCluster(inputs *[]string) {
	p.lab1.mu.Lock()
	defer p.lab1.mu.Unlock()
	p.lab1.replace = func(input []byte) error {
		*inputs = append(*inputs, string(input))
		lines := strings.Split(string(input), "\n")
		return p.pc.Replace("lab-1", lines[0], lines[1], lines[2])
	}
}

func TestAFailedDiskIsReplacedAndThePoolRebuiltUntilItIsHealthy(t *testing.T) {
	t.Parallel()
	p := newPoolFixture(t)
	p.degrade(t)
	subject := poolHealthFlag(p.cluster, "lab-1", "tank")
	if p.flagged(t, subject) == "" {
		t.Fatal("the degraded pool is not flagged")
	}
	var inputs []string
	p.replaceThroughCluster(&inputs)
	p.pc.Update(func(s *proxmoxtest.State) { s.Rebuilds = []proxmoxtest.Rebuild{{Pool: "tank", Reads: 4}} })
	params, err := p.machines.ReplaceDiskParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "tank", "/dev/vdc", "/dev/vdf")
	if err != nil {
		t.Fatal(err)
	}
	preview, report := p.previewAndRun(t, ReplaceDiskKind, params)
	names := stepNames(preview.Steps)
	if len(names) != 3 || names[0] != "Wipe lab-1's disk /dev/vdf (2 GB HDD), which holds a partition: ext4, with Proxmox VE's wipe over SSH" ||
		names[1] != "Replace /dev/vdc in lab-1's pool tank with its disk /dev/vdf (2 GB HDD), over SSH" ||
		names[2] != "Wait until lab-1's pool tank is rebuilt onto /dev/vdf, which slows the pool meanwhile, as long as the rebuild advances; then check its health" {
		t.Errorf("the steps: %q", names)
	}
	if !slices.Equal(preview.Targets, []string{poolTarget(p.cluster, "lab-1", "tank")}) {
		t.Errorf("the targets: %v", preview.Targets)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the change: %s %+v", report.State, report.Steps)
	}
	if !slices.Equal(inputs, []string{"tank\n/dev/vdc\n/dev/vdf\n\n"}) {
		t.Errorf("the replacement was given %q", inputs)
	}
	if pool := p.pool("tank", "lab-1"); pool.Health != "ONLINE" || !inPool(pool, "/dev/vdf") || rebuilding(pool) {
		t.Errorf("the pool: %+v", pool)
	}
	if message := p.flagged(t, subject); message != "" {
		t.Errorf("the pool is still flagged: %s", message)
	}
	// A disk smaller than the pool's others is refused.
	if _, err := p.machines.ReplaceDiskParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "tank", "/dev/vdb", "/dev/vdh"); err == nil ||
		!strings.Contains(err.Error(), "is smaller than") {
		t.Errorf("a smaller disk: %v", err)
	}
}

func TestARebuildThatFailsLeavesThePoolDegradedAndFlagged(t *testing.T) {
	t.Parallel()
	p := newPoolFixture(t)
	p.degrade(t)
	var inputs []string
	p.replaceThroughCluster(&inputs)
	p.pc.Update(func(s *proxmoxtest.State) { s.Rebuilds = []proxmoxtest.Rebuild{{Pool: "tank", Reads: 2, Fails: true}} })
	params, err := p.machines.ReplaceDiskParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "tank", "/dev/vdc", "/dev/vdd")
	if err != nil {
		t.Fatal(err)
	}
	_, report := p.previewAndRun(t, ReplaceDiskKind, params)
	last := report.Steps[len(report.Steps)-1]
	if report.State != changes.Failed || !strings.Contains(last.Reason, "the rebuild ended with the pool tank on lab-1 DEGRADED, with /dev/vdd1 (too many errors) FAULTED") {
		t.Errorf("the change: %s %+v", report.State, report.Steps)
	}
	if message := p.flagged(t, poolHealthFlag(p.cluster, "lab-1", "tank")); !strings.Contains(message, "/dev/vdd1 (too many errors) FAULTED") {
		t.Errorf("the flag: %q", message)
	}
}

func TestARebuildThatStopsAdvancingFails(t *testing.T) {
	t.Parallel()
	p := newPoolFixture(t)
	p.machines.rebuildStall = 200 * time.Millisecond
	p.degrade(t)
	var inputs []string
	p.replaceThroughCluster(&inputs)
	p.pc.Update(func(s *proxmoxtest.State) { s.Rebuilds = []proxmoxtest.Rebuild{{Pool: "tank", Stalls: true}} })
	params, err := p.machines.ReplaceDiskParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "tank", "/dev/vdc", "/dev/vdd")
	if err != nil {
		t.Fatal(err)
	}
	_, report := p.previewAndRun(t, ReplaceDiskKind, params)
	last := report.Steps[len(report.Steps)-1]
	if report.State != changes.Failed || !strings.Contains(last.Reason, "the rebuild of the pool tank on lab-1 has not advanced for 200ms: resilver in progress") {
		t.Errorf("the change: %s %+v", report.State, report.Steps)
	}
}

func TestASystemDiskIsReplacedWithItsBootPartitions(t *testing.T) {
	t.Parallel()
	p := newPoolFixture(t)
	p.lab1.mu.Lock()
	p.lab1.rootFS = "zfs rpool/ROOT/pve-1"
	p.lab1.mu.Unlock()
	p.pc.Update(func(s *proxmoxtest.State) {
		s.Members[0].Pools = append(s.Members[0].Pools, proxmox.Pool{Name: "rpool", Health: "DEGRADED", Size: 19 << 30, Errors: proxmox.NoDataErrors,
			Devices: []proxmox.Device{{Name: "rpool", State: "DEGRADED", Devices: []proxmox.Device{{Name: "mirror-0", State: "DEGRADED", Devices: []proxmox.Device{
				{Name: "/dev/disk/by-id/ata-QEMU_HARDDISK_QM0003-part3", State: "FAULTED", Disk: true},
				{Name: "/dev/disk/by-id/ata-QEMU_HARDDISK_QM0001-part3", State: "ONLINE", Disk: true},
				{Name: "5021896204573102117", State: "UNAVAIL", Message: "was /dev/disk/by-id/ata-QEMU_HARDDISK_QM0002-part3", Disk: true},
			}}}}}})
	})
	var inputs []string
	p.replaceThroughCluster(&inputs)
	params, err := p.machines.ReplaceDiskParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "rpool", "5021896204573102117", "/dev/vdd")
	if err != nil {
		t.Fatal(err)
	}
	if !params.System || params.Source != "/dev/disk/by-id/ata-QEMU_HARDDISK_QM0001" {
		t.Errorf("the parameters: %+v", params)
	}
	preview, report := p.previewAndRun(t, ReplaceDiskKind, params)
	if names := stepNames(preview.Steps); !strings.HasSuffix(names[0], ", over SSH, first copying the partitions of "+
		"/dev/disk/by-id/ata-QEMU_HARDDISK_QM0001 to it, then making it bootable with proxmox-boot-tool") {
		t.Errorf("the steps: %q", names)
	}
	if report.State != changes.Succeeded || len(inputs) != 1 || inputs[0] != "rpool\n5021896204573102117\n/dev/vdd\n/dev/disk/by-id/ata-QEMU_HARDDISK_QM0001\n" {
		t.Errorf("the change: %s %+v, given %q", report.State, report.Steps, inputs)
	}
	// A system pool laid out otherwise is left to be replaced by hand; it
	// is never destroyed.
	p.pc.Update(func(s *proxmoxtest.State) {
		mirror := s.Members[0].Pools[1].Devices[0].Devices[0].Devices
		mirror[0].Name, mirror[1].Name = "/dev/sdc1", "/dev/sda1"
	})
	if _, err := p.machines.ReplaceDiskParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "rpool", "/dev/vdd1", "/dev/vde"); err == nil ||
		!strings.Contains(err.Error(), "replace it by hand") {
		t.Errorf("a system pool laid out otherwise: %v", err)
	}
	p.observeCluster(t)
	if _, err := p.machines.DestroyPoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "rpool"); err == nil ||
		!strings.Contains(err.Error(), "lab-1 runs from the pool rpool, which is never destroyed") {
		t.Errorf("destroying the system pool: %v", err)
	}
}

func TestAPoolIsDestroyedOnlyOnceNoGuestUsesIt(t *testing.T) {
	t.Parallel()
	p := newPoolFixture(t)
	if _, err := p.machines.DestroyPoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "tank"); err == nil ||
		!strings.Contains(err.Error(), "the pool tank on lab-1 holds disks of web; delete those guests, or move them off it, first") {
		t.Errorf("with web on it: %v", err)
	}
	p.pc.Update(func(s *proxmoxtest.State) {
		s.Guests = slices.DeleteFunc(s.Guests, func(g proxmoxtest.Guest) bool { return g.Name == "web" })
		s.Volumes = map[string]map[string][]byte{"lab-1": {"tank:vm-105-disk-0": nil}}
	})
	params, err := p.machines.DestroyPoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "tank")
	if err != nil {
		t.Fatal(err)
	}
	preview, report := p.previewAndRun(t, DestroyPoolKind, params)
	if names := stepNames(preview.Steps); len(names) != 1 ||
		names[0] != "Destroy lab-1's ZFS pool tank, wiping its disks /dev/vdb and /dev/vdc, after removing the storage tank, which no other member uses" {
		t.Errorf("the steps: %q", names)
	}
	if !slices.Equal(preview.Steps[0].Effects.Destroys, []string{"the pool tank on lab-1 and everything on it", "the volumes on it no guest uses: tank:vm-105-disk-0"}) ||
		len(preview.ApprovalReasons) == 0 {
		t.Errorf("the effects: %+v", preview.Steps[0].Effects)
	}
	if !slices.Contains(preview.Targets, poolTarget(p.cluster, "lab-1", "tank")) || !slices.Contains(preview.Targets, clusterTarget(p.cluster)) {
		t.Errorf("the targets: %v", preview.Targets)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("the change: %s %+v", report.State, report.Steps)
	}
	if p.pool("tank", "lab-1") != nil || p.definition("tank") != nil {
		t.Error("the pool or its storage stays")
	}
	disks, err := p.machines.MemberDisks(t.Context(), p.cluster, p.member(t, "lab-1"))
	if err != nil || disks[1].Use != DiskEmpty || disks[2].Use != DiskEmpty {
		t.Errorf("the disks after: %+v, %v", disks, err)
	}
}

func TestAGuestPutOnAPoolAfterItsPreviewStopsItsDestruction(t *testing.T) {
	t.Parallel()
	p := newPoolFixture(t)
	p.pc.Update(func(s *proxmoxtest.State) {
		s.Guests = slices.DeleteFunc(s.Guests, func(g proxmoxtest.Guest) bool { return g.Name == "web" })
	})
	p.observeCluster(t)
	params, err := p.machines.DestroyPoolParametersFor(t.Context(), p.cluster, p.member(t, "lab-1"), "tank")
	if err != nil {
		t.Fatal(err)
	}
	p.pc.Update(func(s *proxmoxtest.State) { s.Guests = append(s.Guests, pretendGuests()[1]) })
	p.pc.Update(func(s *proxmoxtest.State) { s.Guests[len(s.Guests)-1].Disks[0].Storage = "tank" })
	_, report := p.previewAndRun(t, DestroyPoolKind, params)
	if report.State != changes.Failed || !strings.Contains(report.Steps[0].Reason, "holds disks of web") {
		t.Errorf("the change: %s %+v", report.State, report.Steps)
	}
	if p.pool("tank", "lab-1") == nil {
		t.Error("the pool was destroyed")
	}
}

func TestADeviceNamesTheDiskItIsOn(t *testing.T) {
	t.Parallel()
	for device, want := range map[string]string{
		"/dev/sda3": "/dev/sda", "/dev/nvme0n1p3": "/dev/nvme0n1", "/dev/disk/by-id/ata-QEMU_HARDDISK_QM0001-part3": "/dev/disk/by-id/ata-QEMU_HARDDISK_QM0001",
		"/dev/sdp3": "/dev/sdp", "/dev/vdb": "",
	} {
		disk, n, ok := wholeDisk(device)
		if want == "" && ok || want != "" && (disk != want || n != 3) {
			t.Errorf("%s: %s %d %t", device, disk, n, ok)
		}
	}
}
