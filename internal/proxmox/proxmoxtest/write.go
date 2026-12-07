package proxmoxtest

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// Sent is one request that changed something: its method, path and form.
type Sent struct {
	Method, Path string
	Form         url.Values
}

// task is a task the pretend cluster ran: it ends at once, with its exit
// status and log. It ran on a member, of a kind, naming an ID, started by a
// user at a time.
type task struct {
	exit       string
	log        []string
	node, kind string
	id, user   string
	start, end time.Time
}

// SetClock has the cluster's tasks start and end at the time now tells.
func (c *Cluster) SetClock(now func() time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clock = now
}

func (c *Cluster) now() time.Time {
	if c.clock != nil {
		return c.clock()
	}
	return time.Now()
}

// OnDownload has the cluster fetch what a member downloads through f,
// which may not call the cluster.
func (c *Cluster) OnDownload(f func(node, url string) ([]byte, error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fetch = f
}

// OnStart has the cluster tell f of each guest it starts or restarts, after
// the start; f may call the cluster.
func (c *Cluster) OnStart(f func(Guest)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.started = f
}

// Sent lists the requests that changed something, in order.
func (c *Cluster) Sent() []Sent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.sent)
}

// Guest returns the guest with id; false for none.
func (c *Cluster) Guest(id int) (Guest, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, g := range c.state.Guests {
		if g.ID == id {
			return g, true
		}
	}
	return Guest{}, false
}

// Volume returns a file a member's storage holds; false for none.
func (c *Cluster) Volume(node, volid string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, ok := c.state.Volumes[node][volid]
	return data, ok
}

// newTask records a task that ended with exit, as a member's UPID names
// it.
func (c *Cluster) newTask(node, kind, id, exit string, log ...string) string {
	now := c.now()
	return c.newTaskBy(node, kind, id, "lanvoy@pam!lanvoy", now, now, exit, log...)
}

