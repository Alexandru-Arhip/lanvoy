package proxmox_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox/proxmoxtest"
)

// withDisks gives pve-1 its system disk, two empty ones and one holding an
// old filesystem.
func withDisks(state *proxmoxtest.State) {
	state.Members[1].Disks = []proxmox.NodeDisk{
		{Path: "/dev/sda", Size: 64 << 30, Model: "Samsung SSD 870", Serial: "S6PNNS0T1", Kind: "ssd", Health: "PASSED", Used: "partitions",
			Partitions: []proxmox.DiskPartition{{Path: "/dev/sda2", Size: 1 << 30, Used: "EFI"}, {Path: "/dev/sda3", Size: 63 << 30, Used: "ZFS"}}},
		{Path: "/dev/sdb", Size: 4 << 40, Model: "WDC WD40EFZX", Serial: "WD-1", Kind: "hdd", Health: "PASSED"},
		{Path: "/dev/sdc", Size: 4 << 40, Model: "WDC WD40EFZX", Serial: "WD-2", Kind: "hdd", Health: "PASSED"},
		{Path: "/dev/sdd", Size: 4 << 40, Model: "WDC WD40EFZX", Serial: "WD-3", Kind: "hdd", Used: "partitions",
			Partitions: []proxmox.DiskPartition{{Path: "/dev/sdd1", Size: 4 << 40, Used: "ext4"}}},
	}
}

func TestAMembersDisksAreListedWithTheirPartitions(t *testing.T) {
	state := twoMembers()
	withDisks(&state)
	cl := client(t, proxmoxtest.New(t, state))
	disks, err := cl.Disks(t.Context(), "pve-1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(disks, state.Members[1].Disks) {
		t.Errorf("disks:\n%+v\nwant\n%+v", disks, state.Members[1].Disks)
	}
	if _, err := cl.Disks(t.Context(), "pve-2"); err == nil {
		t.Error("an offline member's disks were read")
	}
}

func TestATaskStartedOnAMemberIsFollowedToItsEnd(t *testing.T) {
	state := twoMembers()
	withDisks(&state)
	state.FailTasks = map[string]string{"/nodes/pve-1/disks/wipedisk": "command 'dd' failed: exit code 1"}
	c := proxmoxtest.New(t, state)
	cl := client(t, c)
	upid, err := c.Wipe("pve-1", "/dev/sdd")
	if err != nil {
		t.Fatal(err)
	}
	var failed *proxmox.TaskError
	if err := cl.WaitTask(t.Context(), upid); !errors.As(err, &failed) || failed.Status != "command 'dd' failed: exit code 1" {
		t.Errorf("a failed task: %v", err)
	}
	if err := cl.WaitTask(t.Context(), "nothing"); err == nil {
		t.Error("a name of no task was followed")
	}
}

