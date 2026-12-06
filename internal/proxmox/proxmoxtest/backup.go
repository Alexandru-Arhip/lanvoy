package proxmoxtest

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"

	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

var scanPath = regexp.MustCompile(`^/nodes/([^/]+)/scan/pbs$`)

// errNoBackupServer is what a member's scan says when no backup server
// answers at the address.
var errNoBackupServer = errors.New("error fetching datastores - connect failed: Connection refused")

// scanBackup asks the backup server the state names, as a member would.
func (c *Cluster) scanBackup(server string, port int, username, password, fingerprint string) ([]string, error) {
	if c.state.BackupScan == nil {
		return nil, errNoBackupServer
	}
	return c.state.BackupScan(server, port, username, password, fingerprint)
}

// serveBackupScan answers a member's scan of a backup server; false for
// another path.
func (c *Cluster) serveBackupScan(w http.ResponseWriter, r *http.Request, path string) bool {
	match := scanPath.FindStringSubmatch(path)
	if match == nil {
		return false
	}
	m := c.reachableMember(w, match[1])
	if m == nil {
		return true
	}
	q := r.URL.Query()
	if m.NoBackupRoute {
		refuse(w, http.StatusInternalServerError, "error fetching datastores - connect to "+q.Get("server")+" failed: No route to host")
		return true
	}
	port, _ := strconv.Atoi(q.Get("port"))
	if port == 0 {
		port = proxmox.BackupServerPort
	}
	stores, err := c.scanBackup(q.Get("server"), port, q.Get("username"), q.Get("password"), q.Get("fingerprint"))
	if err != nil {
		refuse(w, http.StatusInternalServerError, err.Error())
		return true
	}
	out := []map[string]any{}
	for _, s := range stores {
		out = append(out, map[string]any{"store": s})
	}
	answer(w, out)
	return true
}

// addBackupStorage adds a backup server's datastore as a storage every
// member reports, which a member that cannot reach the server cannot use.
func (c *Cluster) addBackupStorage(w http.ResponseWriter, form url.Values) {
	c.materialize()
	name := form.Get("storage")
	if slices.ContainsFunc(c.state.Definitions, func(d proxmox.StorageDefinition) bool { return d.Name == name }) {
		refuse(w, http.StatusInternalServerError, "create storage failed: storage ID '"+name+"' already defined")
		return
	}
	port, _ := strconv.Atoi(form.Get("port"))
	if port == 0 {
		port = proxmox.BackupServerPort
	}
	// Proxmox VE activates the storage before it adds it: the server must
	// list the datastore to the token.
	stores, err := c.scanBackup(form.Get("server"), port, form.Get("username"), form.Get("password"), form.Get("fingerprint"))
	if err != nil {
		refuse(w, http.StatusInternalServerError, "create storage failed: "+name+": "+err.Error())
		return
	}
	if store := form.Get("datastore"); !slices.Contains(stores, store) {
		refuse(w, http.StatusInternalServerError, "create storage failed: "+name+": Cannot find datastore '"+store+"', check permissions and existence!")
		return
	}
	content := list(form.Get("content"))
	c.state.Definitions = append(c.state.Definitions, proxmox.StorageDefinition{
		Name: name, Type: proxmox.BackupServerType, Content: content, Server: form.Get("server"), Store: form.Get("datastore"),
	})
	for i, m := range c.state.Members {
		c.state.Storage = append(c.state.Storage, proxmox.Storage{Name: name, Node: m.Name, Type: proxmox.BackupServerType, Content: content,
			Shared: true, Size: c.state.BackupSpace, Used: 0})
		if m.NoBackupRoute && !slices.Contains(m.Inactive, name) {
			c.state.Members[i].Inactive = append(c.state.Members[i].Inactive, name)
		}
	}
	answer(w, map[string]any{"storage": name, "type": proxmox.BackupServerType,
		"config": map[string]any{"encryption-key": form.Get("encryption-key")}})
}