// newTaskBy records a task a user started at a time, which ended at
// another.
func (c *Cluster) newTaskBy(node, kind, id, user string, start, end time.Time, exit string, log ...string) string {
	if c.tasks == nil {
		c.tasks = map[string]task{}
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	upid := fmt.Sprintf("UPID:%s:%08X:%08X:%08X:%s:%s:%s:", node, len(c.tasks)+1000, b, start.Unix(), kind, id, user)
	c.tasks[upid] = task{exit: exit, log: log, node: node, kind: kind, id: id, user: user, start: start, end: end}
	return upid
}

// failed returns the exit status the state gives the tasks of path; empty
// for none.
func (c *Cluster) failed(path string) string {
	return c.state.FailTasks[path]
}

var (
	taskPath    = regexp.MustCompile(`^/nodes/([^/]+)/tasks/([^/]+)/(status|log)$`)
	tasksPath   = regexp.MustCompile(`^/nodes/([^/]+)/tasks$`)
	volumesPath = regexp.MustCompile(`^/nodes/([^/]+)/storage/([^/]+)/content$`)
	storagePath = regexp.MustCompile(`^/storage/([^/]+)$`)
	bridgesPath = regexp.MustCompile(`^/nodes/([^/]+)/network$`)
	pendingPath = regexp.MustCompile(`^/nodes/([^/]+)/(qemu|lxc)/(\d+)/pending$`)
	// nodeGuestsPath is a member's own list of its guests.
	nodeGuestsPath = regexp.MustCompile(`^/nodes/([^/]+)/(qemu|lxc)$`)
)

// serveRead answers the reads that changing guests needs; false for a path
// it does not know.
func (c *Cluster) serveRead(w http.ResponseWriter, r *http.Request, path string) bool {
	if c.serveCopyRead(w, r, path) {
		return true
	}
	switch {
	case path == "/cluster/nextid":
		id := 100
		for slices.ContainsFunc(c.state.Guests, func(g Guest) bool { return g.ID == id }) {
			id++
		}
		answer(w, strconv.Itoa(id))
	case taskPath.MatchString(strings.TrimPrefix(r.URL.EscapedPath(), "/api2/json")):
		// A task's UPID may hold a slash, escaped in the path, as a volume's
		// does.
		m := taskPath.FindStringSubmatch(strings.TrimPrefix(r.URL.EscapedPath(), "/api2/json"))
		upid, _ := url.PathUnescape(m[2])
		t, ok := c.tasks[upid]
		if !ok {
			refuse(w, http.StatusInternalServerError, "no such task")
			return true
		}
		if m[3] == "status" {
			answer(w, map[string]any{"status": "stopped", "exitstatus": t.exit, "upid": upid})
			return true
		}
		start, _ := strconv.Atoi(r.URL.Query().Get("start"))
		limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
		if err != nil {
			limit = 50
		}
		lines := []map[string]any{}
		for i, l := range t.log {
			if i >= start && i < start+limit {
				lines = append(lines, map[string]any{"n": i + 1, "t": l})
			}
		}
		answer(w, lines)
	case tasksPath.MatchString(path):
		c.listTasks(w, tasksPath.FindStringSubmatch(path)[1], r.URL.Query())
	case volumesPath.MatchString(path):
		m := volumesPath.FindStringSubmatch(path)
		content := r.URL.Query().Get("content")
		var out []map[string]any
		for _, volid := range slices.Sorted(mapKeys(c.state.Volumes[m[1]])) {
			if strings.HasPrefix(volid, m[2]+":"+folder(content)) {
				out = append(out, map[string]any{"volid": volid, "size": len(c.state.Volumes[m[1]][volid]), "content": content})
			}
		}
		answer(w, out)
	case storagePath.MatchString(path):
		name := storagePath.FindStringSubmatch(path)[1]
		content, ok := c.state.StorageContent[name]
		if !ok {
			refuse(w, http.StatusInternalServerError, "storage '"+name+"' does not exist")
			return true
		}
		answer(w, map[string]any{"storage": name, "content": strings.Join(content, ",")})
	case bridgesPath.MatchString(path):
		node := bridgesPath.FindStringSubmatch(path)[1]
		var out []map[string]any
		for _, m := range c.state.Members {
			if m.Name == node && m.Starting {
				refuse(w, 595, "Connection refused")
				return true
			}
			if m.Name == node {
				for _, b := range m.Bridges {
					out = append(out, map[string]any{"iface": b, "type": "bridge"})
				}
			}
		}
		answer(w, out)
	case nodeGuestsPath.MatchString(path):
		m := nodeGuestsPath.FindStringSubmatch(path)
		var out []map[string]any
		for _, g := range c.state.Guests {
			if g.Node == m[1] && g.Kind == m[2] {
				out = append(out, map[string]any{"vmid": g.ID, "name": g.Name, "status": g.State})
			}
		}
		answer(w, out)
	case pendingPath.MatchString(path):
		m := pendingPath.FindStringSubmatch(path)
		id, _ := strconv.Atoi(m[3])
		g := c.guest(m[1], m[2], id)
		if g == nil {
			refuse(w, http.StatusInternalServerError, "no such guest")
			return true
		}
		var out []map[string]any
		for _, k := range slices.Sorted(mapKeys(g.Pending)) {
			out = append(out, map[string]any{"key": k, "pending": g.Pending[k]})
		}
		answer(w, out)
	default:
		return false
	}
	return true
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// folder is where a storage keeps a kind of content.
func folder(content string) string {
	switch content {
	case "images", "rootdir":
		return ""
	}
	return content + "/"
}

var (
	downloadPath = regexp.MustCompile(`^/nodes/([^/]+)/storage/([^/]+)/(download-url|upload)$`)
	volumePath   = regexp.MustCompile(`^/nodes/([^/]+)/storage/([^/]+)/content/(.+)$`)
	createPath   = regexp.MustCompile(`^/nodes/([^/]+)/(qemu|lxc)$`)
	guestWrite   = regexp.MustCompile(`^/nodes/([^/]+)/(qemu|lxc)/(\d+)(/config|/resize|/status/(start|shutdown|reboot|stop)|/clone|/migrate|/snapshot|/snapshot/([^/]+)(/rollback)?)?$`)
)

// serveWrite answers a request that changes something, as a member does:
// a task's UPID for what Proxmox VE runs as a task, nothing otherwise.
func (c *Cluster) serveWrite(w http.ResponseWriter, r *http.Request, path string) {
	var form url.Values
	var upload []byte
	var uploadName string
	// A seed is small; what a test sends is bounded.
	r.Body = http.MaxBytesReader(w, r.Body, 32<<20)
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		if err := r.ParseMultipartForm(32 << 20); err != nil { //nolint:gosec // The body is bounded above, in a test's pretend cluster.
			refuse(w, http.StatusBadRequest, err.Error())
			return
		}
		form = r.MultipartForm.Value
		if files := r.MultipartForm.File["filename"]; len(files) == 1 {
			f, err := files[0].Open()
			if err == nil {
				upload, _ = io.ReadAll(f)
				_ = f.Close()
			}
			uploadName = files[0].Filename
		}
	} else {
		_ = r.ParseForm()
		form = r.PostForm
		for k, v := range r.URL.Query() {
			form[k] = v
		}
	}
	c.sent = append(c.sent, Sent{Method: r.Method, Path: path, Form: form})
	switch {
	case storagePath.MatchString(path) && r.Method == http.MethodPut && form.Has("nodes"):
		if !c.setStorageNodes(storagePath.FindStringSubmatch(path)[1], list(form.Get("nodes"))) {
			refuse(w, http.StatusInternalServerError, "storage '"+storagePath.FindStringSubmatch(path)[1]+"' does not exist")
			return
		}
		answer(w, nil)
	case storagePath.MatchString(path) && r.Method == http.MethodPut:
		name := storagePath.FindStringSubmatch(path)[1]
		if c.state.StorageContent == nil {
			c.state.StorageContent = map[string][]string{}
		}
		c.state.StorageContent[name] = strings.Split(form.Get("content"), ",")
		answer(w, nil)
	case downloadPath.MatchString(path) && r.Method == http.MethodPost:
		m := downloadPath.FindStringSubmatch(path)
		c.download(w, path, m[1], m[2], m[3], form, upload, uploadName)
	case volumePath.MatchString(path) && r.Method == http.MethodDelete:
		m := volumePath.FindStringSubmatch(path)
		volid, _ := url.PathUnescape(m[3])
		delete(c.state.Volumes[m[1]], volid)
		answer(w, c.newTask(m[1], "imgdel", volid, "OK"))
	case createPath.MatchString(path) && r.Method == http.MethodPost:
		m := createPath.FindStringSubmatch(path)
		c.create(w, path, m[1], m[2], form)
	case guestWrite.MatchString(path):
		m := guestWrite.FindStringSubmatch(path)
		id, _ := strconv.Atoi(m[3])
		g := c.guest(m[1], m[2], id)
		if g == nil {
			refuse(w, http.StatusInternalServerError, fmt.Sprintf("Configuration file 'nodes/%s/%s/%d.conf' does not exist", m[1], m[2], id))
			return
		}
		switch {
		case m[4] == "" && r.Method == http.MethodDelete:
			c.destroy(w, path, g, form.Get("purge") == "1")
		case m[4] == "/config" && r.Method == http.MethodPut:
			c.configure(w, g, form)
		case m[4] == "/resize" && r.Method == http.MethodPut:
			c.resize(w, g, form)
		case m[5] != "" && r.Method == http.MethodPost:
			c.power(w, path, g, m[5], form)
		case m[4] == "/clone" && r.Method == http.MethodPost:
			c.clone(w, path, g, form)
		case m[4] == "/migrate" && r.Method == http.MethodPost:
			c.migrate(w, path, g, form)
		case m[4] == "/snapshot" && r.Method == http.MethodPost:
			c.snapshot(w, path, g, form)
		case m[6] != "" && m[7] != "" && r.Method == http.MethodPost:
			c.rollback(w, path, g, m[6])
		case m[6] != "" && m[7] == "" && r.Method == http.MethodDelete:
			c.deleteSnapshot(w, path, g, m[6])
		default:
			refuse(w, http.StatusNotImplemented, "Method '"+r.Method+" "+path+"' not implemented")
		}
	case c.servePoolWrite(w, r.Method, path, form):
	case c.serveBackupWrite(w, r.Method, path, form):
	default:
		refuse(w, http.StatusNotImplemented, "Method '"+r.Method+" "+path+"' not implemented")
	}
}

// download stores a file a member fetched, or one uploaded, once its
// checksum matches.
func (c *Cluster) download(w http.ResponseWriter, path, node, storage, how string, form url.Values, upload []byte, uploadName string) {
	content := form.Get("content")
	name, data := uploadName, upload
	if how == "download-url" {
		name = form.Get("filename")
		if c.fetch == nil {
			answer(w, c.newTask(node, "download", name, "no fetcher"))
			return
		}
		fetched, err := c.fetch(node, form.Get("url"))
		if err != nil {
			answer(w, c.newTask(node, "download", name, "download failed", "download failed: "+err.Error()))
			return
		}
		var h hash.Hash
		switch form.Get("checksum-algorithm") {
		case "sha512":
			h = sha512.New()
		case "sha256":
			h = sha256.New()
		default:
			answer(w, c.newTask(node, "download", name, "no checksum"))
			return
		}
		h.Write(fetched)
		if got := hex.EncodeToString(h.Sum(nil)); got != form.Get("checksum") {
			answer(w, c.newTask(node, "download", name, "checksum mismatch", "checksum mismatch: got '"+got+"' != expect '"+form.Get("checksum")+"'"))
			return
		}
		data = fetched
	}
	if exit := c.failed(path); exit != "" {
		answer(w, c.newTask(node, how, name, exit, exit))
		return
	}
	if !slices.Contains(c.state.StorageContent[storage], content) {
		refuse(w, http.StatusBadRequest, fmt.Sprintf("storage '%s' does not support '%s' content", storage, content))
		return
	}
	if c.state.Volumes == nil {
		c.state.Volumes = map[string]map[string][]byte{}
	}
	if c.state.Volumes[node] == nil {
		c.state.Volumes[node] = map[string][]byte{}
	}
	c.state.Volumes[node][storage+":"+folder(content)+name] = data
	answer(w, c.newTask(node, how, name, "OK"))
}

// ImportedSize is the size of a disk imported from a cloud image, as
// Debian's is.
const ImportedSize = 3 << 30

// mac makes a MAC address, under Proxmox VE's own prefix.
func mac() string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("bc:24:11:%02x:%02x:%02x", b[0], b[1], b[2])
}

