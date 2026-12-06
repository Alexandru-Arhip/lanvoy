package proxmoxtest

import (
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

var (
	nodeStoragePath = regexp.MustCompile(`^/nodes/([^/]+)/storage$`)
	poolsPath       = regexp.MustCompile(`^/nodes/([^/]+)/disks/zfs(?:/([^/]+))?$`)
	lvmPath         = regexp.MustCompile(`^/nodes/([^/]+)/disks/(lvm|lvmthin)$`)
	timePath        = regexp.MustCompile(`^/nodes/([^/]+)/time$`)
)

// definitions is the cluster's storage configuration: the one the state
// gives, or else one entry for each storage its members report.
func (c *Cluster) definitions() []proxmox.StorageDefinition {
	if c.state.Definitions != nil {
		return c.state.Definitions
	}
	var out []proxmox.StorageDefinition
	for _, st := range c.state.Storage {
		if slices.ContainsFunc(out, func(d proxmox.StorageDefinition) bool { return d.Name == st.Name }) {
			continue
		}
		out = append(out, proxmox.StorageDefinition{Name: st.Name, Type: st.Type, Content: st.Content})
	}
	return out
}

func (c *Cluster) member(name string) *Member {
	for i, m := range c.state.Members {
		if m.Name == name {
			return &c.state.Members[i]
		}
	}
	return nil
}

// serveStorage answers the reads of storage: the configuration, each
// member's storage, pools, volume groups, thin pools and time, and Ceph's
// health.
func (c *Cluster) serveStorage(w http.ResponseWriter, path string) bool {
	switch {
	case path == "/storage":
		var out []map[string]any
		for _, d := range c.definitions() {
			entry := map[string]any{"storage": d.Name, "type": d.Type, "content": strings.Join(d.Content, ",")}
			for key, value := range map[string]string{
				"nodes": strings.Join(d.Nodes, ","), "path": d.Path, "pool": d.Pool, "vgname": d.VG, "thinpool": d.ThinPool,
				"server": d.Server, "export": d.Export, "share": d.Share, "monhost": d.MonHost, "fs-name": d.FSName, "datastore": d.Store,
			} {
				if value != "" {
					entry[key] = value
				}
			}
			if d.Disabled {
				entry["disable"] = 1
			}
			out = append(out, entry)
		}
		answer(w, out)
	case path == "/cluster/ceph/status":
		if c.state.Ceph == nil {
			refuse(w, http.StatusInternalServerError, "binary not installed: /usr/bin/ceph-mon")
			return true
		}
		checks := map[string]any{}
		for i, check := range c.state.Ceph.Checks {
			checks["CHECK_"+string(rune('A'+i))] = map[string]any{"severity": c.state.Ceph.Health, "summary": map[string]any{"message": check, "count": 1}}
		}
		answer(w, map[string]any{"health": map[string]any{"status": c.state.Ceph.Health, "checks": checks}})
	case nodeStoragePath.MatchString(path):
		m := c.reachableMember(w, nodeStoragePath.FindStringSubmatch(path)[1])
		if m == nil {
			return true
		}
		disabled := map[string]bool{}
		for _, d := range c.definitions() {
			disabled[d.Name] = d.Disabled
		}
		var out []map[string]any
		for _, st := range c.state.Storage {
			if st.Node != m.Name {
				continue
			}
			out = append(out, map[string]any{
				"storage": st.Name, "type": st.Type, "enabled": flag(!disabled[st.Name]), "active": flag(!disabled[st.Name] && !slices.Contains(m.Inactive, st.Name)),
				"shared": flag(st.Shared), "total": st.Size, "used": st.Used, "content": strings.Join(st.Content, ","),
			})
		}
		answer(w, out)
	case poolsPath.MatchString(path):
		match := poolsPath.FindStringSubmatch(path)
		m := c.reachableMember(w, match[1])
		if m == nil {
			return true
		}
		if match[2] == "" {
			out := []map[string]any{}
			for _, p := range m.Pools {
				out = append(out, map[string]any{"name": p.Name, "health": p.Health, "size": p.Size, "alloc": p.Alloc, "free": p.Free, "frag": 1, "dedup": 1})
			}
			answer(w, out)
			return true
		}
		i := slices.IndexFunc(m.Pools, func(p proxmox.Pool) bool { return p.Name == match[2] })
		if i < 0 {
			refuse(w, http.StatusInternalServerError, "cannot open '"+match[2]+"': no such pool")
			return true
		}
		c.advanceRebuild(&m.Pools[i])
		p := m.Pools[i]
		out := map[string]any{"name": p.Name, "state": p.Health, "errors": p.Errors, "leaf": 0, "children": devices(p.Devices)}
		for key, value := range map[string]string{"status": p.Status, "action": p.Action, "scan": p.Scan} {
			if value != "" {
				out[key] = value
			}
		}
		answer(w, out)
	case lvmPath.MatchString(path):
		match := lvmPath.FindStringSubmatch(path)
		m := c.reachableMember(w, match[1])
		if m == nil {
			return true
		}
		if match[2] == "lvm" {
			vgs := []map[string]any{}
			for _, vg := range m.VolumeGroups {
				vgs = append(vgs, map[string]any{"name": vg.Name, "size": vg.Size, "free": vg.Free, "leaf": 0,
					"children": []map[string]any{{"name": "/dev/sda3", "size": vg.Size, "free": vg.Free, "leaf": 1}}})
			}
			answer(w, map[string]any{"leaf": 0, "children": vgs})
			return true
		}
		out := []map[string]any{}
		for _, tp := range m.ThinPools {
			out = append(out, map[string]any{"lv": tp.Name, "vg": tp.VG, "lv_size": tp.Size, "used": tp.Used,
				"metadata_size": tp.MetadataSize, "metadata_used": tp.MetadataUsed, "lv_state": "a"})
		}
		answer(w, out)
	case timePath.MatchString(path):
		m := c.reachableMember(w, timePath.FindStringSubmatch(path)[1])
		if m == nil {
			return true
		}
		zone := m.TimeZone
		if zone == "" {
			zone = "Etc/UTC"
		}
		answer(w, map[string]any{"timezone": zone, "time": 1796467782, "localtime": 1796467782})
	default:
		return false
	}
	return true
}

// reachableMember is the member a path names, or nil when the cluster
// cannot reach it, as Proxmox VE answers for a member that is offline.
func (c *Cluster) reachableMember(w http.ResponseWriter, name string) *Member {
	m := c.member(name)
	switch {
	case m == nil:
		refuse(w, http.StatusInternalServerError, "hostname lookup '"+name+"' failed - failed to get address info for: "+name)
		return nil
	case !m.Online || m.Starting:
		refuse(w, 595, "No route to host")
		return nil
	}
	return m
}

// devices gives a pool's devices as Proxmox VE does.
func devices(ds []proxmox.Device) []map[string]any {
	out := []map[string]any{}
	for _, d := range ds {
		entry := map[string]any{"name": d.Name, "state": d.State, "read": d.Read, "write": d.Write, "cksum": d.Checksum,
			"msg": d.Message, "leaf": flag(d.Disk)}
		if len(d.Devices) > 0 {
			entry["children"] = devices(d.Devices)
		}
		out = append(out, entry)
	}
	return out
}
