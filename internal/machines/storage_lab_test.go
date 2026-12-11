//go:build lab && install

package machines

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// labPoolMember holds the lab's ZFS pool on two of its empty disks, which
// make lab-up gives it with the serial numbers zfs-b, zfs-c and zfs-d.
const labPoolMember = "lab-m1"

// labStorage has Lanvoy create a ZFS mirror on lab-m1's disks zfs-b and
// zfs-c, the second holding a filesystem it wipes once approved, and add it
// to the cluster, where Lanvoy creates the container lab-zfs; after a scrub,
// the pool shows its health, disks, scrub, space and lab-zfs, beside the
// member's system pool. Destroying the pool is refused while lab-zfs is on
// it. Filled past 80% and then 90%, the pool is flagged for attention, then
// to act on now, and emptied, its flag clears. zfs-c pulled from the running member flags the pool as degraded,
// naming lab-zfs; Lanvoy replaces it with zfs-d, the pool rebuilds and its
// flag clears. Once lab-zfs is deleted, Lanvoy destroys the pool and its
// disks are empty again; an LVM thin pool made by hand on zfs-b then shows
// as observed.
func labStorage(t *testing.T, svc *Service, engine *changes.Engine, grace int64, c Cluster) {
	ctx := t.Context()
	var m1 Machine
	for _, m := range c.Status.Members {
		if m.Name == labPoolMember {
			var err error
			if m1, err = svc.Machine(ctx, m.Machine); err != nil {
				t.Fatal(err)
			}
		}
	}
	if m1.ID == 0 {
		t.Fatalf("the cluster has no member %s", labPoolMember)
	}
	run := func(script string) string {
		t.Helper()
		out, err := svc.runAsLanvoy(ctx, m1, "sudo -n sh -c '"+script+"'", nil)
		if err != nil {
			t.Fatalf("%s on %s: %v: %s", script, labPoolMember, err, out)
		}
		return string(out)
	}
	// path is where the member finds the disk of a serial number.
	path := func(serial string) string {
		t.Helper()
		return strings.TrimSpace(run("readlink -f /dev/disk/by-id/virtio-" + serial))
	}
	zfsB, zfsC, zfsD := path("zfs-b"), path("zfs-c"), path("zfs-d")
	view := func() StorageView {
		t.Helper()
		if err := svc.observeCluster(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
		now, err := svc.Cluster(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		v, err := svc.ClusterStorage(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	poolNamed := func(v StorageView, name string) *PoolEntry {
		for i, p := range v.Pools {
			if p.Member == labPoolMember && p.Name == name {
				return &v.Pools[i]
			}
		}
		return nil
	}
	pool := func(v StorageView) *PoolEntry { return poolNamed(v, "tank") }
	flag := func(subject string) (flags.Level, string) {
		t.Helper()
		raised, err := svc.flags.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range raised {
			if f.Subject == subject {
				return f.Level, f.Message
			}
		}
		return "", ""
	}
	// until reads the cluster every few seconds until done holds.
	until := func(what string, within time.Duration, done func(StorageView) bool) StorageView {
		t.Helper()
		began := time.Now()
		for {
			v := view()
			if done(v) {
				t.Logf("%s after %s", what, time.Since(began).Round(time.Second))
				return v
			}
			if time.Since(began) > within {
				t.Fatalf("%s: not within %s; %s", what, within, run("zpool status -P; pvesm status"))
			}
			time.Sleep(5 * time.Second)
		}
	}
	use := func(disk string) MemberDisk {
		t.Helper()
		listed, err := svc.MemberDisks(ctx, c.ID, m1.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range listed {
			if d.Path == disk {
				return d
			}
		}
		t.Fatalf("%s lists no disk %s: %+v", labPoolMember, disk, listed)
		return MemberDisk{}
	}
	healthFlag := poolHealthFlag(c.ID, labPoolMember, "tank")

	// zfs-c holds a filesystem, which Lanvoy wipes once approved; the
	// system's disk serves no pool.
	run("sgdisk -n1:0:+100M " + zfsC + " >/dev/null && udevadm settle && mkfs.ext4 -q " + zfsC + "1 && udevadm settle")
	offered, err := svc.MemberDisks(ctx, c.ID, m1.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range offered {
		t.Logf("%s: %s %s%s", d.Text(), d.Use, d.Holds, d.Why)
	}
	if d := use(zfsB); d.Use != DiskEmpty {
		t.Errorf("zfs-b: %+v", d)
	}
	if d := use(zfsC); d.Use != DiskHoldsData || !strings.Contains(d.Holds, "ext4") {
		t.Errorf("zfs-c: %+v", d)
	}
	if d := use("/dev/vda"); d.Use != DiskInUse || d.Why != "the pool rpool uses it" {
		t.Errorf("the system's disk: %+v", d)
	}

	// Lanvoy suggests a mirror, with its reason, and creates it.
	params, err := svc.CreatePoolParametersFor(ctx, c.ID, m1.ID, "tank", "", []string{zfsB, zfsC}, true)
	if err != nil {
		t.Fatal(err)
	}
	preview, report := labStep(t, svc, engine, grace, CreatePoolKind, params)
	names := stepNames(preview.Steps)
	if len(names) != 2 || !strings.HasPrefix(names[0], "Wipe "+labPoolMember+"'s disk "+zfsC) ||
		!strings.Contains(names[1], "a mirror of "+zfsB) || !strings.Contains(names[1], "which Lanvoy suggests: "+strings.TrimSuffix(MirrorReason, ".")) {
		t.Errorf("creating tank: %q", names)
	}
	if report.State != changes.Succeeded {
		t.Fatalf("creating tank: %+v", report.Steps)
	}
	p, err := svc.CreateGuestParametersFor(ctx, grace, c.ID, GuestChoice{Kind: proxmox.Container, Release: "debian-13", Name: "lab-zfs", CPUs: 1,
		Memory: 256 << 20, Disk: 1 << 30, Storage: "tank", Bridge: "vmbr0", Subnet: 2})
	if err != nil {
		t.Fatal(err)
	}
	if p.Member != labPoolMember {
		t.Errorf("lab-zfs goes on %s, %s, not on %s, the only member with tank", p.Member, p.Reason, labPoolMember)
	}
	if _, report := labStep(t, svc, engine, grace, CreateGuestKind, p); report.State != changes.Succeeded {
		t.Fatalf("creating lab-zfs on tank: %+v", report.Steps)
	}
	run("zpool scrub -w tank")

	// The pool shows its health, disks, scrub, space and guest, beside the
	// member's system pool and its storage.
	v := view()
	tank := pool(v)
	if tank == nil {
		t.Fatalf("no pool tank on %s: %+v", labPoolMember, v.Pools)
	}
	t.Logf("tank: %s, %d of %d bytes used, disks %+v, last scan %+v, storage %v, guests %+v",
		tank.Health, tank.Alloc, tank.Size, disks(tank.Devices), tank.LastScan, tank.Storage, tank.Guests)
	diskNames := []string{}
	for _, d := range disks(tank.Devices) {
		diskNames = append(diskNames, d.Name+" "+d.State)
	}
	if tank.Health != "ONLINE" || tank.Size <= 0 || tank.Alloc <= 0 || len(diskNames) != 2 || !inPool(&tank.Pool, zfsB) || !inPool(&tank.Pool, zfsC) ||
		tank.LastScan == nil || tank.LastScan.Kind != "scrub" || tank.LastScan.InProgress || time.Since(tank.LastScan.At) > time.Hour ||
		!slices.Equal(tank.Storage, []string{"tank"}) || !slices.Equal(guestNames(tank.Guests), []string{"lab-zfs"}) {
		t.Errorf("tank: %+v; disks %v", tank, diskNames)
	}
	if rpool := poolNamed(v, "rpool"); rpool == nil || rpool.Health != "ONLINE" || !slices.Contains(rpool.Storage, "local-zfs") {
		t.Errorf("%s's system pool: %+v", labPoolMember, rpool)
	}
	if level, message := flag(healthFlag); level != "" {
		t.Errorf("the healthy pool is flagged: %q", message)
	}
	if _, err := svc.DestroyPoolParametersFor(ctx, c.ID, m1.ID, "tank"); err == nil || !strings.Contains(err.Error(), "holds disks of lab-zfs") {
		t.Errorf("destroying tank with lab-zfs on it: %v", err)
	}

	// Filled with random data, which ZFS cannot compress, past 80% and then
	// 90% of its size, the pool is flagged for attention, then to act on
	// now; emptied, its flag clears.
	spaceFlag := poolSpaceFlag(c.ID, labPoolMember, "tank")
	fillTo := func(share float64) {
		t.Helper()
		now := pool(view())
		if more := int64(share*float64(now.Size)) - now.Alloc; more > 0 {
			run(fmt.Sprintf("dd if=/dev/urandom of=/tank/fill-%d bs=1M count=%d conv=fsync status=none && zpool sync tank", time.Now().UnixNano(), more>>20+1))
		}
	}
	spaceLevel := func(want flags.Level) func(StorageView) bool {
		return func(StorageView) bool {
			level, _ := flag(spaceFlag)
			return level == want
		}
	}
	fillTo(0.83)
	until("the pool flagged for attention at 83%", time.Minute, spaceLevel(flags.Attention))
	fillTo(0.92)
	until("the pool flagged to act on now at 92%", time.Minute, spaceLevel(flags.ActNow))
	if _, message := flag(spaceFlag); !strings.HasPrefix(message, "The ZFS pool tank on "+labPoolMember+" is 9") ||
		!strings.HasSuffix(message, "Once it is full, its guests can no longer write.") {
		t.Errorf("the full pool's flag: %q", message)
	}
	run("rm -f /tank/fill-* && zpool sync tank")
	until("the emptied pool's flag cleared", 2*time.Minute, spaceLevel(""))

	// zfs-c pulled from the running member degrades the pool, which a
	// write notices at once.
	virsh(t, "detach-disk", "lanvoy-"+labPoolMember, strings.TrimPrefix(zfsC, "/dev/"), "--live")
	run("dd if=/dev/urandom of=/tank/probe bs=1M count=8 conv=fsync status=none; rm -f /tank/probe")
	v = until("the pool degraded", 2*time.Minute, func(v StorageView) bool {
		p := pool(v)
		level, _ := flag(healthFlag)
		return p != nil && p.Health != "ONLINE" && level != ""
	})
	level, message := flag(healthFlag)
	t.Logf("the flag: %s: %s", level, message)
	if level != flags.ActNow || !strings.Contains(message, "The ZFS pool tank on "+labPoolMember+" is DEGRADED, with ") ||
		!strings.Contains(message, zfsC) || !strings.Contains(message, "Guests on it: lab-zfs.") {
		t.Errorf("the degraded pool's flag: %s %q", level, message)
	}

	// Lanvoy replaces it with zfs-d; the pool rebuilds and its flag clears.
	var old string
	for _, d := range disks(pool(v).Devices) {
		if d.State != "ONLINE" {
			old = d.Name
		}
	}
	replace, err := svc.ReplaceDiskParametersFor(ctx, c.ID, m1.ID, "tank", old, zfsD)
	if err != nil {
		t.Fatal(err)
	}
	if replace.System {
		t.Errorf("tank is taken for the system pool: %+v", replace)
	}
	preview, report = labStep(t, svc, engine, grace, ReplaceDiskKind, replace)
	t.Logf("the replacement: %q", stepNames(preview.Steps))
	if report.State != changes.Succeeded {
		t.Fatalf("replacing %s: %+v", old, report.Steps)
	}
	until("the pool rebuilt", 2*time.Minute, func(v StorageView) bool {
		p := pool(v)
		level, _ := flag(healthFlag)
		return p != nil && p.Health == "ONLINE" && inPool(&p.Pool, zfsD) && level == ""
	})

	// Once lab-zfs is deleted, Lanvoy destroys the pool and wipes its
	// disks.
	id, err := svc.guestNamed(ctx, c.ID, "lab-zfs")
	if err != nil || id == 0 {
		t.Fatalf("lab-zfs is not recorded: %v", err)
	}
	if _, report := labStep(t, svc, engine, grace, DeleteGuestKind, DeleteGuestParameters{Machine: id, RequestedBy: grace}); report.State != changes.Succeeded {
		t.Fatalf("deleting lab-zfs: %+v", report.Steps)
	}
	destroy, err := svc.DestroyPoolParametersFor(ctx, c.ID, m1.ID, "tank")
	if err != nil {
		t.Fatal(err)
	}
	preview, report = labStep(t, svc, engine, grace, DestroyPoolKind, destroy)
	t.Logf("the destruction: %q, destroying %v", stepNames(preview.Steps), preview.Steps[0].Effects.Destroys)
	if report.State != changes.Succeeded {
		t.Fatalf("destroying tank: %+v", report.Steps)
	}
	if v := view(); pool(v) != nil || slices.ContainsFunc(v.Storage, func(e StorageEntry) bool { return e.Name == "tank" }) {
		t.Errorf("the pool or its storage stays: %+v %+v", v.Pools, v.Storage)
	}
	for _, disk := range []string{zfsB, zfsD} {
		if d := use(disk); d.Use != DiskEmpty {
			t.Errorf("%s after the destruction: %+v", disk, d)
		}
	}

	// An LVM thin pool made by hand shows as observed.
	run("pvcreate -q -y " + zfsB + " && vgcreate -q lab-vg " + zfsB + " && lvcreate -q -y -L 1G -T lab-vg/thin && " +
		"pvesm add lvmthin lab-thin --vgname lab-vg --thinpool thin --nodes " + labPoolMember + " --content images,rootdir")
	v = until("lab-thin listed", 2*time.Minute, func(v StorageView) bool {
		i := slices.IndexFunc(v.Storage, func(e StorageEntry) bool { return e.Name == "lab-thin" })
		return i >= 0 && slices.ContainsFunc(v.Storage[i].Members, func(m StorageOnMember) bool { return m.State == StorageAvailable })
	})
	thin := v.Storage[slices.IndexFunc(v.Storage, func(e StorageEntry) bool { return e.Name == "lab-thin" })]
	t.Logf("lab-thin: %s, %+v", thin.Backing, thin.Members)
	if thin.Backing != "lab-vg/thin" {
		t.Errorf("lab-thin is backed by %q", thin.Backing)
	}
	if !slices.ContainsFunc(v.VolumeGroups, func(vg VolumeGroupEntry) bool {
		return vg.Member == labPoolMember && vg.Name == "lab-vg" && vg.Size > 0
	}) ||
		!slices.ContainsFunc(v.ThinPools, func(tp ThinPoolEntry) bool {
			return tp.Member == labPoolMember && tp.VG == "lab-vg" && tp.Name == "thin" && tp.Size > 0 && tp.MetadataSize > 0
		}) {
		t.Errorf("%s's LVM: %+v %+v", labPoolMember, v.VolumeGroups, v.ThinPools)
	}
	run("pvesm remove lab-thin && lvremove -q -y lab-vg/thin && vgremove -q -y lab-vg && pvremove -q -y " + zfsB + " && wipefs -q -a " + zfsB)
}
