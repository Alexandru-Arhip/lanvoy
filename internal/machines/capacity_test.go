package machines

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox/proxmoxtest"
)

func TestAPoolIsFlaggedAt80And90PercentAndFallsBackFivePointsBelow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	pc, id := f.storageCluster(t)
	subject := poolSpaceFlag(id, "lab-1", "tank")
	fill := func(percent int64) {
		pc.Update(func(s *proxmoxtest.State) {
			p := &s.Members[0].Pools[0]
			p.Size, p.Alloc = 100<<20, percent<<20
			p.Free = p.Size - p.Alloc
		})
		f.observeOnce(t)
	}
	for _, step := range []struct {
		percent int64
		want    flags.Level
	}{
		{50, ""},
		{85, flags.Attention},
		{92, flags.ActNow},
		{87, flags.ActNow}, // Within 5 points of 90%.
		{84, flags.Attention},
		{77, flags.Attention}, // Within 5 points of 80%.
		{74, ""},
	} {
		fill(step.percent)
		if level, _ := f.flag(t, subject); level != step.want {
			t.Errorf("at %d%%, the pool's flag is %q, want %q", step.percent, level, step.want)
		}
	}
	fill(92)
	if _, message := f.flag(t, subject); message != "The ZFS pool tank on lab-1 is 92% full: 92.0 MiB of 100.0 MiB allocated. Once it is full, its guests can no longer write." {
		t.Errorf("the act-now message: %q", message)
	}
	fill(82)
	if _, message := f.flag(t, subject); !strings.HasSuffix(message, "82% full: 82.0 MiB of 100.0 MiB allocated. ZFS slows down past 80%.") {
		t.Errorf("the attention message: %q", message)
	}
	// A pool gone takes its flag along.
	pc.Update(func(s *proxmoxtest.State) { s.Members[0].Pools = nil })
	f.observeOnce(t)
	if level, _ := f.flag(t, subject); level != "" {
		t.Error("the flag of a pool gone stays")
	}
}

func TestAThinPoolIsFlaggedByItsDataOrMetadataWhicheverIsFuller(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	pc, id := f.storageCluster(t)
	subject := thinPoolSpaceFlag(id, "lab-1", "pve/data")
	pc.Update(func(s *proxmoxtest.State) {
		p := &s.Members[0].ThinPools[0]
		p.Size, p.Used, p.MetadataSize, p.MetadataUsed = 100<<24, 50<<24, 100<<10, 95<<10
	})
	f.observeOnce(t)
	if level, message := f.flag(t, subject); level != flags.ActNow ||
		message != "The LVM thin pool pve/data on lab-1 is 95% full in its metadata: 95.0 KiB of 100.0 KiB used. Once it is full, its guests' disks fail." {
		t.Errorf("the thin pool's flag: %s %q", level, message)
	}
	pc.Update(func(s *proxmoxtest.State) {
		p := &s.Members[0].ThinPools[0]
		p.Used, p.MetadataUsed = 81<<24, 25<<10
	})
	f.observeOnce(t)
	// From act now at 95%, its metadata at 25% and its data at 81%: it
	// falls to attention, by its data.
	if level, message := f.flag(t, subject); level != flags.Attention || !strings.Contains(message, "81% full in its data") {
		t.Errorf("the thin pool's flag: %s %q", level, message)
	}
}

func TestCapacityListsPoolsApartFromTheOtherStorage(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, id := f.storageCluster(t)
	c, err := f.machines.Capacity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var pools, storage []string
	for _, p := range c.Pools {
		pools = append(pools, p.Kind+" "+p.Member+" "+p.Name)
		if p.Cluster != id || p.ClusterName == "" {
			t.Errorf("the pool %s is on the cluster %d %q", p.Name, p.Cluster, p.ClusterName)
		}
	}
	for _, st := range c.Storage {
		storage = append(storage, st.Kind+" "+st.Member+" "+st.Name)
	}
	slices.Sort(pools)
	slices.Sort(storage)
	if want := []string{"lvm-thin lab-1 pve/data", "zfs lab-1 tank"}; !slices.Equal(pools, want) {
		t.Errorf("the pools are %q, want %q", pools, want)
	}
	// A shared storage shows once; ZFS and thin pools' storage shows as
	// their pools.
	if want := []string{"dir lab-1 local", "dir lab-2 local", "nfs  nas", "rbd  ceph-vm"}; !slices.Equal(storage, want) {
		t.Errorf("the other storage is %q, want %q", storage, want)
	}
	thin := c.Pools[slices.IndexFunc(c.Pools, func(p StorageCapacity) bool { return p.Kind == ThinPool })]
	if thin.Size != 8<<30 || thin.Used != 3<<30 || thin.MetadataSize != 1<<20 || thin.MetadataUsed != 1<<18 {
		t.Errorf("the thin pool: %+v", thin)
	}
}

