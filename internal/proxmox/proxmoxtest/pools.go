package proxmoxtest

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// Rebuild is a pool rebuilding onto a disk that replaced another, as zpool
// replace starts it: it lasts Reads reads of the pool, then ends with the
// pool healthy, or, when it Fails, with the new disk faulted. One that
// Stalls never advances.
type Rebuild struct {
	Pool, Old, New string
	Reads          int
	Fails, Stalls  bool
	read           int
}

var (
	disksPath = regexp.MustCompile(`^/nodes/([^/]+)/disks/list$`)
	wipePath  = regexp.MustCompile(`^/nodes/([^/]+)/disks/wipedisk$`)
)

// disk returns a member's disk at path; nil for none.
func (m *Member) disk(path string) *proxmox.NodeDisk {
	for i, d := range m.Disks {
		if d.Path == path {
			return &m.Disks[i]
		}
	}
	return nil
}

// inUse says what keeps a disk from a new pool, as Proxmox VE's check does:
// anything at all on it; empty when it is free.
func inUse(d proxmox.NodeDisk) bool {
	return d.Used != "" || d.Mounted || len(d.Partitions) > 0
}

// held says whether a disk is held, as Proxmox VE's wipe refuses it:
// mounted, or held by LVM or a device mapper. A ZFS pool's disk is not.
func held(d proxmox.NodeDisk) bool {
	if d.Mounted || d.Used == "LVM" || d.Used == "Device Mapper" {
		return true
	}
	for _, p := range d.Partitions {
		if p.Mounted || p.Used == "LVM" || p.Used == "Device Mapper" {
			return true
		}
	}
	return false
}

// servePoolRead answers a member's list of disks; false for another path.
func (c *Cluster) servePoolRead(w http.ResponseWriter, path string) bool {
	match := disksPath.FindStringSubmatch(path)
	if match == nil {
		return false
	}
	m := c.reachableMember(w, match[1])
	if m == nil {
		return true
	}
	out := []map[string]any{}
	for _, d := range m.Disks {
		osd := -1
		if d.OSD {
			osd = 0
		}
		entry := map[string]any{"devpath": d.Path, "size": d.Size, "model": or(d.Model, "unknown"), "serial": or(d.Serial, "unknown"),
			"type": or(d.Kind, "unknown"), "health": or(d.Health, "UNKNOWN"), "osdid": osd, "wearout": "N/A", "gpt": flag(len(d.Partitions) > 0)}
		if d.Used != "" {
			entry["used"] = d.Used
		}
		if d.Mounted {
			entry["mounted"] = 1
		}
		out = append(out, entry)
		for _, p := range d.Partitions {
			entry := map[string]any{"devpath": p.Path, "parent": d.Path, "size": p.Size, "type": "partition", "osdid": -1}
			if p.Used != "" {
				entry["used"] = p.Used
			}
			if p.Mounted {
				entry["mounted"] = 1
			}
			out = append(out, entry)
		}
	}
	answer(w, out)
	return true
}

func or(s, otherwise string) string {
	if s == "" {
		return otherwise
	}
	return s
}

// servePoolWrite answers the writes of disks, pools and storage; false for
// another path.
func (c *Cluster) servePoolWrite(w http.ResponseWriter, method, path string, form url.Values) bool {
	switch {
	case wipePath.MatchString(path) && method == http.MethodPut:
		// The wipe declares no permissions, which leaves it to root@pam.
		refuse(w, http.StatusForbidden, "Permission check failed (user != root@pam)")
	case poolsPath.MatchString(path) && method == http.MethodPost && poolsPath.FindStringSubmatch(path)[2] == "":
		m := c.reachableMember(w, poolsPath.FindStringSubmatch(path)[1])
		if m == nil {
			return true
		}
		c.createPool(w, path, m, form)
	case poolsPath.MatchString(path) && method == http.MethodDelete:
		match := poolsPath.FindStringSubmatch(path)
		m := c.reachableMember(w, match[1])
		if m == nil {
			return true
		}
		c.destroyPool(w, path, m, match[2], form)
	case path == "/storage" && method == http.MethodPost && form.Get("type") == proxmox.BackupServerType:
		c.addBackupStorage(w, form)
	case path == "/storage" && method == http.MethodPost:
		if err := c.addStorage(form.Get("storage"), form.Get("type"), form.Get("pool"), list(form.Get("nodes")), list(form.Get("content"))); err != nil {
			refuse(w, http.StatusInternalServerError, err.Error())
			return true
		}
		answer(w, nil)
	default:
		return false
	}
	return true
}

