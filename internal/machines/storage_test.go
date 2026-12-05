package machines

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox/proxmoxtest"
)

// tankDevices are a mirror of two disks, as zpool lists it, with the second
// disk in the state given.
func tankDevices(second string) []proxmox.Device {
	return []proxmox.Device{{Name: "tank", State: "ONLINE", Devices: []proxmox.Device{{Name: "mirror-0", State: "ONLINE", Devices: []proxmox.Device{
		{Name: "/dev/vdb", State: "ONLINE", Disk: true},
		{Name: "/dev/vdc", State: second, Disk: true},
	}}}}}
}

const cleanScrub = "scrub repaired 0B in 00:00:01 with 0 errors on Sat Dec  5 10:49:40 2026"

// withStorage gives the pretend cluster of two members its storage: on
// lab-1, a ZFS mirror, tank, holding web, and the LVM thin pool Proxmox VE's
// installer makes, holding db; on lab-2, a container, files, on an NFS
// share both members use, where db has a second disk; and a Ceph pool of the cluster's own, holding
// nothing.
func withStorage(pc *proxmoxtest.Cluster) {
	pc.Update(func(s *proxmoxtest.State) {
		s.Members[0].Pools = []proxmox.Pool{{Name: "tank", Health: "ONLINE", Size: 2 << 30, Alloc: 1 << 30, Free: 1 << 30,
			Scan: cleanScrub, Errors: proxmox.NoDataErrors, Devices: tankDevices("ONLINE")}}
		s.Members[0].VolumeGroups = []proxmox.VolumeGroup{{Name: "pve", Size: 19 << 30, Free: 2 << 30}}
		s.Members[0].ThinPools = []proxmox.ThinPool{{Name: "data", VG: "pve", Size: 8 << 30, Used: 3 << 30, MetadataSize: 1 << 20, MetadataUsed: 1 << 18}}
		s.Members[0].TimeZone = "Europe/Bucharest"
		s.Definitions = []proxmox.StorageDefinition{
			{Name: "local", Type: "dir", Content: []string{"iso", "vztmpl"}, Path: "/var/lib/vz"},
			{Name: "local-lvm", Type: "lvmthin", Content: []string{"images", "rootdir"}, VG: "pve", ThinPool: "data"},
			{Name: "tank", Type: "zfspool", Content: []string{"images", "rootdir"}, Nodes: []string{"lab-1"}, Pool: "tank/guests"},
			{Name: "nas", Type: "nfs", Content: []string{"images", "rootdir"}, Server: "192.168.150.30", Export: "/srv/nas"},
			{Name: "ceph-vm", Type: "rbd", Content: []string{"images"}, Pool: "vm"},
		}
		s.Storage = nil
		for _, m := range []string{"lab-1", "lab-2"} {
			s.Storage = append(s.Storage,
				proxmox.Storage{Name: "local", Node: m, Type: "dir", Size: 20 << 30, Used: 6 << 30},
				proxmox.Storage{Name: "local-lvm", Node: m, Type: "lvmthin", Size: 8 << 30, Used: 3 << 30},
				proxmox.Storage{Name: "nas", Node: m, Type: "nfs", Shared: true, Size: 100 << 30, Used: 40 << 30},
				proxmox.Storage{Name: "ceph-vm", Node: m, Type: "rbd", Shared: true, Size: 300 << 30, Used: 30 << 30})
		}
		s.Storage = append(s.Storage, proxmox.Storage{Name: "tank", Node: "lab-1", Type: "zfspool", Size: 2 << 30, Used: 1 << 30})
		s.Ceph = &proxmox.Ceph{Health: "HEALTH_OK"}
		s.Guests[1].Disks[0].Storage = "tank"
		s.Guests[0].Disks = append(s.Guests[0].Disks, proxmox.Disk{Name: "scsi1", Storage: "nas", Volume: "100/vm-100-disk-1.raw", Size: 8 << 30})
		s.Guests = append(s.Guests, proxmoxtest.Guest{ID: 102, Kind: proxmox.Container, Name: "files", Node: "lab-2", State: "running", CPUs: 1,
			Memory: 512 << 20, Cards: []proxmox.Card{{Name: "net0", MAC: "bc:24:11:00:00:09", Bridge: "vmbr0"}},
			Disks: []proxmox.Disk{{Name: "rootfs", Storage: "nas", Volume: "102/vm-102-disk-0.raw", Size: 4 << 30}}})
	})
}

