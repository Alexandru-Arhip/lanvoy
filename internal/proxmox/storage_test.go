package proxmox_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox/proxmoxtest"
)

func TestAClusterReadsItsStorageMembersPoolsAndCeph(t *testing.T) {
	state := twoMembers()
	state.Members[0].Online = true
	tank := proxmox.Pool{Name: "tank", Health: "DEGRADED", Size: 2 << 30, Alloc: 1 << 30, Free: 1 << 30,
		Status: "One or more devices could not be opened.", Action: "Attach the missing device and online it using 'zpool online'.",
		Scan:   "scrub repaired 0B in 00:00:00 with 0 errors on Sat Dec  5 10:50:00 2026",
		Errors: proxmox.NoDataErrors,
		Devices: []proxmox.Device{{Name: "tank", State: "DEGRADED", Devices: []proxmox.Device{{Name: "mirror-0", State: "DEGRADED", Devices: []proxmox.Device{
			{Name: "/dev/vdb", State: "ONLINE", Checksum: 2, Disk: true},
			{Name: "696195025586358710", State: "UNAVAIL", Message: "was /dev/vdc", Disk: true},
		}}}}},
	}
	state.Members[1].Pools = []proxmox.Pool{tank}
	state.Members[1].VolumeGroups = []proxmox.VolumeGroup{{Name: "pve", Size: 19 << 30, Free: 2 << 30}}
	state.Members[1].ThinPools = []proxmox.ThinPool{{Name: "data", VG: "pve", Size: 8 << 30, Used: 1 << 30, MetadataSize: 1 << 20, MetadataUsed: 1 << 18}}
	state.Members[1].Inactive = []string{"nas"}
	state.Members[1].TimeZone = "Europe/Bucharest"
	state.Storage = []proxmox.Storage{
		{Name: "nas", Node: "pve-1", Type: "nfs", Shared: true, Size: 100 << 30, Used: 10 << 30},
		{Name: "tank", Node: "pve-1", Type: "zfspool", Size: 2 << 30, Used: 1 << 30},
	}
	state.Definitions = []proxmox.StorageDefinition{
		{Name: "nas", Type: "nfs", Content: []string{"images", "backup"}, Server: "192.168.150.30", Export: "/srv/nas"},
		{Name: "tank", Type: "zfspool", Content: []string{"images", "rootdir"}, Nodes: []string{"pve-1"}, Pool: "tank"},
		{Name: "rbd", Type: "rbd", Pool: "vm", Disabled: true},
	}
	state.Ceph = &proxmox.Ceph{Health: "HEALTH_WARN", Checks: []string{"1 osds down"}}
	c := proxmoxtest.New(t, state)
	cl := client(t, c)
	ctx := t.Context()

	defs, err := cl.StorageDefinitions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(defs, state.Definitions) {
		t.Errorf("definitions: %+v", defs)
	}
	outside := proxmox.StorageDefinition{Name: "far", Type: "rbd", Pool: "vm", MonHost: "10.0.0.1"}
	if defs[0].OwnCeph() || !defs[2].OwnCeph() || outside.OwnCeph() {
		t.Errorf("which storage uses the cluster's own Ceph: %+v", defs)
	}
	states, err := cl.StorageStates(ctx, "pve-1")
	if err != nil {
		t.Fatal(err)
	}
	want := []proxmox.StorageState{
		{Name: "nas", Type: "nfs", Enabled: true, Shared: true, Size: 100 << 30, Used: 10 << 30},
		{Name: "tank", Type: "zfspool", Enabled: true, Active: true, Size: 2 << 30, Used: 1 << 30},
	}
	if !reflect.DeepEqual(states, want) {
		t.Errorf("states:\n got %+v\nwant %+v", states, want)
	}
	pools, err := cl.Pools(ctx, "pve-1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(pools, []proxmox.Pool{tank}) {
		t.Errorf("pools:\n got %+v\nwant %+v", pools, []proxmox.Pool{tank})
	}
	vgs, err := cl.VolumeGroups(ctx, "pve-1")
	if err != nil || !reflect.DeepEqual(vgs, state.Members[1].VolumeGroups) {
		t.Errorf("volume groups: %+v %v", vgs, err)
	}
	thin, err := cl.ThinPools(ctx, "pve-1")
	if err != nil || !reflect.DeepEqual(thin, state.Members[1].ThinPools) {
		t.Errorf("thin pools: %+v %v", thin, err)
	}
	loc, err := cl.Location(ctx, "pve-1")
	if err != nil || loc.String() != "Europe/Bucharest" {
		t.Errorf("time zone: %v %v", loc, err)
	}
	ceph, err := cl.Ceph(ctx)
	if err != nil || !reflect.DeepEqual(ceph, *state.Ceph) {
		t.Errorf("Ceph: %+v %v", ceph, err)
	}

	// A member that is offline is not reached; a cluster with no Ceph says
	// so.
	c.Update(func(s *proxmoxtest.State) { s.Members[1].Online = false; s.Ceph = nil })
	if _, err := cl.Pools(ctx, "pve-1"); err == nil {
		t.Error("an offline member's pools were read")
	}
	if _, err := cl.Ceph(ctx); err == nil {
		t.Error("a cluster with no Ceph gave its health")
	}
}

