package proxmox

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// NodeDisk is one disk of a member, as Proxmox VE lists it, with its
// partitions. Used is what Proxmox VE says uses it: empty for nothing,
// "partitions" for a disk whose partitions say, a filesystem's type, or
// what holds it, as "ZFS", "LVM", "mounted" or "Device Mapper".
type NodeDisk struct {
	Path       string
	Size       int64
	Model      string `json:",omitempty"`
	Serial     string `json:",omitempty"`
	Kind       string `json:",omitempty"` // hdd, ssd, nvme, usb; empty when unknown.
	Health     string `json:",omitempty"` // As SMART reports it; empty when unknown.
	Used       string `json:",omitempty"`
	Mounted    bool   `json:",omitempty"`
	OSD        bool   `json:",omitempty"` // A Ceph disk's.
	Partitions []DiskPartition
}

// DiskPartition is one partition of a member's disk.
type DiskPartition struct {
	Path    string
	Size    int64
	Used    string `json:",omitempty"`
	Mounted bool   `json:",omitempty"`
}

// known drops the words Proxmox VE gives for what it does not know.
func known(s string) string {
	switch strings.ToLower(s) {
	case "unknown", "n/a":
		return ""
	}
	return s
}

// Disks lists a member's disks, each with its partitions.
func (c *Client) Disks(ctx context.Context, node string) ([]NodeDisk, error) {
	var entries []struct {
		DevPath string `json:"devpath"`
		Parent  string `json:"parent"`
		Size    int64  `json:"size"`
		Model   string `json:"model"`
		Serial  string `json:"serial"`
		Type    string `json:"type"`
		Health  string `json:"health"`
		Used    string `json:"used"`
		Mounted int    `json:"mounted"`
		OSDID   *int   `json:"osdid"`
	}
	if err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/disks/list?include-partitions=1", &entries); err != nil {
		return nil, err
	}
	var out []NodeDisk
	for _, e := range entries {
		if e.Parent != "" || e.Type == "partition" {
			continue
		}
		out = append(out, NodeDisk{Path: e.DevPath, Size: e.Size, Model: known(e.Model), Serial: known(e.Serial), Kind: known(e.Type),
			Health: known(e.Health), Used: e.Used, Mounted: e.Mounted == 1, OSD: e.OSDID != nil && *e.OSDID >= 0})
	}
	for _, e := range entries {
		if e.Parent == "" {
			continue
		}
		i := slices.IndexFunc(out, func(d NodeDisk) bool { return d.Path == e.Parent })
		if i < 0 {
			continue
		}
		out[i].Partitions = append(out[i].Partitions, DiskPartition{Path: e.DevPath, Size: e.Size, Used: e.Used, Mounted: e.Mounted == 1})
	}
	slices.SortFunc(out, func(a, b NodeDisk) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// The layouts of a ZFS pool, as Proxmox VE names them.
const (
	Mirror         = "mirror"
	StripedMirrors = "raid10"
	RAIDZ          = "raidz"
	RAIDZ2         = "raidz2"
	RAIDZ3         = "raidz3"
)

// ZFSPool is the storage type of a ZFS pool's storage.
const ZFSPool = "zfspool"

// PoolContent is what a pool's storage holds: guests' disks and containers.
var PoolContent = []string{"images", "rootdir"}

// CreatePool creates a ZFS pool on a member's disks, which must be empty,
// with Proxmox VE's sector size and compression, and has the member import
// it at every start. With addStorage, Proxmox VE also adds it to the
// cluster as the storage of its name, or adds the member to that storage
// when it uses the same pool on other members.
func (c *Client) CreatePool(ctx context.Context, node, name, layout string, disks []string, addStorage bool) error {
	form := url.Values{"name": {name}, "raidlevel": {layout}, "devices": {strings.Join(disks, ",")}}
	if addStorage {
		form.Set("add_storage", "1")
	}
	return c.send(ctx, http.MethodPost, "/nodes/"+url.PathEscape(node)+"/disks/zfs", form, nil)
}

// DestroyPool destroys a member's ZFS pool and wipes its disks. A storage
// that uses it loses the member, or is removed when the member was its
// only one.
func (c *Client) DestroyPool(ctx context.Context, node, name string) error {
	return c.send(ctx, http.MethodDelete, "/nodes/"+url.PathEscape(node)+"/disks/zfs/"+url.PathEscape(name)+
		"?cleanup-config=1&cleanup-disks=1", url.Values{}, nil)
}

// AddPoolStorage adds a member's ZFS pool to the cluster as the storage of
// its name, for guests' disks and containers; or, when that storage uses
// the same pool on other members, adds the member to it, as Proxmox VE's
// own step does. Another storage of that name is refused.
func (c *Client) AddPoolStorage(ctx context.Context, node, name string) error {
	defs, err := c.StorageDefinitions(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(defs, func(d StorageDefinition) bool { return d.Name == name })
	if i < 0 {
		return c.send(ctx, http.MethodPost, "/storage", url.Values{
			"storage": {name}, "type": {ZFSPool}, "pool": {name}, "nodes": {node}, "content": {strings.Join(PoolContent, ",")},
		}, nil)
	}
	d := defs[i]
	switch {
	case d.Type != ZFSPool || d.Pool != name:
		return fmt.Errorf("the storage %s exists already, and does not use the pool %s", name, name)
	case len(d.Nodes) == 0 || slices.Contains(d.Nodes, node):
		return nil
	}
	return c.send(ctx, http.MethodPut, "/storage/"+url.PathEscape(name), url.Values{"nodes": {strings.Join(append(d.Nodes, node), ",")}}, nil)
}