// uuid makes a system UUID, as Proxmox VE gives each virtual machine.
func uuid() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// create creates a guest from its settings, as a member does: a virtual
// machine with its disk imported from a file its storage holds, or a
// container from a template.
func (c *Cluster) create(w http.ResponseWriter, path, node, kind string, form url.Values) {
	id, err := strconv.Atoi(form.Get("vmid"))
	if err != nil {
		refuse(w, http.StatusBadRequest, "vmid: value must be an integer")
		return
	}
	if form.Get("archive") != "" || form.Get("restore") == "1" {
		c.restore(w, path, node, kind, id, form)
		return
	}
	if slices.ContainsFunc(c.state.Guests, func(g Guest) bool { return g.ID == id }) {
		refuse(w, http.StatusInternalServerError, fmt.Sprintf("unable to create VM %d: config file already exists", id))
		return
	}
	if exit := c.failed(path); exit != "" {
		answer(w, c.newTask(node, kind+"create", strconv.Itoa(id), exit, exit))
		return
	}
	g := Guest{ID: id, UID: uuid(), Kind: kind, Node: node, State: "stopped", Settings: map[string]string{}}
	for k := range form {
		g.Settings[k] = form.Get(k)
	}
	g.CPUs, _ = strconv.Atoi(form.Get("cores"))
	mib, _ := strconv.ParseInt(form.Get("memory"), 10, 64)
	g.Memory = mib << 20
	card := func(key string) proxmox.Card {
		_, opts := split(form.Get(key))
		vlan, _ := strconv.Atoi(opts["tag"])
		return proxmox.Card{Name: key, MAC: mac(), Bridge: opts["bridge"], VLAN: vlan}
	}
	if kind == proxmox.VirtualMachine {
		g.Name, g.UUID, g.Agent = form.Get("name"), uuid(), form.Get("agent") == "1"
		first, opts := split(form.Get("scsi0"))
		storage, _, _ := strings.Cut(first, ":")
		if _, ok := c.state.Volumes[node][opts["import-from"]]; !ok {
			answer(w, c.newTask(node, "qmcreate", strconv.Itoa(id), "import failed", "volume '"+opts["import-from"]+"' does not exist"))
			return
		}
		g.Disks = []proxmox.Disk{{Name: "scsi0", Storage: storage, Volume: fmt.Sprintf("vm-%d-disk-0", id), Size: ImportedSize}}
		g.Cards = []proxmox.Card{card("net0")}
		g.Settings["net0"] = "virtio=" + strings.ToUpper(g.Cards[0].MAC) + "," + strings.TrimPrefix(form.Get("net0"), "virtio,")
	} else {
		g.Name = form.Get("hostname")
		if _, ok := c.state.Volumes[node][form.Get("ostemplate")]; !ok {
			answer(w, c.newTask(node, "vzcreate", strconv.Itoa(id), "no template", "volume '"+form.Get("ostemplate")+"' does not exist"))
			return
		}
		first, _ := split(form.Get("rootfs"))
		storage, size, _ := strings.Cut(first, ":")
		gib, _ := strconv.ParseInt(size, 10, 64)
		g.Disks = []proxmox.Disk{{Name: "rootfs", Storage: storage, Volume: fmt.Sprintf("subvol-%d-disk-0", id), Size: gib << 30}}
		g.Cards = []proxmox.Card{card("net0")}
	}
	c.state.Guests = append(c.state.Guests, g)
	answer(w, c.newTask(node, kind+"create", strconv.Itoa(id), "OK"))
}