func TestAPoolsLastScanIsReadInItsMembersTimeZone(t *testing.T) {
	bucharest, err := time.LoadLocation("Europe/Bucharest")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		text string
		want proxmox.Scan
		ok   bool
	}{
		{"scrub repaired 12.7M in 00:00:00 with 0 errors on Sat Dec  5 10:49:58 2026",
			proxmox.Scan{Kind: "scrub", At: time.Date(2026, 12, 5, 10, 49, 58, 0, bucharest), Repaired: "12.7M"}, true},
		{"scrub repaired 56K in 00:00:00 with 208 errors on Sat Dec  5 10:50:14 2026",
			proxmox.Scan{Kind: "scrub", At: time.Date(2026, 12, 5, 10, 50, 14, 0, bucharest), Repaired: "56K", Errors: 208}, true},
		{"resilvered 1.20G in 00:01:02 with 0 errors on Tue Nov 17 08:01:02 2026",
			proxmox.Scan{Kind: "resilver", At: time.Date(2026, 11, 17, 8, 1, 2, 0, bucharest), Repaired: "1.20G"}, true},
		{"scrub in progress since Sat Dec  5 10:49:58 2026 1.20G / 2.00G scanned at 100M/s, 0B repaired, 60.00% done, 00:00:08 to go",
			proxmox.Scan{Kind: "scrub", InProgress: true, At: time.Date(2026, 12, 5, 10, 49, 58, 0, bucharest)}, true},
		{"scrub canceled on Sat Dec  5 10:49:58 2026",
			proxmox.Scan{Kind: "scrub", Canceled: true, At: time.Date(2026, 12, 5, 10, 49, 58, 0, bucharest)}, true},
		{"none requested", proxmox.Scan{}, false},
		{"", proxmox.Scan{}, false},
	} {
		got, ok := proxmox.ParseScan(tc.text, bucharest)
		if ok != tc.ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q:\n got %+v %v\nwant %+v %v", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	for text, repaired := range map[string]bool{
		"scrub repaired 0B in 00:00:00 with 0 errors on Sat Dec  5 10:50:00 2026":   false,
		"scrub repaired 100B in 00:00:00 with 0 errors on Sat Dec  5 10:50:00 2026": true,
		"resilvered 1.20G in 00:01:02 with 0 errors on Tue Nov 17 08:01:02 2026":    false,
		"scrub in progress since Sat Dec  5 10:49:58 2026 0B repaired":              false,
	} {
		scan, _ := proxmox.ParseScan(text, time.UTC)
		if scan.RepairedAny() != repaired {
			t.Errorf("%q repaired anything: %v", text, scan.RepairedAny())
		}
	}
}
