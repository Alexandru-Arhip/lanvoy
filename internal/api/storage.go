package api

import (
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// withStorage fills a cluster's status with its storage.
func withStorage(status *ClusterStatus, v machines.StorageView) {
	status.Storage = make([]ClusterStorage, len(v.Storage))
	for i, e := range v.Storage {
		out := ClusterStorage{
			Name: e.Name, Type: e.Type, Backing: e.Backing, Shared: e.Shared, Disabled: e.Disabled,
			Content: append([]string{}, e.Content...), Members: make([]StorageOnMember, len(e.Members)), Guests: storageGuests(e.Guests),
		}
		for j, m := range e.Members {
			out.Members[j] = StorageOnMember{Member: m.Member, State: StorageOnMemberState(m.State), Size: m.Size, Used: m.Used}
		}
		status.Storage[i] = out
	}
	status.Pools = make([]ClusterPool, len(v.Pools))
	for i, p := range v.Pools {
		out := ClusterPool{
			Member: p.Member, Name: p.Name, Health: p.Health, Size: p.Size, Used: p.Alloc, Free: p.Free, Status: optionalText(p.Status),
			Action: optionalText(p.Action), Errors: p.Errors, Scan: optionalText(p.Scan), Disks: poolDisks(p.Name, p.Devices, ""),
			Storage: append([]string{}, p.Storage...), Guests: storageGuests(p.Guests), ReadAt: p.ReadAt, ReadError: optionalText(p.ReadError),
		}
		if c := p.LastScan; c != nil {
			out.LastCheck = &PoolCheck{Kind: PoolCheckKind(c.Kind), InProgress: c.InProgress, Canceled: c.Canceled, At: optionalTime(c.At),
				Repaired: c.Repaired, Errors: c.Errors}
		}
		status.Pools[i] = out
	}
	status.VolumeGroups = make([]VolumeGroup, len(v.VolumeGroups))
	for i, vg := range v.VolumeGroups {
		status.VolumeGroups[i] = VolumeGroup{Member: vg.Member, Name: vg.Name, Size: vg.Size, Free: vg.Free}
	}
	status.ThinPools = make([]ThinPool, len(v.ThinPools))
	for i, tp := range v.ThinPools {
		status.ThinPools[i] = ThinPool{Member: tp.Member, Name: tp.Name, VolumeGroup: tp.VG, Size: tp.Size, Used: tp.Used,
			MetadataSize: tp.MetadataSize, MetadataUsed: tp.MetadataUsed}
	}
	status.StorageReads = make([]StorageRead, len(v.Reads))
	for i, r := range v.Reads {
		status.StorageReads[i] = StorageRead{Member: r.Member, ReadAt: optionalTime(r.ReadAt), Error: optionalText(r.Error)}
	}
	if c := v.Ceph; c != nil {
		status.Ceph = &CephHealth{Health: c.Health, Checks: append([]string{}, c.Checks...), ReadAt: optionalTime(c.ReadAt), Error: optionalText(c.Error)}
	}
}

func storageGuests(gs []machines.GuestOnStorage) []StorageGuest {
	out := make([]StorageGuest, len(gs))
	for i, g := range gs {
		out[i] = StorageGuest{Machine: g.Machine, Name: g.Name, Node: g.Node}
	}
	return out
}

// poolDisks lists a pool's disks, each with the group it belongs to: none
// for a disk the pool holds directly, or the groups above it, as "logs
// mirror-1".
func poolDisks(pool string, devices []proxmox.Device, group string) []PoolDisk {
	out := []PoolDisk{}
	for _, d := range devices {
		if d.Disk {
			out = append(out, PoolDisk{Name: d.Name, Group: optionalText(group), State: d.State, Read: d.Read, Write: d.Write,
				Checksum: d.Checksum, Message: optionalText(d.Message)})
			continue
		}
		inner := group
		if d.Name != pool || group != "" {
			inner = strings.TrimSpace(group + " " + d.Name)
		}
		out = append(out, poolDisks(pool, d.Devices, inner)...)
	}
	return out
}
