package proxmoxtest

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/pbs"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// backupLogin is how a backup server's storage signs in: the server and
// port, the token and its secret, the certificate it trusts, the datastore,
// and the fingerprint of the key that encrypts its backups.
type backupLogin struct {
	server             string
	port               int
	username, password string
	fingerprint        string
	datastore          string
	key                string
}

var (
	backupJobPath = regexp.MustCompile(`^/cluster/backup/([^/]+)$`)
	vzdumpPath    = regexp.MustCompile(`^/nodes/([^/]+)/vzdump$`)
)

// serveBackupRead answers the list of backup jobs; false for another path.
func (c *Cluster) serveBackupRead(w http.ResponseWriter, path string) bool {
	if path != "/cluster/backup" {
		return false
	}
	out := []map[string]any{}
	for _, j := range c.state.BackupJobs {
		entry := map[string]any{
			"id": j.ID, "type": "vzdump", "schedule": j.Schedule, "storage": j.Storage, "mode": j.Mode, "notes-template": j.Notes,
			"enabled": flag(j.Enabled), "remove": flag(j.Prune), "repeat-missed": flag(j.RepeatMissed),
		}
		if j.Comment != "" {
			entry["comment"] = j.Comment
		}
		if j.All {
			entry["all"] = 1
		} else if len(j.Guests) > 0 {
			ids := make([]string, len(j.Guests))
			for i, id := range j.Guests {
				ids[i] = strconv.Itoa(id)
			}
			entry["vmid"] = strings.Join(ids, ",")
		}
		if j.Pool != "" {
			entry["pool"] = j.Pool
		}
		if j.Node != "" {
			entry["node"] = j.Node
		}
		out = append(out, entry)
	}
	answer(w, out)
	return true
}

// serveBackupWrite creates, changes and deletes backup jobs, and backs
// guests up at once; false for another path.
func (c *Cluster) serveBackupWrite(w http.ResponseWriter, method, path string, form url.Values) bool {
	switch {
	case path == "/cluster/backup" && method == http.MethodPost:
		id := form.Get("id")
		if slices.ContainsFunc(c.state.BackupJobs, func(j proxmox.BackupJob) bool { return j.ID == id }) {
			refuse(w, http.StatusInternalServerError, "Job '"+id+"' already exists")
			return true
		}
		j := proxmox.BackupJob{ID: id, Enabled: true, Prune: true, Mode: proxmox.SnapshotMode}
		if !c.applyJob(w, &j, form) {
			return true
		}
		c.state.BackupJobs = append(c.state.BackupJobs, j)
		answer(w, nil)
	case backupJobPath.MatchString(path) && (method == http.MethodPut || method == http.MethodDelete):
		id := backupJobPath.FindStringSubmatch(path)[1]
		i := slices.IndexFunc(c.state.BackupJobs, func(j proxmox.BackupJob) bool { return j.ID == id })
		if i < 0 {
			// As Proxmox VE answers it.
			refuse(w, http.StatusBadRequest, "Parameter verification failed. id: No such job '"+id+"'")
			return true
		}
		if method == http.MethodDelete {
			c.state.BackupJobs = slices.Delete(c.state.BackupJobs, i, i+1)
			answer(w, nil)
			return true
		}
		j := c.state.BackupJobs[i]
		if !c.applyJob(w, &j, form) {
			return true
		}
		c.state.BackupJobs[i] = j
		answer(w, nil)
	case vzdumpPath.MatchString(path) && method == http.MethodPost:
		node := vzdumpPath.FindStringSubmatch(path)[1]
		guests := ids(form.Get("vmid"))
		if form.Get("all") == "1" {
			guests = c.guestsOn(node)
		}
		if exit := c.failed(path); exit != "" {
			answer(w, c.newTask(node, "vzdump", "", exit, "TASK ERROR: "+exit))
			return true
		}
		now := c.now()
		answer(w, c.vzdump(node, guests, form.Get("storage"), form.Get("notes-template"), "lanvoy@pam!lanvoy", now))
	default:
		return false
	}
	return true
}