// split splits a property string into its first value and its options.
func split(value string) (string, map[string]string) {
	opts := map[string]string{}
	first := ""
	for i, part := range strings.Split(value, ",") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			if i == 0 {
				first = part
			}
			continue
		}
		opts[k] = v
	}
	return first, opts
}

// configure changes a guest's settings: a running virtual machine holds
// processors and memory until it restarts, as without hotplug.
func (c *Cluster) configure(w http.ResponseWriter, g *Guest, form url.Values) {
	for _, k := range strings.Split(form.Get("delete"), ",") {
		if k != "" {
			delete(g.Settings, k)
		}
	}
	for k := range form {
		if k == "delete" || k == "digest" {
			continue
		}
		v := form.Get(k)
		if g.Kind == proxmox.VirtualMachine && g.State == "running" && (k == "memory" || k == "cores") {
			if g.Pending == nil {
				g.Pending = map[string]string{}
			}
			g.Pending[k] = v
			continue
		}
		apply(g, k, v)
	}
	answer(w, nil)
}

// apply sets one setting of a guest.
func apply(g *Guest, k, v string) {
	if g.Settings == nil {
		g.Settings = map[string]string{}
	}
	g.Settings[k] = v
	switch k {
	case "name", "hostname":
		g.Name = v
	case "memory":
		mib, _ := strconv.ParseInt(v, 10, 64)
		g.Memory = mib << 20
	case "cores":
		g.CPUs, _ = strconv.Atoi(v)
	}
}

