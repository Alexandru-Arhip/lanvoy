//go:build lab && install

package machines

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// labPoolMember holds the lab's ZFS pool on its two empty disks, which make
// lab-up gives it with the serial numbers zfs-b and zfs-c, as vdb and vdc.
const labPoolMember = "lab-m1"

// labPoolDisk is where a disk of labPoolMember lies on this computer.
func labPoolDisk(disk string) string {
	return "/var/lib/libvirt/images/lanvoy-lab/lanvoy-" + labPoolMember + "-" + disk + ".qcow2"
}

// labStorage makes a ZFS mirror by hand on lab-m1's two empty disks and adds
// it to the cluster as storage, where Lanvoy creates the container lab-zfs;
// after a scrub, the pool shows its health, disks, scrub, space and lab-zfs,
// beside the LVM storage Proxmox VE's installer made. One disk pulled from
// the running member flags the pool as degraded, naming lab-zfs, until the
// disk is back and the pool heals. lab-zfs, the storage and the pool then go,
// and the disks are empty again.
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
	pool := func(v StorageView) *PoolEntry {
		for i, p := range v.Pools {
			if p.Member == labPoolMember && p.Name == "tank" {
				return &v.Pools[i]
			}
		}
		return nil
	}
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
				t.Fatalf("%s: not within %s; %s", what, within, run("zpool status -P tank; pvesm status"))
			}
			time.Sleep(5 * time.Second)
		}
	}
	healthFlag := poolHealthFlag(c.ID, labPoolMember, "tank")

	// The pool, made by hand, and its storage.
	t.Log(run("zpool create -f tank mirror /dev/disk/by-id/virtio-zfs-b /dev/disk/by-id/virtio-zfs-c && zfs create tank/guests && " +
		"pvesm add zfspool lab-tank --pool tank/guests --nodes " + labPoolMember + " --content images,rootdir && zpool status -P tank"))
	// The cluster lists the storage once the member's status daemon has
	// read it.
	until("lab-tank listed", 2*time.Minute, func(StorageView) bool {
		now, err := svc.Cluster(ctx, c.ID)
		return err == nil && slices.ContainsFunc(now.Status.Storage, func(s proxmox.Storage) bool {
			return s.Name == "lab-tank" && s.Node == labPoolMember && s.Size > 0
		})
	})
	p, err := svc.CreateGuestParametersFor(ctx, grace, c.ID, GuestChoice{Kind: proxmox.Container, Release: "debian-13", Name: "lab-zfs", CPUs: 1,
		Memory: 256 << 20, Disk: 1 << 30, Storage: "lab-tank", Bridge: "vmbr0", Subnet: 2})
	if err != nil {
		t.Fatal(err)
	}
	if p.Member != labPoolMember {
		t.Errorf("lab-zfs goes on %s, %s, not on %s, the only member with lab-tank", p.Member, p.Reason, labPoolMember)
	}
	if _, report := labStep(t, svc, engine, grace, CreateGuestKind, p); report.State != changes.Succeeded {
		t.Fatalf("creating lab-zfs on lab-tank: %+v", report.Steps)
	}
	run("zpool scrub -w tank")

	// The pool shows its health, disks, scrub, space and guest; the LVM
	// storage the installer made shows beside it.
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
	if tank.Health != "ONLINE" || tank.Size <= 0 || tank.Alloc <= 0 || len(diskNames) != 2 ||
		!strings.Contains(strings.Join(diskNames, ","), "virtio-zfs-b") || !strings.Contains(strings.Join(diskNames, ","), "virtio-zfs-c") ||
		tank.LastScan == nil || tank.LastScan.Kind != "scrub" || tank.LastScan.InProgress || time.Since(tank.LastScan.At) > time.Hour ||
		!slices.Equal(tank.Storage, []string{"lab-tank"}) || !slices.Equal(guestNames(tank.Guests), []string{"lab-zfs"}) {
		t.Errorf("tank: %+v; disks %v", tank, diskNames)
	}
	lvm := slices.IndexFunc(v.Storage, func(e StorageEntry) bool { return e.Type == "lvmthin" })
	if lvm < 0 || v.Storage[lvm].Backing != "pve/data" ||
		!slices.ContainsFunc(v.Storage[lvm].Members, func(m StorageOnMember) bool { return m.Member == labPoolMember && m.State == StorageAvailable }) {
		t.Errorf("the installer's LVM storage: %+v", v.Storage)
	} else {
		t.Logf("%s: %+v", v.Storage[lvm].Name, v.Storage[lvm].Members)
	}
	if !slices.ContainsFunc(v.VolumeGroups, func(vg VolumeGroupEntry) bool { return vg.Member == labPoolMember && vg.Name == "pve" && vg.Size > 0 }) ||
		!slices.ContainsFunc(v.ThinPools, func(tp ThinPoolEntry) bool {
			return tp.Member == labPoolMember && tp.VG == "pve" && tp.Name == "data" && tp.Size > 0 && tp.MetadataSize > 0
		}) {
		t.Errorf("%s's LVM: %+v %+v", labPoolMember, v.VolumeGroups, v.ThinPools)
	}
	if level, message := flag(healthFlag); level != "" {
		t.Errorf("the healthy pool is flagged: %q", message)
	}

	// A disk pulled from the running member degrades the pool, which a
	// write notices at once.
	virsh(t, "detach-disk", "lanvoy-"+labPoolMember, "vdc", "--live")
	run("dd if=/dev/urandom of=/tank/probe bs=1M count=8 conv=fsync status=none; rm -f /tank/probe")
	until("the pool degraded", 2*time.Minute, func(v StorageView) bool {
		p := pool(v)
		level, _ := flag(healthFlag)
		return p != nil && p.Health != "ONLINE" && level != ""
	})
	level, message := flag(healthFlag)
	t.Logf("the flag: %s: %s", level, message)
	if level != flags.ActNow || !strings.Contains(message, "The ZFS pool tank on "+labPoolMember+" is DEGRADED, with ") ||
		!strings.Contains(message, "virtio-zfs-c") || !strings.Contains(message, "Guests on it: lab-zfs.") {
		t.Errorf("the degraded pool's flag: %s %q", level, message)
	}

	// The disk back, the pool heals and its flag clears.
	virsh(t, "attach-disk", "lanvoy-"+labPoolMember, labPoolDisk("c"), "vdc", "--live", "--subdriver", "qcow2", "--targetbus", "virtio", "--serial", "zfs-c")
	t.Log(run("udevadm settle; zpool online tank /dev/disk/by-id/virtio-zfs-c-part1 || true; zpool clear tank; zpool wait -t resilver tank; zpool status -P tank"))
	until("the pool healed", 2*time.Minute, func(v StorageView) bool {
		p := pool(v)
		level, _ := flag(healthFlag)
		return p != nil && p.Health == "ONLINE" && level == ""
	})

	// lab-zfs, the storage and the pool go, and the disks are empty again.
	id, err := svc.guestNamed(ctx, c.ID, "lab-zfs")
	if err != nil || id == 0 {
		t.Fatalf("lab-zfs is not recorded: %v", err)
	}
	if _, report := labStep(t, svc, engine, grace, DeleteGuestKind, DeleteGuestParameters{Machine: id, RequestedBy: grace}); report.State != changes.Succeeded {
		t.Fatalf("deleting lab-zfs: %+v", report.Steps)
	}
	run("pvesm remove lab-tank && zpool destroy tank && " +
		"zpool labelclear -f /dev/disk/by-id/virtio-zfs-b-part1 && zpool labelclear -f /dev/disk/by-id/virtio-zfs-c-part1 && " +
		"wipefs -a /dev/disk/by-id/virtio-zfs-b /dev/disk/by-id/virtio-zfs-c")
	if v := view(); pool(v) != nil || slices.ContainsFunc(v.Storage, func(e StorageEntry) bool { return e.Name == "lab-tank" }) {
		t.Errorf("the pool or its storage stays: %+v %+v", v.Pools, v.Storage)
	}
}