func TestAPoolIsCreatedAddedToTheClusterAndDestroyed(t *testing.T) {
	state := twoMembers()
	state.Members[0].Online = true
	withDisks(&state)
	state.Members[0].Disks = []proxmox.NodeDisk{{Path: "/dev/sdb", Size: 4 << 40}, {Path: "/dev/sdc", Size: 4 << 40}}
	c := proxmoxtest.New(t, state)
	cl := client(t, c)
	ctx := t.Context()

	// A disk holding a filesystem is refused, then wiped and taken.
	if err := cl.CreatePool(ctx, "pve-1", "tank", proxmox.Mirror, []string{"/dev/sdb", "/dev/sdd"}, true); err == nil ||
		!strings.Contains(err.Error(), "'/dev/sdd' is already in use") {
		t.Errorf("a disk in use: %v", err)
	}
	upid, err := c.Wipe("pve-1", "/dev/sdd")
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.WaitTask(ctx, upid); err != nil {
		t.Fatal(err)
	}
	if err := cl.CreatePool(ctx, "pve-1", "tank", proxmox.Mirror, []string{"/dev/sdb", "/dev/sdd"}, true); err != nil {
		t.Fatal(err)
	}
	pools, err := cl.Pools(ctx, "pve-1")
	if err != nil || len(pools) != 1 || pools[0].Health != "ONLINE" || pools[0].Size != 4<<40 {
		t.Fatalf("pools: %+v, %v", pools, err)
	}
	var disks []string
	for _, d := range pools[0].Devices[0].Devices[0].Devices {
		disks = append(disks, d.Name)
	}
	if pools[0].Devices[0].Devices[0].Name != "mirror-0" || !slices.Equal(disks, []string{"/dev/sdb1", "/dev/sdd1"}) {
		t.Errorf("the pool's devices: %+v", pools[0].Devices)
	}
	defs, _ := cl.StorageDefinitions(ctx)
	want := proxmox.StorageDefinition{Name: "tank", Type: proxmox.ZFSPool, Pool: "tank", Nodes: []string{"pve-1"}, Content: proxmox.PoolContent}
	if !slices.ContainsFunc(defs, func(d proxmox.StorageDefinition) bool { return reflect.DeepEqual(d, want) }) {
		t.Errorf("the storage: %+v", defs)
	}

	// A pool of the same name on the other member joins its storage.
	if err := cl.CreatePool(ctx, "pve-2", "tank", proxmox.Mirror, []string{"/dev/sdb", "/dev/sdc"}, false); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := cl.AddPoolStorage(ctx, "pve-2", "tank"); err != nil {
			t.Fatal(err)
		}
	}
	defs, _ = cl.StorageDefinitions(ctx)
	if i := slices.IndexFunc(defs, func(d proxmox.StorageDefinition) bool { return d.Name == "tank" }); i < 0 || !slices.Equal(defs[i].Nodes, []string{"pve-1", "pve-2"}) {
		t.Errorf("the storage after pve-2's pool: %+v", defs)
	}
	c.Update(func(s *proxmoxtest.State) {
		s.Definitions = append(s.Definitions, proxmox.StorageDefinition{Name: "bulk", Type: "dir", Path: "/srv/bulk"})
	})
	if err := cl.AddPoolStorage(ctx, "pve-2", "bulk"); err == nil || !strings.Contains(err.Error(), "does not use the pool bulk") {
		t.Errorf("another storage of the name: %v", err)
	}

	// Destroyed, the pool leaves its storage and its disks empty.
	if err := cl.DestroyPool(ctx, "pve-1", "tank"); err != nil {
		t.Fatal(err)
	}
	if pools, _ := cl.Pools(ctx, "pve-1"); len(pools) != 0 {
		t.Errorf("pools after the destroy: %+v", pools)
	}
	defs, _ = cl.StorageDefinitions(ctx)
	if i := slices.IndexFunc(defs, func(d proxmox.StorageDefinition) bool { return d.Name == "tank" }); i < 0 || !slices.Equal(defs[i].Nodes, []string{"pve-2"}) {
		t.Errorf("the storage after the destroy: %+v", defs)
	}
	disksAfter, _ := cl.Disks(ctx, "pve-1")
	for _, d := range disksAfter {
		if (d.Path == "/dev/sdb" || d.Path == "/dev/sdd") && (d.Used != "" || len(d.Partitions) != 0) {
			t.Errorf("%s after the destroy: %+v", d.Path, d)
		}
	}
	if err := cl.DestroyPool(ctx, "pve-2", "tank"); err != nil {
		t.Fatal(err)
	}
	defs, _ = cl.StorageDefinitions(ctx)
	if slices.ContainsFunc(defs, func(d proxmox.StorageDefinition) bool { return d.Name == "tank" }) {
		t.Errorf("the storage stays with no member: %+v", defs)
	}
}

func TestAPoolNeedsTheDisksItsLayoutTakes(t *testing.T) {
	state := twoMembers()
	withDisks(&state)
	cl := client(t, proxmoxtest.New(t, state))
	for _, layout := range []string{proxmox.RAIDZ, proxmox.StripedMirrors} {
		if err := cl.CreatePool(t.Context(), "pve-1", "tank", layout, []string{"/dev/sdb", "/dev/sdc"}, false); err == nil {
			t.Errorf("%s on two disks was created", layout)
		}
	}
}