func list(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// minimum is how many disks each layout needs, as Proxmox VE checks.
var minimum = map[string]int{proxmox.Mirror: 2, proxmox.StripedMirrors: 4, proxmox.RAIDZ: 3, proxmox.RAIDZ2: 4, proxmox.RAIDZ3: 5}

func (c *Cluster) createPool(w http.ResponseWriter, path string, m *Member, form url.Values) {
	name, layout, disks := form.Get("name"), form.Get("raidlevel"), list(form.Get("devices"))
	need, known := minimum[layout]
	switch {
	case !known:
		refuse(w, http.StatusBadRequest, "raidlevel: value '"+layout+"' does not have a value in the enumeration")
		return
	case len(disks) < need || (layout == proxmox.StripedMirrors && len(disks)%2 != 0):
		refuse(w, http.StatusInternalServerError, fmt.Sprintf("%s needs at least %d disks", layout, need))
		return
	case slices.ContainsFunc(m.Pools, func(p proxmox.Pool) bool { return p.Name == name }):
		refuse(w, http.StatusInternalServerError, "pool '"+name+"' already exists")
		return
	}
	var smallest int64
	for _, path := range disks {
		d := m.disk(path)
		if d == nil {
			refuse(w, http.StatusInternalServerError, "unable to find device '"+path+"'")
			return
		}
		if inUse(*d) {
			refuse(w, http.StatusInternalServerError, "device '"+path+"' is already in use")
			return
		}
		if smallest == 0 || d.Size < smallest {
			smallest = d.Size
		}
	}
	if exit := c.failed(path); exit != "" {
		answer(w, c.newTask(m.Name, "zfscreate", name, exit, "zpool create failed"))
		return
	}
	var groups []proxmox.Device
	var usable int64
	switch layout {
	case proxmox.Mirror:
		groups, usable = []proxmox.Device{group("mirror-0", disks)}, smallest
	case proxmox.StripedMirrors:
		for i := 0; i+1 < len(disks); i += 2 {
			groups = append(groups, group(fmt.Sprintf("mirror-%d", i/2), disks[i:i+2]))
		}
		usable = smallest * int64(len(disks)/2)
	default:
		parity := map[string]int{proxmox.RAIDZ: 1, proxmox.RAIDZ2: 2, proxmox.RAIDZ3: 3}[layout]
		groups, usable = []proxmox.Device{group(fmt.Sprintf("raidz%d-0", parity), disks)}, smallest*int64(len(disks)-parity)
	}
	for _, path := range disks {
		d := m.disk(path)
		d.Used, d.Partitions = "partitions", []proxmox.DiskPartition{
			{Path: path + "1", Size: d.Size - 8<<20, Used: "ZFS"}, {Path: path + "9", Size: 8 << 20, Used: "ZFS reserved"}}
	}
	m.Pools = append(m.Pools, proxmox.Pool{Name: name, Health: "ONLINE", Size: usable, Free: usable, Errors: proxmox.NoDataErrors,
		Devices: []proxmox.Device{{Name: name, State: "ONLINE", Devices: groups}}})
	if form.Get("add_storage") == "1" {
		if err := c.addStorage(name, proxmox.ZFSPool, name, []string{m.Name}, proxmox.PoolContent); err != nil {
			answer(w, c.newTask(m.Name, "zfscreate", name, "storage failed", err.Error()))
			return
		}
	}
	answer(w, c.newTask(m.Name, "zfscreate", name, "OK"))
}

// group is a pool's group of disks, each named by its first partition, as
// a pool Proxmox VE creates lists them.
func group(name string, disks []string) proxmox.Device {
	g := proxmox.Device{Name: name, State: "ONLINE"}
	for _, d := range disks {
		g.Devices = append(g.Devices, proxmox.Device{Name: d + "1", State: "ONLINE", Disk: true})
	}
	return g
}

func (c *Cluster) destroyPool(w http.ResponseWriter, path string, m *Member, name string, form url.Values) {
	i := slices.IndexFunc(m.Pools, func(p proxmox.Pool) bool { return p.Name == name })
	if i < 0 {
		refuse(w, http.StatusInternalServerError, "cannot open '"+name+"': no such pool")
		return
	}
	if exit := c.failed(path); exit != "" {
		answer(w, c.newTask(m.Name, "zfsremove", name, exit, "zpool destroy failed"))
		return
	}
	disks := poolDisks(m.Pools[i].Devices)
	m.Pools = slices.Delete(m.Pools, i, i+1)
	if form.Get("cleanup-disks") == "1" {
		for _, d := range m.Disks {
			if slices.Contains(disks, d.Path) || slices.ContainsFunc(d.Partitions, func(p proxmox.DiskPartition) bool { return slices.Contains(disks, p.Path) }) {
				d := m.disk(d.Path)
				d.Used, d.Partitions = "", nil
			}
		}
	}
	if form.Get("cleanup-config") == "1" {
		c.removeFromStorage(name, m.Name)
	}
	answer(w, c.newTask(m.Name, "zfsremove", name, "OK"))
}

// poolDisks lists the disks of a pool's devices.
func poolDisks(ds []proxmox.Device) []string {
	var out []string
	for _, d := range ds {
		if d.Disk {
			out = append(out, d.Name)
		}
		out = append(out, poolDisks(d.Devices)...)
	}
	return out
}

// materialize keeps the storage configuration the state derives, so a
// change to it holds.
func (c *Cluster) materialize() {
	if c.state.Definitions == nil {
		c.state.Definitions = c.definitions()
	}
}

// addStorage adds a storage to the configuration, or a member to one that
// uses the same pool, as Proxmox VE's own step does, and has each of its
// members report it.
func (c *Cluster) addStorage(name, kind, pool string, nodes, content []string) error {
	c.materialize()
	i := slices.IndexFunc(c.state.Definitions, func(d proxmox.StorageDefinition) bool { return d.Name == name })
	if i < 0 {
		c.state.Definitions = append(c.state.Definitions, proxmox.StorageDefinition{Name: name, Type: kind, Pool: pool, Nodes: nodes, Content: content})
	} else {
		d := &c.state.Definitions[i]
		switch {
		case d.Type != kind || d.Pool != pool:
			return fmt.Errorf("storage ID '%s' already defined", name)
		case len(d.Nodes) == 0 || slices.ContainsFunc(nodes, func(n string) bool { return slices.Contains(d.Nodes, n) }):
			return fmt.Errorf("storage ID '%s' already exists on node %s", name, strings.Join(nodes, ","))
		}
		d.Nodes = append(d.Nodes, nodes...)
	}
	for _, node := range nodes {
		c.reportStorage(name, kind, node, content)
	}
	return nil
}

// reportStorage has a member report a storage, with its pool's space.
func (c *Cluster) reportStorage(name, kind, node string, content []string) {
	if slices.ContainsFunc(c.state.Storage, func(st proxmox.Storage) bool { return st.Name == name && st.Node == node }) {
		return
	}
	st := proxmox.Storage{Name: name, Node: node, Type: kind, Content: content}
	if m := c.member(node); m != nil {
		if j := slices.IndexFunc(m.Pools, func(p proxmox.Pool) bool { return p.Name == name }); j >= 0 {
			st.Size, st.Used = m.Pools[j].Size, m.Pools[j].Alloc
		}
	}
	c.state.Storage = append(c.state.Storage, st)
}

// setStorageNodes limits a storage to nodes, as a change of its
// configuration does.
func (c *Cluster) setStorageNodes(name string, nodes []string) bool {
	c.materialize()
	i := slices.IndexFunc(c.state.Definitions, func(d proxmox.StorageDefinition) bool { return d.Name == name })
	if i < 0 {
		return false
	}
	d := &c.state.Definitions[i]
	d.Nodes = nodes
	for _, node := range nodes {
		c.reportStorage(name, d.Type, node, d.Content)
	}
	return true
}

// removeFromStorage takes a member off every storage of a pool, as Proxmox
// VE's cleanup does, removing a storage left with none.
func (c *Cluster) removeFromStorage(pool, node string) {
	c.materialize()
	var kept []proxmox.StorageDefinition
	for _, d := range c.state.Definitions {
		if d.Type != proxmox.ZFSPool || strings.Split(d.Pool, "/")[0] != pool {
			kept = append(kept, d)
			continue
		}
		c.state.Storage = slices.DeleteFunc(c.state.Storage, func(st proxmox.Storage) bool { return st.Name == d.Name && st.Node == node })
		if len(d.Nodes) == 0 {
			for _, m := range c.state.Members {
				if m.Name != node {
					d.Nodes = append(d.Nodes, m.Name)
				}
			}
		} else {
			d.Nodes = slices.DeleteFunc(slices.Clone(d.Nodes), func(n string) bool { return n == node })
		}
		if len(d.Nodes) > 0 {
			kept = append(kept, d)
		}
	}
	c.state.Definitions = kept
	if c.state.Definitions == nil {
		c.state.Definitions = []proxmox.StorageDefinition{}
	}
}

// Wipe wipes a member's disk as pvesh does on the member through Proxmox
// VE's own wipe, which refuses a disk that is mounted or held, and returns
// its task, which State.FailTasks fails on the wipe's API path.
func (c *Cluster) Wipe(node, path string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.member(node)
	if m == nil {
		return "", fmt.Errorf("no member %s", node)
	}
	d := m.disk(path)
	switch {
	case d == nil:
		return "", errors.New("not a valid block device")
	case held(*d):
		return "", fmt.Errorf("disk/partition '%s' is mounted", d.Path)
	}
	if exit := c.failed("/nodes/" + node + "/disks/wipedisk"); exit != "" {
		return c.newTask(m.Name, "wipedisk", d.Path, exit, "wipe failed"), nil
	}
	d.Used, d.Partitions = "", nil
	return c.newTask(m.Name, "wipedisk", d.Path, "OK"), nil
}

// Replace swaps the disk old of a member's pool for the empty disk new, as
// zpool replace does, and starts its rebuild, as the state's Rebuild for
// the pool says; one of two reads that ends well when it says nothing.
func (c *Cluster) Replace(node, pool, old, new string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.member(node)
	if m == nil {
		return fmt.Errorf("no member %s", node)
	}
	i := slices.IndexFunc(m.Pools, func(p proxmox.Pool) bool { return p.Name == pool })
	if i < 0 {
		return fmt.Errorf("cannot open '%s': no such pool", pool)
	}
	d := m.disk(new)
	switch {
	case d == nil:
		return fmt.Errorf("cannot resolve path '%s'", new)
	case inUse(*d):
		return fmt.Errorf("%s is in use and contains a unknown filesystem", new)
	}
	p := &m.Pools[i]
	if !replaceDevice(p.Devices, old, new+"1") {
		return fmt.Errorf("no such device in pool: %s", old)
	}
	d.Used, d.Partitions = "partitions", []proxmox.DiskPartition{
		{Path: new + "1", Size: d.Size - 8<<20, Used: "ZFS"}, {Path: new + "9", Size: 8 << 20, Used: "ZFS reserved"}}
	r := Rebuild{Pool: pool, Old: old, New: new + "1", Reads: 2}
	for _, given := range c.state.Rebuilds {
		if given.Pool == pool {
			r.Reads, r.Fails, r.Stalls = max(given.Reads, 1), given.Fails, given.Stalls
		}
	}
	c.rebuilding = append(slices.DeleteFunc(c.rebuilding, func(b Rebuild) bool { return b.Pool == pool }), r)
	p.Scan = "resilver in progress since Sat Dec  5 10:49:58 2026\n\t0B / 1.00G scanned, 0B / 1.00G issued\n\t0B resilvered, 0.00% done, no estimated completion time"
	return nil
}

// replaceDevice swaps old for new among a pool's devices, the new one
// rebuilding; false when old is not there.
func replaceDevice(ds []proxmox.Device, old, new string) bool {
	for i, d := range ds {
		if d.Disk && d.Name == old {
			ds[i] = proxmox.Device{Name: new, State: "ONLINE", Disk: true, Message: "(resilvering)"}
			return true
		}
		if replaceDevice(d.Devices, old, new) {
			return true
		}
	}
	return false
}

// advanceRebuild moves a pool's rebuild on by one read.
func (c *Cluster) advanceRebuild(p *proxmox.Pool) {
	i := slices.IndexFunc(c.rebuilding, func(r Rebuild) bool { return r.Pool == p.Name })
	if i < 0 {
		return
	}
	r := &c.rebuilding[i]
	if r.Stalls {
		return
	}
	r.read++
	if r.read < r.Reads {
		p.Scan = fmt.Sprintf("resilver in progress since Sat Dec  5 10:49:58 2026\n\t%d00M / 1.00G scanned, %d00M / 1.00G issued\n\t%d00M resilvered, %d0.00%% done, 00:00:10 to go",
			r.read, r.read, r.read, r.read)
		return
	}
	setDevice(p.Devices, r.New, func(d *proxmox.Device) {
		d.Message = ""
		if r.Fails {
			d.State, d.Write, d.Message = "FAULTED", 7, "too many errors"
		}
	})
	if r.Fails {
		p.Health, p.Scan = "DEGRADED", "resilvered 512M in 00:00:20 with 0 errors on Sat Dec  5 10:50:18 2026"
		p.Status = "One or more devices are faulted in response to persistent errors."
		setDevice(p.Devices, p.Name, func(d *proxmox.Device) { d.State = "DEGRADED" })
	} else {
		p.Health, p.Status, p.Action = "ONLINE", "", ""
		p.Scan = "resilvered 1.00G in 00:00:20 with 0 errors on Sat Dec  5 10:50:18 2026"
		setStates(p.Devices, "ONLINE")
	}
	c.rebuilding = slices.Delete(c.rebuilding, i, i+1)
}

func setDevice(ds []proxmox.Device, name string, f func(*proxmox.Device)) {
	for i := range ds {
		if ds[i].Name == name {
			f(&ds[i])
		}
		setDevice(ds[i].Devices, name, f)
	}
}

func setStates(ds []proxmox.Device, state string) {
	for i := range ds {
		ds[i].State = state
		setStates(ds[i].Devices, state)
	}
}
