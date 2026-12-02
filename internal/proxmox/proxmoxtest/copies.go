package proxmoxtest

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// OnSnapshot has the cluster tell f of each snapshot it takes, with its
// guest and its name; OnRollback, of each rollback, once the guest's disks
// are back. Neither may call the cluster.
func (c *Cluster) OnSnapshot(f func(g Guest, name string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.snapshotted = f
}

// OnRollback: see OnSnapshot.
func (c *Cluster) OnRollback(f func(g Guest, name string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rolledBack = f
}

var (
	featurePath = regexp.MustCompile(`^/nodes/([^/]+)/(qemu|lxc)/(\d+)/feature$`)
	migratePath = regexp.MustCompile(`^/nodes/([^/]+)/qemu/(\d+)/migrate$`)
)

// localDevice reports whether a virtual machine's setting names a device of
// its member's own, which keeps it there.
func localDevice(key string) bool {
	return strings.HasPrefix(key, "hostpci") || strings.HasPrefix(key, "usb")
}

// serveCopyRead answers whether a guest's disks allow a feature, and where
// a virtual machine can move; false for another path.
func (c *Cluster) serveCopyRead(w http.ResponseWriter, r *http.Request, path string) bool {
	switch {
	case featurePath.MatchString(path):
		m := featurePath.FindStringSubmatch(path)
		id, _ := strconv.Atoi(m[3])
		g := c.guest(m[1], m[2], id)
		if g == nil {
			refuse(w, http.StatusInternalServerError, "no such guest")
			return true
		}
		has := true
		if r.URL.Query().Get("feature") == proxmox.FeatureSnapshot {
			has = c.snapshots(g)
		}
		answer(w, map[string]any{"hasFeature": flag(has), "nodes": []string{}})
	case migratePath.MatchString(path):
		m := migratePath.FindStringSubmatch(path)
		id, _ := strconv.Atoi(m[2])
		g := c.guest(m[1], proxmox.VirtualMachine, id)
		if g == nil {
			refuse(w, http.StatusInternalServerError, "no such guest")
			return true
		}
		allowed := []string{}
		refused := map[string]any{}
		for _, member := range c.state.Members {
			if member.Name == g.Node {
				continue
			}
			var lacks []string
			for _, d := range g.Disks {
				if !slices.ContainsFunc(c.state.Storage, func(s proxmox.Storage) bool { return s.Node == member.Name && s.Name == d.Storage }) {
					lacks = append(lacks, d.Storage)
				}
			}
			// Proxmox VE lists every other member here, with what it lacks,
			// which is nothing for one it takes.
			refused[member.Name] = map[string]any{}
			if len(lacks) > 0 {
				refused[member.Name] = map[string]any{"unavailable_storages": lacks}
			} else {
				allowed = append(allowed, member.Name)
			}
		}
		local := []string{}
		for _, k := range slices.Sorted(mapKeys(g.Settings)) {
			if localDevice(k) {
				local = append(local, k)
			}
		}
		answer(w, map[string]any{"running": flag(g.State == "running"), "allowed_nodes": allowed, "not_allowed_nodes": refused,
			"local_resources": local, "local_disks": []any{}})
	default:
		return false
	}
	return true
}

// snapshots reports whether every disk of a guest is on storage that takes
// snapshots.
func (c *Cluster) snapshots(g *Guest) bool {
	for _, d := range g.Disks {
		if c.state.NoSnapshots[d.Storage] {
			return false
		}
	}
	return true
}

// clone copies a guest whole under a new ID and name, stopped, with cards
// of new MAC addresses, as a full clone does. A running container needs a
// snapshot for it.
func (c *Cluster) clone(w http.ResponseWriter, path string, g *Guest, form url.Values) {
	id, err := strconv.Atoi(form.Get("newid"))
	if err != nil {
		refuse(w, http.StatusBadRequest, "newid: value must be an integer")
		return
	}
	if slices.ContainsFunc(c.state.Guests, func(x Guest) bool { return x.ID == id }) {
		refuse(w, http.StatusInternalServerError, fmt.Sprintf("unable to create VM %d: config file already exists", id))
		return
	}
	if form.Get("full") != "1" {
		refuse(w, http.StatusInternalServerError, "linked clone feature is not supported for drive")
		return
	}
	if exit := c.failed(path); exit != "" {
		answer(w, c.newTask(g.Node, g.Kind+"clone", strconv.Itoa(g.ID), exit, exit))
		return
	}
	snapshot := form.Get("snapname")
	switch {
	case g.Kind == proxmox.Container && g.State == "running" && snapshot == "":
		refuse(w, http.StatusInternalServerError, "Full clone of a running container is only possible from a snapshot")
		return
	case snapshot != "" && !slices.ContainsFunc(g.Snapshots, func(s proxmox.Snapshot) bool { return s.Name == snapshot }):
		refuse(w, http.StatusInternalServerError, "snapshot '"+snapshot+"' does not exist")
		return
	}
	copied := *g
	copied.ID, copied.UID, copied.State, copied.Listed = id, uuid(), "stopped", ""
	copied.Snapshots, copied.Interfaces, copied.Pending = nil, nil, nil
	copied.Settings = map[string]string{}
	for k, v := range g.Settings {
		copied.Settings[k] = v
	}
	if g.Kind == proxmox.VirtualMachine {
		copied.Name, copied.UUID = form.Get("name"), uuid()
	} else {
		copied.Name = form.Get("hostname")
		copied.Settings["hostname"] = copied.Name
	}
	copied.Cards = slices.Clone(g.Cards)
	for i := range copied.Cards {
		copied.Cards[i].MAC = mac()
		if value, ok := copied.Settings[copied.Cards[i].Name]; ok {
			copied.Settings[copied.Cards[i].Name] = withMAC(g.Kind, value, copied.Cards[i].MAC)
		}
	}
	copied.Disks = slices.Clone(g.Disks)
	for i, d := range copied.Disks {
		prefix := "vm"
		if g.Kind == proxmox.Container {
			prefix = "subvol"
		}
		if storage := form.Get("storage"); storage != "" {
			copied.Disks[i].Storage = storage
		} else {
			copied.Disks[i].Storage = d.Storage
		}
		copied.Disks[i].Volume = fmt.Sprintf("%s-%d-disk-%d", prefix, id, i)
	}
	c.state.Guests = append(c.state.Guests, copied)
	answer(w, c.newTask(g.Node, g.Kind+"clone", strconv.Itoa(g.ID), "OK"))
}

// withMAC writes a card's setting with another MAC address.
func withMAC(kind, value, address string) string {
	parts := strings.Split(value, ",")
	for i, part := range parts {
		k, _, _ := strings.Cut(part, "=")
		switch {
		case kind == proxmox.VirtualMachine && (k == "virtio" || k == "e1000"):
			parts[i] = k + "=" + strings.ToUpper(address)
		case kind == proxmox.Container && k == "hwaddr":
			parts[i] = "hwaddr=" + strings.ToUpper(address)
		}
	}
	return strings.Join(parts, ",")
}

// snapshot takes a snapshot of a guest's disks, on storage that takes them.
func (c *Cluster) snapshot(w http.ResponseWriter, path string, g *Guest, form url.Values) {
	name := form.Get("snapname")
	if slices.ContainsFunc(g.Snapshots, func(s proxmox.Snapshot) bool { return s.Name == name }) {
		refuse(w, http.StatusInternalServerError, "snapshot name '"+name+"' already used")
		return
	}
	if exit := c.failed(path); exit != "" {
		answer(w, c.newTask(g.Node, g.Kind+"snapshot", strconv.Itoa(g.ID), exit, exit))
		return
	}
	if !c.snapshots(g) {
		answer(w, c.newTask(g.Node, g.Kind+"snapshot", strconv.Itoa(g.ID), "snapshot feature is not available"))
		return
	}
	parent := ""
	if len(g.Snapshots) > 0 {
		parent = g.Snapshots[len(g.Snapshots)-1].Name
	}
	taken := time.Now().UTC().Truncate(time.Second)
	if len(g.Snapshots) > 0 && !taken.After(g.Snapshots[len(g.Snapshots)-1].Taken) {
		taken = g.Snapshots[len(g.Snapshots)-1].Taken.Add(time.Second)
	}
	g.Snapshots = append(g.Snapshots, proxmox.Snapshot{Name: name, Taken: taken, Description: form.Get("description"), Parent: parent})
	if c.snapshotted != nil {
		c.snapshotted(*g, name)
	}
	answer(w, c.newTask(g.Node, g.Kind+"snapshot", strconv.Itoa(g.ID), "OK"))
}

// rollback returns a guest's disks to a snapshot: a running guest stops
// first, and stays stopped.
func (c *Cluster) rollback(w http.ResponseWriter, path string, g *Guest, name string) {
	if !slices.ContainsFunc(g.Snapshots, func(s proxmox.Snapshot) bool { return s.Name == name }) {
		refuse(w, http.StatusInternalServerError, "snapshot '"+name+"' does not exist")
		return
	}
	if exit := c.failed(path); exit != "" {
		answer(w, c.newTask(g.Node, g.Kind+"rollback", strconv.Itoa(g.ID), exit, exit))
		return
	}
	g.State = "stopped"
	if c.rolledBack != nil {
		c.rolledBack(*g, name)
	}
	answer(w, c.newTask(g.Node, g.Kind+"rollback", strconv.Itoa(g.ID), "OK"))
}

// deleteSnapshot deletes a guest's snapshot.
func (c *Cluster) deleteSnapshot(w http.ResponseWriter, path string, g *Guest, name string) {
	i := slices.IndexFunc(g.Snapshots, func(s proxmox.Snapshot) bool { return s.Name == name })
	if i < 0 {
		refuse(w, http.StatusInternalServerError, "snapshot '"+name+"' does not exist")
		return
	}
	if exit := c.failed(path); exit != "" {
		answer(w, c.newTask(g.Node, g.Kind+"delsnapshot", strconv.Itoa(g.ID), exit, exit))
		return
	}
	g.Snapshots = slices.Delete(g.Snapshots, i, i+1)
	answer(w, c.newTask(g.Node, g.Kind+"delsnapshot", strconv.Itoa(g.ID), "OK"))
}

// migrate moves a guest to another member: a running virtual machine only
// online, a running container never. A move that fails leaves the guest
// where it was, as it was.
func (c *Cluster) migrate(w http.ResponseWriter, path string, g *Guest, form url.Values) {
	target := form.Get("target")
	i := slices.IndexFunc(c.state.Members, func(m Member) bool { return m.Name == target })
	switch {
	case i < 0:
		refuse(w, http.StatusBadRequest, "target: no such cluster node '"+target+"'")
		return
	case target == g.Node:
		refuse(w, http.StatusBadRequest, "target is local node.")
		return
	case !c.state.Members[i].Online:
		refuse(w, http.StatusInternalServerError, "target node '"+target+"' is not online")
		return
	}
	task := "qmigrate"
	if g.Kind == proxmox.Container {
		task = "vzmigrate"
	}
	switch {
	case g.State == "running" && g.Kind == proxmox.Container:
		answer(w, c.newTask(g.Node, task, strconv.Itoa(g.ID), "CT is running - use online or restart migration"))
		return
	case g.State == "running" && form.Get("online") != "1":
		answer(w, c.newTask(g.Node, task, strconv.Itoa(g.ID), "can't migrate running VM without --online"))
		return
	}
	if exit := c.failed(path); exit != "" {
		answer(w, c.newTask(g.Node, task, strconv.Itoa(g.ID), exit, "migration aborted", exit))
		return
	}
	source := g.Node
	g.Node = target
	answer(w, c.newTask(source, task, strconv.Itoa(g.ID), "OK"))
}