// resize grows a disk; Proxmox VE never shrinks one.
func (c *Cluster) resize(w http.ResponseWriter, g *Guest, form url.Values) {
	size := form.Get("size")
	grow := strings.HasPrefix(size, "+")
	n := proxmox.ParseSize(strings.TrimPrefix(size, "+"))
	for i, d := range g.Disks {
		if d.Name != form.Get("disk") {
			continue
		}
		if grow {
			n += d.Size
		}
		if n < d.Size {
			refuse(w, http.StatusInternalServerError, "shrinking disks is not supported")
			return
		}
		g.Disks[i].Size = n
		answer(w, c.newTask(g.Node, "resize", strconv.Itoa(g.ID), "OK"))
		return
	}
	refuse(w, http.StatusInternalServerError, "disk '"+form.Get("disk")+"' does not exist")
}

// power starts, shuts down, restarts or stops a guest; a start or restart
// takes what was pending, and is told once the request ends. A guest that
// ignores a shutdown stops anyway when the request says forceStop.
func (c *Cluster) power(w http.ResponseWriter, path string, g *Guest, action string, form url.Values) {
	if exit := c.failed(path); exit != "" {
		answer(w, c.newTask(g.Node, "qm"+action, strconv.Itoa(g.ID), exit, exit))
		return
	}
	switch action {
	case "start", "reboot":
		if action == "start" && g.State == "running" {
			answer(w, c.newTask(g.Node, "qmstart", strconv.Itoa(g.ID), "VM "+strconv.Itoa(g.ID)+" already running"))
			return
		}
		if action == "reboot" && g.State != "running" {
			answer(w, c.newTask(g.Node, "qmreboot", strconv.Itoa(g.ID), "VM "+strconv.Itoa(g.ID)+" not running"))
			return
		}
		for k, v := range g.Pending {
			apply(g, k, v)
		}
		g.Pending = nil
		g.State = "running"
		if started := c.started; started != nil {
			copied := *g
			go started(copied)
		}
	case "shutdown":
		if c.state.IgnoresShutdown[g.ID] && form.Get("forceStop") != "1" {
			answer(w, c.newTask(g.Node, "qmshutdown", strconv.Itoa(g.ID), "VM quit/powerdown failed - got timeout"))
			return
		}
		g.State = "stopped"
	case "stop":
		g.State = "stopped"
	}
	answer(w, c.newTask(g.Node, "qm"+action, strconv.Itoa(g.ID), "OK"))
}

// destroy deletes a stopped guest and its disks and, when purged, its place
// in backup jobs: a job that named it alone goes with it.
func (c *Cluster) destroy(w http.ResponseWriter, path string, g *Guest, purge bool) {
	if g.State == "running" {
		answer(w, c.newTask(g.Node, "qmdestroy", strconv.Itoa(g.ID), "VM is running - destroy failed"))
		return
	}
	if exit := c.failed(path); exit != "" {
		answer(w, c.newTask(g.Node, "qmdestroy", strconv.Itoa(g.ID), exit, exit))
		return
	}
	id, node := g.ID, g.Node
	c.state.Guests = slices.DeleteFunc(c.state.Guests, func(x Guest) bool { return x.ID == id })
	if purge {
		c.purgeFromJobs(id)
	}
	answer(w, c.newTask(node, "qmdestroy", strconv.Itoa(id), "OK"))
}