// ids reads a list of guests' IDs as the API takes them.
func ids(text string) []int {
	var out []int
	for _, part := range strings.Split(text, ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(part)); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// applyJob sets a job's settings from a form, as Proxmox VE does, deleting
// those it names; false when it refused them.
func (c *Cluster) applyJob(w http.ResponseWriter, j *proxmox.BackupJob, form url.Values) bool {
	for _, d := range strings.Split(form.Get("delete"), ",") {
		switch d {
		case "vmid":
			j.Guests = nil
		case "all":
			j.All = false
		case "pool":
			j.Pool = ""
		case "node":
			j.Node = ""
		}
	}
	set := func(key string, apply func(string)) {
		if form.Has(key) {
			apply(form.Get(key))
		}
	}
	set("schedule", func(v string) { j.Schedule = v })
	set("storage", func(v string) { j.Storage = v })
	set("mode", func(v string) { j.Mode = v })
	set("notes-template", func(v string) { j.Notes = v })
	set("comment", func(v string) { j.Comment = v })
	set("node", func(v string) { j.Node = v })
	set("vmid", func(v string) { j.Guests = ids(v) })
	set("all", func(v string) { j.All = v == "1" })
	set("enabled", func(v string) { j.Enabled = v == "1" })
	set("remove", func(v string) { j.Prune = v == "1" })
	set("repeat-missed", func(v string) { j.RepeatMissed = v == "1" })
	if _, err := scheduleOf(j.Schedule); err != nil {
		refuse(w, http.StatusBadRequest, "schedule: "+err.Error())
		return false
	}
	if !slices.ContainsFunc(c.definitions(), func(d proxmox.StorageDefinition) bool { return d.Name == j.Storage }) {
		refuse(w, http.StatusInternalServerError, "storage '"+j.Storage+"' does not exist")
		return false
	}
	if !j.All && len(j.Guests) == 0 && j.Pool == "" {
		refuse(w, http.StatusBadRequest, "one of 'all', 'vmid' or 'pool' must be set")
		return false
	}
	return true
}

// schedule is a calendar event of the form Lanvoy writes: optional days,
// such as mon,wed or mon..fri, then a time of day.
type schedule struct {
	days         map[time.Weekday]bool // Nil for every day.
	hour, minute int
}

var dayNames = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday, "thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

func scheduleOf(text string) (schedule, error) {
	var s schedule
	fields := strings.Fields(text)
	if len(fields) == 0 || len(fields) > 2 {
		return s, fmt.Errorf("unable to parse calendar event '%s'", text)
	}
	if len(fields) == 2 {
		s.days = map[time.Weekday]bool{}
		for _, part := range strings.Split(fields[0], ",") {
			from, to, ranged := strings.Cut(part, "..")
			a, ok := dayNames[from]
			if !ok {
				return s, fmt.Errorf("unable to parse calendar event '%s'", text)
			}
			b := a
			if ranged {
				if b, ok = dayNames[to]; !ok {
					return s, fmt.Errorf("unable to parse calendar event '%s'", text)
				}
			}
			for d := a; ; d = (d + 1) % 7 {
				s.days[d] = true
				if d == b {
					break
				}
			}
		}
	}
	at, err := time.Parse("15:04", fields[len(fields)-1])
	if err != nil {
		return s, fmt.Errorf("unable to parse calendar event '%s'", text)
	}
	s.hour, s.minute = at.Hour(), at.Minute()
	return s, nil
}

// due reports whether the schedule runs at a time, to the minute.
func (s schedule) due(at time.Time) bool {
	return (s.days == nil || s.days[at.Weekday()]) && at.Hour() == s.hour && at.Minute() == s.minute
}

// guestsOn lists the IDs of the guests on a member, in order, as vzdump
// backs them up.
func (c *Cluster) guestsOn(node string) []int {
	var out []int
	for _, g := range c.state.Guests {
		if g.Node == node {
			out = append(out, g.ID)
		}
	}
	slices.Sort(out)
	return out
}

// RunScheduled runs the backup jobs due at a time, in each member's own
// time zone, as each online member's scheduler does: for the guests each
// covers on that member, started by root.
func (c *Cluster) RunScheduled(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, j := range c.state.BackupJobs {
		sched, err := scheduleOf(j.Schedule)
		if err != nil || !j.Enabled {
			continue
		}
		for _, m := range c.state.Members {
			local := at
			if m.TimeZone != "" {
				if loc, err := time.LoadLocation(m.TimeZone); err == nil {
					local = at.In(loc)
				}
			}
			if !m.Online || !sched.due(local) || (j.Node != "" && j.Node != m.Name) {
				continue
			}
			var guests []int
			for _, id := range c.guestsOn(m.Name) {
				if j.All || slices.Contains(j.Guests, id) {
					guests = append(guests, id)
				}
			}
			if len(guests) > 0 {
				c.vzdump(m.Name, guests, j.Storage, j.Notes, "root@pam", at)
			}
		}
	}
}

// vzdump backs guests of a member up to a storage, as vzdump does, with
// notes from a template, and returns its task, which logs each guest's
// result as vzdump writes it.
func (c *Cluster) vzdump(node string, guests []int, storage, notes, user string, at time.Time) string {
	list := make([]string, len(guests))
	for i, id := range guests {
		list[i] = strconv.Itoa(id)
	}
	log := []string{fmt.Sprintf("INFO: starting new backup job: vzdump %s --remove 0 --notes-template '%s' --storage %s --mode snapshot",
		strings.Join(list, " "), notes, storage)}
	failed := false
	login, known := c.logins[storage]
	for _, id := range guests {
		i := slices.IndexFunc(c.state.Guests, func(g Guest) bool { return g.ID == id && g.Node == node })
		if i < 0 {
			log = append(log, fmt.Sprintf("ERROR: Backup of VM %d failed - unable to find VM '%d'", id, id))
			failed = true
			continue
		}
		g := c.state.Guests[i]
		log = append(log, fmt.Sprintf("INFO: Starting Backup of VM %d (%s)", id, g.Kind), "INFO: Backup started at "+at.Format("2006-01-02 15:04:05"))
		kind := pbs.VirtualMachineBackup
		if g.Kind == proxmox.Container {
			kind = pbs.ContainerBackup
		}
		var size int64
		for _, d := range g.Disks {
			size += d.Size
		}
		err := error(nil)
		switch {
		case c.state.FailBackups[id] != "":
			err = errors.New(c.state.FailBackups[id])
		case !known:
			err = fmt.Errorf("storage '%s' does not exist", storage)
		case c.member(node) != nil && c.member(node).NoBackupRoute:
			err = fmt.Errorf("connect to %s failed: No route to host", login.server)
		case c.state.BackupTo == nil:
			err = errNoBackupServer
		default:
			err = c.state.BackupTo(BackupWrite{Server: login.server, Port: login.port, Username: login.username, Password: login.password,
				Fingerprint: login.fingerprint, Datastore: login.datastore, Kind: kind, ID: strconv.Itoa(id),
				Notes: strings.ReplaceAll(notes, "{{guestname}}", g.Name), KeyFingerprint: login.key, Size: size, At: at})
		}
		if err != nil {
			log = append(log, fmt.Sprintf("ERROR: Backup of VM %d failed - %v", id, err))
			failed = true
			continue
		}
		if c.backups == nil {
			c.backups = map[string]Guest{}
		}
		kept := g
		kept.Settings = maps(g.Settings)
		kept.Cards, kept.Disks = slices.Clone(g.Cards), slices.Clone(g.Disks)
		c.backups[proxmox.BackupVolume(storage, g.Kind, id, at)] = kept
		log = append(log, "INFO: creating Proxmox Backup Server archive '"+kind+"/"+strconv.Itoa(id)+"/"+at.UTC().Format("2006-01-02T15:04:05Z")+"'",
			"INFO: adding notes to backup", fmt.Sprintf("INFO: Finished Backup of VM %d (00:00:07)", id))
	}
	exit := "OK"
	if failed {
		exit = "job errors"
		log = append(log, "INFO: Backup job finished with errors", "", "TASK ERROR: job errors")
	} else {
		log = append(log, "INFO: Backup job finished successfully", "TASK OK")
	}
	id := ""
	if len(guests) == 1 {
		id = strconv.Itoa(guests[0])
	}
	return c.newTaskBy(node, "vzdump", id, user, at, at.Add(10*time.Second), exit, log...)
}

func maps(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// listTasks answers a member's tasks, the most recent first, of the kind
// and since the time the query gives.
func (c *Cluster) listTasks(w http.ResponseWriter, node string, q url.Values) {
	since, _ := strconv.ParseInt(q.Get("since"), 10, 64)
	type entry struct {
		upid string
		t    task
	}
	var found []entry
	for upid, t := range c.tasks {
		if t.node == node && (q.Get("typefilter") == "" || t.kind == q.Get("typefilter")) && t.start.Unix() >= since {
			found = append(found, entry{upid, t})
		}
	}
	slices.SortFunc(found, func(a, b entry) int { return b.t.start.Compare(a.t.start) })
	out := []map[string]any{}
	for _, e := range found {
		out = append(out, map[string]any{
			"upid": e.upid, "node": node, "type": e.t.kind, "id": e.t.id, "user": e.t.user, "starttime": e.t.start.Unix(),
			"endtime": e.t.end.Unix(), "status": e.t.exit,
		})
	}
	answer(w, out)
}

// purgeFromJobs takes a deleted guest out of the backup jobs that name it,
// as Proxmox VE's purge does: a job that named it alone goes.
func (c *Cluster) purgeFromJobs(id int) {
	var kept []proxmox.BackupJob
	for _, j := range c.state.BackupJobs {
		if !j.All && slices.Contains(j.Guests, id) {
			j.Guests = slices.DeleteFunc(slices.Clone(j.Guests), func(x int) bool { return x == id })
			if len(j.Guests) == 0 && j.Pool == "" {
				continue
			}
		}
		kept = append(kept, j)
	}
	c.state.BackupJobs = kept
}

// restore restores a backup the cluster took as the guest id on a member:
// over that guest, which must be stopped, or as a new guest whose cards
// take new MAC addresses.
func (c *Cluster) restore(w http.ResponseWriter, path, node, kind string, id int, form url.Values) {
	volume := form.Get("archive")
	if kind == proxmox.Container {
		volume = form.Get("ostemplate")
	}
	backup, ok := c.backups[volume]
	if !ok || backup.Kind != kind {
		refuse(w, http.StatusInternalServerError, "unable to restore '"+volume+"': no such backup")
		return
	}
	over := form.Get("force") == "1"
	i := slices.IndexFunc(c.state.Guests, func(g Guest) bool { return g.ID == id })
	switch {
	case i >= 0 && !over:
		refuse(w, http.StatusInternalServerError, fmt.Sprintf("unable to restore VM %d: config file already exists", id))
		return
	case i >= 0 && c.state.Guests[i].State == "running":
		why := "VM is running"
		if kind == proxmox.Container {
			why = "can't overwrite running container"
		}
		refuse(w, http.StatusInternalServerError, why)
		return
	}
	if exit := c.failed(path); exit != "" {
		answer(w, c.newTask(node, kind+"restore", strconv.Itoa(id), exit, exit))
		return
	}
	restored := backup
	restored.ID, restored.Node, restored.State, restored.Listed = id, node, "stopped", ""
	restored.Settings = maps(backup.Settings)
	restored.Snapshots, restored.Interfaces, restored.Pending = nil, nil, nil
	restored.Cards, restored.Disks = slices.Clone(backup.Cards), slices.Clone(backup.Disks)
	if over {
		restored.UID = c.state.Guests[i].UID
	} else {
		restored.UID = uuid()
		if kind == proxmox.VirtualMachine {
			restored.UUID = uuid()
		}
		for k := range restored.Cards {
			restored.Cards[k].MAC = mac()
			if value, ok := restored.Settings[restored.Cards[k].Name]; ok {
				restored.Settings[restored.Cards[k].Name] = withMAC(kind, value, restored.Cards[k].MAC)
			}
		}
	}
	for k := range restored.Disks {
		prefix := "vm"
		if kind == proxmox.Container {
			prefix = "subvol"
		}
		if storage := form.Get("storage"); storage != "" {
			restored.Disks[k].Storage = storage
		}
		restored.Disks[k].Volume = fmt.Sprintf("%s-%d-disk-%d", prefix, id, k+1)
	}
	if over {
		c.state.Guests[i] = restored
	} else {
		c.state.Guests = append(c.state.Guests, restored)
	}
	answer(w, c.newTask(node, kind+"restore", strconv.Itoa(id), "OK"))
}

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
	if c.logins == nil {
		c.logins = map[string]backupLogin{}
	}
	login := backupLogin{server: form.Get("server"), port: port, username: form.Get("username"), password: form.Get("password"),
		fingerprint: form.Get("fingerprint"), datastore: form.Get("datastore")}
	if key, err := pbs.ReadKey([]byte(form.Get("encryption-key"))); err == nil {
		login.key = key.Fingerprint
	}
	c.logins[name] = login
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
