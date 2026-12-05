package proxmox

import (
	"context"
	"fmt"
	"maps"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// StorageDefinition is one storage as the cluster's storage configuration
// defines it: its name, type and what backs it, the members it is limited
// to, empty for every member, and whether it is switched off. Only the
// fields its type uses are set.
type StorageDefinition struct {
	Name     string
	Type     string
	Content  []string `json:",omitempty"`
	Nodes    []string `json:",omitempty"`
	Disabled bool     `json:",omitempty"`
	Path     string   `json:",omitempty"` // A folder's.
	Pool     string   `json:",omitempty"` // A ZFS or Ceph pool's, as tank/data.
	VG       string   `json:",omitempty"` // An LVM volume group's.
	ThinPool string   `json:",omitempty"` // An LVM thin pool's.
	Server   string   `json:",omitempty"` // An NFS, CIFS or backup server's.
	Export   string   `json:",omitempty"` // An NFS export's.
	Share    string   `json:",omitempty"` // A CIFS share's.
	MonHost  string   `json:",omitempty"` // An outside Ceph's monitors; empty for the cluster's own Ceph.
	FSName   string   `json:",omitempty"` // A CephFS file system's.
	Store    string   `json:",omitempty"` // A backup server's datastore.
}

// OwnCeph reports whether the storage uses the cluster's own Ceph, whose
// health the cluster reports.
func (d StorageDefinition) OwnCeph() bool {
	return (d.Type == "rbd" || d.Type == "cephfs") && d.MonHost == ""
}

// StorageDefinitions reads the cluster's storage configuration.
func (c *Client) StorageDefinitions(ctx context.Context) ([]StorageDefinition, error) {
	var entries []struct {
		Storage  string `json:"storage"`
		Type     string `json:"type"`
		Content  string `json:"content"`
		Nodes    string `json:"nodes"`
		Disable  int    `json:"disable"`
		Path     string `json:"path"`
		Pool     string `json:"pool"`
		VGName   string `json:"vgname"`
		ThinPool string `json:"thinpool"`
		Server   string `json:"server"`
		Export   string `json:"export"`
		Share    string `json:"share"`
		MonHost  string `json:"monhost"`
		FSName   string `json:"fs-name"`
		Store    string `json:"datastore"`
	}
	if err := c.get(ctx, "/storage", &entries); err != nil {
		return nil, err
	}
	out := make([]StorageDefinition, 0, len(entries))
	for _, e := range entries {
		out = append(out, StorageDefinition{
			Name: e.Storage, Type: e.Type, Content: list(e.Content), Nodes: list(e.Nodes), Disabled: e.Disable == 1,
			Path: e.Path, Pool: e.Pool, VG: e.VGName, ThinPool: e.ThinPool, Server: e.Server, Export: e.Export,
			Share: e.Share, MonHost: e.MonHost, FSName: e.FSName, Store: e.Store,
		})
	}
	return out, nil
}

// list splits a comma-separated list, as the storage configuration writes
// them.
func list(text string) []string {
	var out []string
	for item := range strings.SplitSeq(text, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// StorageState is one storage as a member reports it now: whether it is
// switched on for the member, whether the member can use it, and its space.
type StorageState struct {
	Name    string
	Type    string
	Enabled bool
	Active  bool
	Shared  bool
	Size    int64
	Used    int64
}

// StorageStates reads the state of each storage a member may use.
func (c *Client) StorageStates(ctx context.Context, node string) ([]StorageState, error) {
	var entries []struct {
		Storage string `json:"storage"`
		Type    string `json:"type"`
		Enabled int    `json:"enabled"`
		Active  int    `json:"active"`
		Shared  int    `json:"shared"`
		Total   int64  `json:"total"`
		Used    int64  `json:"used"`
	}
	if err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/storage", &entries); err != nil {
		return nil, err
	}
	out := make([]StorageState, 0, len(entries))
	for _, e := range entries {
		out = append(out, StorageState{Name: e.Storage, Type: e.Type, Enabled: e.Enabled == 1, Active: e.Active == 1, Shared: e.Shared == 1,
			Size: e.Total, Used: e.Used})
	}
	return out, nil
}

// Pool is one ZFS pool of a member, as zpool status gives it: its health,
// ONLINE when nothing is wrong, its space, what is wrong and what to do
// about it, its last scan, its data errors and its devices.
type Pool struct {
	Name   string
	Health string
	Size   int64
	Alloc  int64
	Free   int64
	Status string `json:",omitempty"`
	Action string `json:",omitempty"`
	// Scan is the pool's last scrub or resilver, as zpool writes it; empty
	// when none ran.
	Scan string `json:",omitempty"`
	// Errors says what data the pool lost: "No known data errors" when it
	// lost none.
	Errors  string
	Devices []Device
}

// NoDataErrors is what a pool that lost no data says of its errors.
const NoDataErrors = "No known data errors"

// Device is one device of a pool: a disk, or a group of them, as a mirror,
// with the errors each met. Message is what zpool adds, as "was /dev/sdb"
// for a disk that went missing.
type Device struct {
	Name     string
	State    string
	Read     int64
	Write    int64
	Checksum int64
	Message  string   `json:",omitempty"`
	Disk     bool     `json:",omitempty"`
	Devices  []Device `json:",omitempty"`
}

// device is how Proxmox VE gives a pool's device. It reads the error counts
// zpool abbreviates, as 1.2K, as their leading number.
type device struct {
	Name     string   `json:"name"`
	State    string   `json:"state"`
	Read     float64  `json:"read"`
	Write    float64  `json:"write"`
	Checksum float64  `json:"cksum"`
	Message  string   `json:"msg"`
	Leaf     int      `json:"leaf"`
	Children []device `json:"children"`
}

func (d device) device() Device {
	out := Device{Name: d.Name, State: d.State, Read: count(d.Read), Write: count(d.Write), Checksum: count(d.Checksum),
		Message: d.Message, Disk: d.Leaf == 1}
	for _, child := range d.Children {
		out.Devices = append(out.Devices, child.device())
	}
	return out
}

// count is an error count as Proxmox VE gives it: one zpool abbreviated, as
// 1.2K, comes as 1.2, so it is rounded up and never reads as none.
func count(n float64) int64 {
	return int64(math.Ceil(n))
}

// Pools reads a member's ZFS pools, each with its status.
func (c *Client) Pools(ctx context.Context, node string) ([]Pool, error) {
	base := "/nodes/" + url.PathEscape(node) + "/disks/zfs"
	var entries []struct {
		Name   string `json:"name"`
		Health string `json:"health"`
		Size   int64  `json:"size"`
		Alloc  int64  `json:"alloc"`
		Free   int64  `json:"free"`
	}
	if err := c.get(ctx, base, &entries); err != nil {
		return nil, err
	}
	out := make([]Pool, 0, len(entries))
	for _, e := range entries {
		var detail struct {
			State    string   `json:"state"`
			Status   string   `json:"status"`
			Action   string   `json:"action"`
			Scan     string   `json:"scan"`
			Errors   string   `json:"errors"`
			Children []device `json:"children"`
		}
		if err := c.get(ctx, base+"/"+url.PathEscape(e.Name), &detail); err != nil {
			return nil, fmt.Errorf("read the pool %s: %w", e.Name, err)
		}
		p := Pool{Name: e.Name, Health: e.Health, Size: e.Size, Alloc: e.Alloc, Free: e.Free, Status: detail.Status,
			Action: detail.Action, Scan: detail.Scan, Errors: detail.Errors}
		if detail.State != "" {
			p.Health = detail.State
		}
		for _, d := range detail.Children {
			p.Devices = append(p.Devices, d.device())
		}
		out = append(out, p)
	}
	return out, nil
}

// VolumeGroup is one LVM volume group of a member.
type VolumeGroup struct {
	Name string
	Size int64
	Free int64
}

// VolumeGroups reads a member's LVM volume groups.
func (c *Client) VolumeGroups(ctx context.Context, node string) ([]VolumeGroup, error) {
	var tree struct {
		Children []struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
			Free int64  `json:"free"`
		} `json:"children"`
	}
	if err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/disks/lvm", &tree); err != nil {
		return nil, err
	}
	out := make([]VolumeGroup, 0, len(tree.Children))
	for _, vg := range tree.Children {
		out = append(out, VolumeGroup{Name: vg.Name, Size: vg.Size, Free: vg.Free})
	}
	return out, nil
}