func TestAMembersCapacityCountsWhatItsRunningGuestsAreGiven(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	g.pc.Update(func(s *proxmoxtest.State) { s.Members[0].Load = 0.25 })
	g.observeOnce(t)
	members := func() map[string]MemberCapacity {
		c, err := g.machines.Capacity(t.Context())
		if err != nil || len(c.Clusters) != 1 {
			t.Fatalf("the capacity: %+v %v", c, err)
		}
		out := map[string]MemberCapacity{}
		for _, m := range c.Clusters[0].Members {
			out[m.Name] = m
		}
		return out
	}
	lab1 := members()["lab-1"]
	if lab1.Cores != 2 || lab1.CPUsGiven != 3 || lab1.Load != 0.25 || lab1.Memory != 4<<30 || lab1.MemoryGiven != 2<<30+512<<20 ||
		lab1.MemoryUsed != 1<<30 || !lab1.Online || lab1.InMaintenance || lab1.Machine == 0 {
		t.Errorf("lab-1: %+v", lab1)
	}
	if lab2 := members()["lab-2"]; lab2.CPUsGiven != 0 || lab2.MemoryGiven != 0 {
		t.Errorf("lab-2, holding no guest: %+v", lab2)
	}
	// A stopped guest counts nowhere.
	g.pc.Update(func(s *proxmoxtest.State) { s.Guests[1].State = "stopped" })
	g.observeOnce(t)
	if lab1 := members()["lab-1"]; lab1.CPUsGiven != 2 || lab1.MemoryGiven != 2<<30 {
		t.Errorf("lab-1, with web stopped: %+v", lab1)
	}
}

func TestAClusterWhoseOtherMembersCouldNotHoldItsLargestIsFlaggedUntilTheyCan(t *testing.T) {
	t.Parallel()
	g := newGuestFixture(t)
	ctx := t.Context()
	// The record keeps times to the microsecond.
	at := time.Now().Truncate(time.Microsecond)
	g.machines.now = func() time.Time { return at }
	subject := clusterRoomFlag(g.cluster.ID)
	reckoning := func() Reckoning {
		r, err := g.machines.reckoning(ctx, g.cluster.ID)
		if err != nil || r == nil {
			t.Fatalf("the reckoning: %+v %v", r, err)
		}
		return *r
	}

	// lab-1 holds db, 2 GiB, and web, 512 MiB; lab-2, nothing: it could
	// hold both.
	g.observeOnce(t)
	if r := reckoning(); r.Member != "lab-1" || !r.Holds || r.Why != "" || !r.At.Equal(at) {
		t.Errorf("the reckoning: %+v", r)
	}
	if level, _ := g.flag(t, subject); level != "" {
		t.Error("a cluster with room is flagged")
	}

	// lab-2 runs big, 2 GiB, so it has room for db, not for web as well.
	g.pc.Update(func(s *proxmoxtest.State) {
		big := s.Guests[1]
		big.ID, big.UID, big.Name, big.Node, big.Memory = 102, "", "big", "lab-2", 2<<30
		big.Cards = []proxmox.Card{{Name: "net0", MAC: "bc:24:11:00:00:07", Bridge: "vmbr0"}}
		big.Disks = []proxmox.Disk{{Name: "rootfs", Storage: "local-lvm", Volume: "vm-102-disk-0", Size: 8 << 30}}
		big.Interfaces = nil
		s.Guests = append(s.Guests, big)
	})
	at = at.Add(time.Minute) // Sooner than 5 minutes: the guests changed.
	g.observeOnce(t)
	r := reckoning()
	if r.Member != "lab-1" || r.Holds || !strings.Contains(r.Why, "web") || !strings.Contains(r.Why, "lab-2") || !r.At.Equal(at) {
		t.Errorf("the reckoning with big on lab-2: %+v", r)
	}
	level, message := g.flag(t, subject)
	if level != flags.Attention || !strings.HasPrefix(message, "The other members of the cluster office could not hold every guest of lab-1, its largest member, if it went down: web (") ||
		!strings.Contains(message, "not given to running guests") || !strings.HasSuffix(message, "Its maintenance would refuse to start.") {
		t.Errorf("the flag: %s %q", level, message)
	}

	// Nothing changed: no reckoning until 5 minutes passed.
	at = at.Add(time.Minute)
	g.observeOnce(t)
	if r := reckoning(); r.At.Equal(at) {
		t.Error("an unchanged cluster was reckoned again within 5 minutes")
	}
	at = at.Add(ReckonEvery)
	g.observeOnce(t)
	if r := reckoning(); !r.At.Equal(at) {
		t.Errorf("the cluster was not reckoned again after 5 minutes: %v", r.At)
	}

	// big stops: lab-2 has room again, and the flag clears.
	g.pc.Update(func(s *proxmoxtest.State) { s.Guests[len(s.Guests)-1].State = "stopped" })
	g.observeOnce(t)
	if r := reckoning(); !r.Holds {
		t.Errorf("the reckoning with big stopped: %+v", r)
	}
	if level, _ := g.flag(t, subject); level != "" {
		t.Error("the flag stays once the other members have room")
	}
}

func TestAClusterOfOneIsNotReckoned(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.withCluster(t, false)
	creds := f.debianKey()
	f.connected(t)
	f.connectCluster(t, f.lab1.address, &creds)
	f.observeOnce(t)
	c, err := f.machines.Capacity(t.Context())
	if err != nil || len(c.Clusters) != 1 || c.Clusters[0].Reckoning != nil || len(c.Clusters[0].Members) != 1 {
		t.Errorf("the capacity of a cluster of one: %+v %v", c, err)
	}
	for _, fl := range f.flagged(t) {
		if fl.Kind() == "cluster room" {
			t.Errorf("a cluster of one is flagged: %+v", fl)
		}
	}
}