// storageCluster connects a pretend cluster of two members with its
// storage, and returns it with its ID.
func (f *fixture) storageCluster(t *testing.T) (*proxmoxtest.Cluster, int64) {
	t.Helper()
	pc := f.withCluster(t, true)
	withStorage(pc)
	creds := f.debianKey()
	f.connected(t)
	f.connectCluster(t, f.lab1.address, &creds)
	c, err := f.machines.Clusters(t.Context())
	if err != nil || len(c) != 1 {
		t.Fatalf("the cluster: %+v %v", c, err)
	}
	return pc, c[0].ID
}

func (f *fixture) storageView(t *testing.T, id int64) StorageView {
	t.Helper()
	c, err := f.machines.Cluster(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	v, err := f.machines.ClusterStorage(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func guestNames(gs []GuestOnStorage) []string {
	names := []string{}
	for _, g := range gs {
		names = append(names, g.Name)
	}
	return names
}

func TestAClustersStorageShowsWhatBacksItItsStateSpaceAndGuests(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, id := f.storageCluster(t)
	v := f.storageView(t, id)

	type row struct {
		name, backing string
		shared        bool
		members       []StorageOnMember
		guests        []string
	}
	var got []row
	for _, e := range v.Storage {
		got = append(got, row{e.Name, e.Backing, e.Shared, e.Members, guestNames(e.Guests)})
	}
	both := func(state string, size, used int64) []StorageOnMember {
		return []StorageOnMember{{"lab-1", state, size, used}, {"lab-2", state, size, used}}
	}
	want := []row{
		{"local", "/var/lib/vz", false, both(StorageAvailable, 20<<30, 6<<30), []string{}},
		{"local-lvm", "pve/data", false, both(StorageAvailable, 8<<30, 3<<30), []string{"db"}},
		{"tank", "tank/guests", false, []StorageOnMember{{"lab-1", StorageAvailable, 2 << 30, 1 << 30}}, []string{"web"}},
		{"nas", "192.168.150.30:/srv/nas", true, both(StorageAvailable, 100<<30, 40<<30), []string{"db", "files"}},
		{"ceph-vm", "vm", true, both(StorageAvailable, 300<<30, 30<<30), []string{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("storage:\n got %+v\nwant %+v", got, want)
	}

	if len(v.Pools) != 1 {
		t.Fatalf("pools: %+v", v.Pools)
	}
	p := v.Pools[0]
	bucharest, _ := time.LoadLocation("Europe/Bucharest")
	if p.Member != "lab-1" || p.Name != "tank" || p.Health != "ONLINE" || p.Alloc != 1<<30 || !reflect.DeepEqual(p.Storage, []string{"tank"}) ||
		!reflect.DeepEqual(guestNames(p.Guests), []string{"web"}) || len(disks(p.Devices)) != 2 || p.ReadError != "" || p.ReadAt.IsZero() {
		t.Errorf("the pool: %+v", p)
	}
	if p.LastScan == nil || p.LastScan.Kind != "scrub" || !p.LastScan.At.Equal(time.Date(2026, 12, 5, 10, 49, 40, 0, bucharest)) {
		t.Errorf("the pool's last scrub, in its member's time zone: %+v", p.LastScan)
	}
	if !reflect.DeepEqual(v.VolumeGroups, []VolumeGroupEntry{{"lab-1", proxmox.VolumeGroup{Name: "pve", Size: 19 << 30, Free: 2 << 30}}}) ||
		len(v.ThinPools) != 1 || v.ThinPools[0].Member != "lab-1" || v.ThinPools[0].MetadataUsed != 1<<18 {
		t.Errorf("LVM: %+v %+v", v.VolumeGroups, v.ThinPools)
	}
	if v.Ceph == nil || v.Ceph.Health != "HEALTH_OK" || v.Ceph.ReadAt.IsZero() {
		t.Errorf("Ceph: %+v", v.Ceph)
	}
	for _, fl := range f.flagged(t) {
		if _, ours := storageFlagMember(fl.Subject, id); ours || fl.Subject == cephFlag(id) {
			t.Errorf("healthy storage flagged: %+v", fl)
		}
	}
}

func TestADegradedPoolIsFlaggedNamingItsDisksAndGuestsUntilItHeals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	pc, id := f.storageCluster(t)
	pc.Update(func(s *proxmoxtest.State) {
		p := &s.Members[0].Pools[0]
		p.Health, p.Devices = "DEGRADED", tankDevices("REMOVED")
		p.Devices[0].State, p.Devices[0].Devices[0].State = "DEGRADED", "DEGRADED"
		// The disk left met errors too, which a pool that is not healthy
		// does not warn of besides.
		p.Devices[0].Devices[0].Devices[0].Checksum = 2
		p.Action = "Online the device using zpool online' or replace the device with 'zpool replace'."
	})
	f.observeOnce(t)
	level, message := f.flag(t, poolHealthFlag(id, "lab-1", "tank"))
	if level != flags.ActNow || !strings.Contains(message, "The ZFS pool tank on lab-1 is DEGRADED, with /dev/vdc REMOVED. Guests on it: web.") ||
		!strings.Contains(message, "ZFS advises: Online the device") {
		t.Errorf("the degraded pool: %s %q", level, message)
	}
	if level, _ := f.flag(t, poolWarningFlag(id, "lab-1", "tank")); level != "" {
		t.Error("a degraded pool also warns")
	}
	// A disk zpool cannot find is named by where it was.
	pc.Update(func(s *proxmoxtest.State) {
		d := &s.Members[0].Pools[0].Devices[0].Devices[0].Devices[1]
		d.Name, d.State, d.Message = "696195025586358710", "UNAVAIL", "was /dev/vdc"
	})
	f.observeOnce(t)
	if _, message := f.flag(t, poolHealthFlag(id, "lab-1", "tank")); !strings.Contains(message, "with 696195025586358710 (was /dev/vdc) UNAVAIL") {
		t.Errorf("the missing disk: %q", message)
	}
	pc.Update(func(s *proxmoxtest.State) {
		p := &s.Members[0].Pools[0]
		p.Health, p.Devices, p.Action = "ONLINE", tankDevices("ONLINE"), ""
	})
	f.observeOnce(t)
	if level, _ := f.flag(t, poolHealthFlag(id, "lab-1", "tank")); level != "" {
		t.Error("the healed pool stays flagged")
	}
}

func TestAPoolThatLostDataOrWhoseHardwareWarnsIsFlagged(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	pc, id := f.storageCluster(t)
	pc.Update(func(s *proxmoxtest.State) {
		p := &s.Members[0].Pools[0]
		p.Errors = "208 data errors, use '-v' for a list"
		p.Scan = "scrub repaired 56K in 00:00:00 with 208 errors on Sat Dec  5 10:50:14 2026"
		p.Devices[0].Devices[0].Devices[0].Checksum = 462
	})
	f.observeOnce(t)
	level, message := f.flag(t, poolDataFlag(id, "lab-1", "tank"))
	if level != flags.ActNow || !strings.Contains(message, "The ZFS pool tank on lab-1 lost data it cannot repair: 208 data errors. Guests on it: web.") {
		t.Errorf("the pool that lost data: %s %q", level, message)
	}
	level, message = f.flag(t, poolWarningFlag(id, "lab-1", "tank"))
	if level != flags.Attention || !strings.Contains(message, "/dev/vdb met 462 checksum errors; its last scrub, on 2026-12-05, repaired 56K.") {
		t.Errorf("the pool whose hardware warns: %s %q", level, message)
	}
	// A clean scrub after the errors were cleared clears both.
	pc.Update(func(s *proxmoxtest.State) {
		p := &s.Members[0].Pools[0]
		p.Errors, p.Scan, p.Devices = proxmox.NoDataErrors, cleanScrub, tankDevices("ONLINE")
	})
	f.observeOnce(t)
	for _, subject := range []string{poolDataFlag(id, "lab-1", "tank"), poolWarningFlag(id, "lab-1", "tank")} {
		if level, _ := f.flag(t, subject); level != "" {
			t.Errorf("%s stays", subject)
		}
	}
}

func TestAStorageAnOnlineMemberCannotUseIsFlaggedWithItsGuestsThere(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	pc, id := f.storageCluster(t)
	pc.Update(func(s *proxmoxtest.State) { s.Members[1].Inactive = []string{"nas"} })
	f.observeOnce(t)
	level, message := f.flag(t, storageFlag(id, "lab-2", "nas"))
	if level != flags.ActNow || message != "The storage nas is unavailable on lab-2, though lab-2 is online. Guests on it: files." {
		t.Errorf("the unavailable storage: %s %q", level, message)
	}
	if level, _ := f.flag(t, storageFlag(id, "lab-1", "nas")); level != "" {
		t.Error("a member that uses the storage is flagged")
	}
	if got := f.storageView(t, id).Storage[3].Members; got[0].State != StorageAvailable || got[1].State != StorageUnavailable {
		t.Errorf("the storage's states: %+v", got)
	}
	// lab-2 going offline says nothing of its storage: the flag stays,
	// and its last read shows, with why it is not current.
	pc.Update(func(s *proxmoxtest.State) { s.Members[1].Online = false })
	f.observeOnce(t)
	if level, _ := f.flag(t, storageFlag(id, "lab-2", "nas")); level != flags.ActNow {
		t.Error("the flag of an offline member's storage clears")
	}
	v := f.storageView(t, id)
	if r := v.Reads[1]; r.Member != "lab-2" || r.Error != "it is offline" || r.ReadAt.IsZero() {
		t.Errorf("lab-2's read: %+v", r)
	}
	if got := v.Storage[3].Members[1]; got.State != StorageUnavailable {
		t.Errorf("lab-2's last state of nas: %+v", got)
	}
	pc.Update(func(s *proxmoxtest.State) { s.Members[1].Online, s.Members[1].Inactive = true, nil })
	f.observeOnce(t)
	if level, _ := f.flag(t, storageFlag(id, "lab-2", "nas")); level != "" {
		t.Error("the storage flag stays once lab-2 uses it again")
	}
}

func TestAMemberWhoseStorageCannotBeReadKeepsItsLastReadAndFlags(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	pc, id := f.storageCluster(t)
	pc.Update(func(s *proxmoxtest.State) { s.Members[0].Pools[0].Health = "FAULTED" })
	f.observeOnce(t)
	readAt := f.storageView(t, id).Pools[0].ReadAt
	pc.Update(func(s *proxmoxtest.State) {
		s.Fail = map[string]int{"/nodes/lab-1/disks/zfs": 500}
		s.Members[0].Pools = nil
	})
	f.observeOnce(t)
	v := f.storageView(t, id)
	if len(v.Pools) != 1 || v.Pools[0].Health != "FAULTED" || !v.Pools[0].ReadAt.Equal(readAt) ||
		!strings.Contains(v.Pools[0].ReadError, "its ZFS pools could not be read") {
		t.Errorf("the pool kept from the last read: %+v", v.Pools)
	}
	c, _ := f.machines.Cluster(t.Context(), id)
	if !c.Reachable {
		t.Error("a member's storage that cannot be read fails the cluster's read")
	}
	if level, _ := f.flag(t, poolHealthFlag(id, "lab-1", "tank")); level != flags.ActNow {
		t.Error("the flag of a pool that cannot be read clears")
	}
	// Read again, the pool is gone, and so is its flag.
	pc.Update(func(s *proxmoxtest.State) { s.Fail = nil })
	f.observeOnce(t)
	if v := f.storageView(t, id); len(v.Pools) != 0 {
		t.Errorf("the pool gone: %+v", v.Pools)
	}
	if level, _ := f.flag(t, poolHealthFlag(id, "lab-1", "tank")); level != "" {
		t.Error("the flag of a pool gone stays")
	}
}

func TestAMemberWhoseStorageIsSlowFailsNoReadOfItsCluster(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	pc, id := f.storageCluster(t)
	f.machines.readTimeout = time.Second
	pc.Update(func(s *proxmoxtest.State) {
		s.Slow = map[string]time.Duration{"/nodes/lab-2/storage": 10 * time.Second}
	})
	f.observeOnce(t)
	c, err := f.machines.Cluster(t.Context(), id)
	if err != nil || !c.Reachable || c.MissedReads != 0 || c.ReadError != "" {
		t.Errorf("the cluster, whose member's storage is slow: %+v %v", c, err)
	}
	v := f.storageView(t, id)
	if r := v.Reads[1]; r.Member != "lab-2" || !strings.Contains(r.Error, "its storage could not be read") || r.ReadAt.IsZero() {
		t.Errorf("lab-2's slow read: %+v", r)
	}
	if r := v.Reads[0]; r.Member != "lab-1" || r.Error != "" {
		t.Errorf("lab-1's read: %+v", r)
	}
}

func TestCephIsFlaggedByItsOwnHealth(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	pc, id := f.storageCluster(t)
	for _, tc := range []struct {
		health string
		level  flags.Level
	}{{"HEALTH_WARN", flags.Attention}, {"HEALTH_ERR", flags.ActNow}, {"HEALTH_OK", ""}} {
		pc.Update(func(s *proxmoxtest.State) {
			s.Ceph = &proxmox.Ceph{Health: tc.health, Checks: []string{"1 osds down", "Degraded data redundancy"}}
		})
		f.observeOnce(t)
		level, message := f.flag(t, cephFlag(id))
		if level != tc.level || (level != "" && message != "Ceph on the cluster office reports "+tc.health+": 1 osds down; Degraded data redundancy.") {
			t.Errorf("Ceph at %s: %s %q", tc.health, level, message)
		}
	}
	// Ceph that does not answer keeps its flag and last health.
	pc.Update(func(s *proxmoxtest.State) { s.Ceph = &proxmox.Ceph{Health: "HEALTH_ERR"} })
	f.observeOnce(t)
	pc.Update(func(s *proxmoxtest.State) { s.Fail = map[string]int{"/cluster/ceph/status": 500} })
	f.observeOnce(t)
	if level, _ := f.flag(t, cephFlag(id)); level != flags.ActNow {
		t.Error("the Ceph flag clears when its health cannot be read")
	}
	if c := f.storageView(t, id).Ceph; c == nil || c.Health != "HEALTH_ERR" || !strings.Contains(c.Error, "its health could not be read") {
		t.Errorf("Ceph kept from the last read: %+v", c)
	}
	// A cluster that no longer uses its Ceph has no flag of it.
	pc.Update(func(s *proxmoxtest.State) { s.Definitions = s.Definitions[:4]; s.Fail = nil })
	f.observeOnce(t)
	if level, _ := f.flag(t, cephFlag(id)); level != "" || f.storageView(t, id).Ceph != nil {
		t.Error("Ceph no storage uses stays")
	}
}