// ThinPool is one LVM thin pool of a member: its data and the metadata that
// maps it, each with what is used of it.
type ThinPool struct {
	Name         string
	VG           string
	Size         int64
	Used         int64
	MetadataSize int64
	MetadataUsed int64
}

// ThinPools reads a member's LVM thin pools.
func (c *Client) ThinPools(ctx context.Context, node string) ([]ThinPool, error) {
	var entries []struct {
		LV           string `json:"lv"`
		VG           string `json:"vg"`
		Size         int64  `json:"lv_size"`
		Used         int64  `json:"used"`
		MetadataSize int64  `json:"metadata_size"`
		MetadataUsed int64  `json:"metadata_used"`
	}
	if err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/disks/lvmthin", &entries); err != nil {
		return nil, err
	}
	out := make([]ThinPool, 0, len(entries))
	for _, e := range entries {
		out = append(out, ThinPool{Name: e.LV, VG: e.VG, Size: e.Size, Used: e.Used, MetadataSize: e.MetadataSize, MetadataUsed: e.MetadataUsed})
	}
	return out, nil
}

// Location reads a member's time zone, which the dates its tools write are
// in: by its name, or else by how far its clock is from UTC now.
func (c *Client) Location(ctx context.Context, node string) (*time.Location, error) {
	var t struct {
		TimeZone  string `json:"timezone"`
		Time      int64  `json:"time"`
		LocalTime int64  `json:"localtime"`
	}
	if err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/time", &t); err != nil {
		return nil, err
	}
	if loc, err := time.LoadLocation(t.TimeZone); err == nil {
		return loc, nil
	}
	return time.FixedZone(t.TimeZone, int(t.LocalTime-t.Time)), nil
}

// Ceph is the health of the cluster's own Ceph: HEALTH_OK, HEALTH_WARN or
// HEALTH_ERR, with what each of its checks says.
type Ceph struct {
	Health string
	Checks []string `json:",omitempty"`
}

// Ceph reads the health of the cluster's own Ceph.
func (c *Client) Ceph(ctx context.Context) (Ceph, error) {
	var st struct {
		Health struct {
			Status string `json:"status"`
			Checks map[string]struct {
				Summary struct {
					Message string `json:"message"`
				} `json:"summary"`
			} `json:"checks"`
		} `json:"health"`
	}
	if err := c.get(ctx, "/cluster/ceph/status", &st); err != nil {
		return Ceph{}, err
	}
	out := Ceph{Health: st.Health.Status}
	for _, name := range slices.Sorted(maps.Keys(st.Health.Checks)) {
		out.Checks = append(out.Checks, st.Health.Checks[name].Summary.Message)
	}
	return out, nil
}

// Scan is a pool's last scrub or resilver, read from what zpool writes of
// it: its kind, whether it still runs, when it ended, or started while it
// runs, what it repaired, as zpool writes sizes, and the errors it could not
// repair. At is zero when it never ran or its date could not be read.
type Scan struct {
	Kind       string // "scrub" or "resilver".
	InProgress bool
	Canceled   bool
	At         time.Time
	Repaired   string
	Errors     int
}

// zpoolDate is how zpool writes a date, once runs of spaces are one.
const zpoolDate = `\w{3} \w{3} \d{1,2} \d\d:\d\d:\d\d \d{4}`

var (
	scanDone     = regexp.MustCompile(`^(scrub repaired|resilvered) (\S+) in \S+ with (\d+) errors on (` + zpoolDate + `)`)
	scanRunning  = regexp.MustCompile(`^(scrub|resilver) in progress since (` + zpoolDate + `)`)
	scanCanceled = regexp.MustCompile(`^(scrub|resilver) canceled on (` + zpoolDate + `)`)
)

// ParseScan reads a pool's last scan, whose date is in the member's time
// zone. It reports false for a pool never scanned, or a scan it cannot read.
func ParseScan(text string, loc *time.Location) (Scan, bool) {
	text = strings.Join(strings.Fields(text), " ")
	date := func(s string) time.Time {
		t, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", s, loc)
		if err != nil {
			return time.Time{}
		}
		return t
	}
	if m := scanDone.FindStringSubmatch(text); m != nil {
		kind := "scrub"
		if m[1] == "resilvered" {
			kind = "resilver"
		}
		errs, _ := strconv.Atoi(m[3])
		return Scan{Kind: kind, At: date(m[4]), Repaired: m[2], Errors: errs}, true
	}
	if m := scanRunning.FindStringSubmatch(text); m != nil {
		return Scan{Kind: m[1], InProgress: true, At: date(m[2])}, true
	}
	if m := scanCanceled.FindStringSubmatch(text); m != nil {
		return Scan{Kind: m[1], Canceled: true, At: date(m[2])}, true
	}
	return Scan{}, false
}

// RepairedAny reports whether a finished scrub repaired anything.
func (s Scan) RepairedAny() bool {
	return s.Kind == "scrub" && !s.InProgress && !s.Canceled && s.Repaired != "" && strings.TrimRight(s.Repaired, "0.B") != ""
}
