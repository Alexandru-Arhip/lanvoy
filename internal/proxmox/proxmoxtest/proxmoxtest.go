// Package proxmoxtest is a pretend Proxmox VE cluster for tests: its API over
// HTTPS, with a certificate its own authority signs, that keeps API tokens
// and reports the status, resources and guests a test gives it.
package proxmoxtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// State is what the pretend cluster is now.
type State struct {
	// ID is the cluster's ID; Name its name, empty for a standalone member.
	ID   string
	Name string
	// Quorate: the cluster holds a majority. A standalone member always
	// does.
	Quorate bool
	Members []Member
	Guests  []Guest
	Storage []proxmox.Storage
	// Down: every member stops answering, as when the network fails.
	Down bool
	// Fail answers the paths it holds, below /api2/json, with their status.
	Fail map[string]int
	// FailTasks has the tasks of the paths it holds, below /api2/json, end
	// with the exit status it gives.
	FailTasks map[string]string
	// StorageContent is what the storage configuration lets each storage
	// hold, by its name.
	StorageContent map[string][]string
	// Volumes are the files each member's storage holds, by member, then by
	// volume ID, as in local:import/debian.qcow2; a shared storage's under
	// each member.
	Volumes map[string]map[string][]byte
	// IgnoresShutdown lists the guests, by ID, that do not answer a request
	// to shut down.
	IgnoresShutdown map[int]bool
	// NoSnapshots lists the storages, by name, that take no snapshots, as
	// a folder holding raw disks does.
	NoSnapshots map[string]bool
	// Lags: the cluster's list of resources gives the guests as they were
	// at the last Settle, as a real cluster's lags behind its members.
	Lags bool
	// Definitions is the storage configuration; nil for one entry for each
	// storage in Storage, on every member.
	Definitions []proxmox.StorageDefinition
	// Ceph is the health of the cluster's own Ceph; nil when it has none.
	Ceph *proxmox.Ceph
	// Slow delays the answers to the paths it holds, below /api2/json, by
	// the time it gives, as a member whose storage hangs answers.
	Slow map[string]time.Duration
	// Rebuilds says how the rebuild of each pool named goes once a disk of
	// it is replaced; one that ends well after two reads otherwise.
	Rebuilds []Rebuild
	// BackupScan answers a member's look at a backup server, as the server
	// at that address would: the datastores the token may back up to. Nil
	// when no backup server answers. It may not call the cluster.
	BackupScan func(server string, port int, username, password, fingerprint string) ([]string, error)
	// BackupSpace is the size each member reports of a backup server's
	// storage once it is added.
	BackupSpace int64
	// BackupJobs are the cluster's backup jobs.
	BackupJobs []proxmox.BackupJob
	// BackupTo sends a member's backup of a guest to the backup server it
	// names, as the server at that address would take it; nil when none
	// answers. It may not call the cluster.
	BackupTo func(BackupWrite) error
	// FailBackups has the backups of the guests it holds, by ID, fail with
	// the reason it gives.
	FailBackups map[int]string
}

// BackupWrite is one guest's backup a member sends a backup server: where,
// signed in how, trusting which certificate, to which datastore; the guest,
// by kind, vm or ct, and ID; its notes, the fingerprint of the key that
// encrypts it, its size and when it was taken.
type BackupWrite struct {
	Server         string
	Port           int
	Username       string
	Password       string
	Fingerprint    string
	Datastore      string
	Kind           string
	ID             string
	Notes          string
	KeyFingerprint string
	Size           int64
	At             time.Time
}

// Member is one member of the pretend cluster.
type Member struct {
	Name    string
	Address string
	Online  bool
	CPUs    int
	Memory  int64
	Used    int64 // Memory in use.
	Disk    int64
	// Load is how busy its processors are, from 0 to 1; 0 reports 5%.
	Load    float64
	Bridges []string
	// Starting: the member's own API does not answer yet, as for a few
	// seconds after it starts, so a call through another member gets 595.
	Starting bool
	// Pools, VolumeGroups and ThinPools are its local storage.
	Pools        []proxmox.Pool
	VolumeGroups []proxmox.VolumeGroup
	ThinPools    []proxmox.ThinPool
	// Inactive lists the storage, by name, it cannot use, as an NFS share
	// whose server does not answer.
	Inactive []string
	// Unreported lists the storage, by name, whose state its status daemon
	// has not sent yet, which the cluster's resources list as unknown, with
	// no space, as Proxmox VE lists a storage just added.
	Unreported []string
	// TimeZone is its time zone; empty for UTC.
	TimeZone string
	// Disks are its disks, as Proxmox VE lists them.
	Disks []proxmox.NodeDisk
	// NoBackupRoute: it reaches no backup server, as when its network has
	// no route to them.
	NoBackupRoute bool
}

// Guest is one guest of the pretend cluster.
type Guest struct {
	ID       int
	UID      string
	Kind     string
	Name     string
	Node     string
	State    string
	Template bool
	// Listed is the state the cluster's list gives, which lags behind the
	// member's; empty for the same as State.
	Listed string
	CPUs   int
	Memory int64
	UUID   string // A virtual machine's.
	Agent  bool   // A virtual machine's guest agent is on and answers.
	Cards  []proxmox.Card
	Disks  []proxmox.Disk
	// Interfaces are what the running guest reports.
	Interfaces []proxmox.Interface
	Snapshots  []proxmox.Snapshot
	// Settings are the settings it was created or changed with, as the API
	// took them; Pending, those a running virtual machine holds until it
	// restarts.
	Settings map[string]string
	Pending  map[string]string
}

// Cluster is a pretend Proxmox VE cluster, reached at one address whatever
// member is asked.
type Cluster struct {
	srv       *httptest.Server
	authority []byte

	mu       sync.Mutex
	state    State
	tokens   map[string]string
	requests []string
	tasks    map[string]task
	sent     []Sent
	listed   []Guest // The guests as of the last Settle.
	// rebuilding are the pools rebuilding now.
	rebuilding []Rebuild
	// fetch fetches what a member downloads; started is told of each start
	// of a guest. Neither may call the cluster.
	fetch   func(node, url string) ([]byte, error)
	started func(Guest)
	// snapshotted and rolledBack are told of each snapshot and rollback.
	snapshotted, rolledBack func(g Guest, name string)
	// logins are how each backup server's storage signs in, by its name;
	// backups, each backup taken, by its volume, with the guest as it was.
	logins  map[string]backupLogin
	backups map[string]Guest
	// clock tells the time tasks start and end at; nil for the time now.
	clock func() time.Time
}

// New starts a pretend cluster in state. It stops when the test ends.
func New(t testing.TB, state State) *Cluster {
	t.Helper()
	authority, leaf := certificates(t)
	c := &Cluster{authority: authority, state: state, tokens: map[string]string{}}
	c.srv = httptest.NewUnstartedServer(http.HandlerFunc(c.serve))
	c.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	c.srv.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}, MinVersion: tls.VersionTLS12}
	c.srv.StartTLS()
	t.Cleanup(c.srv.Close)
	return c
}

// certificates makes the cluster's authority, in PEM, and a member's
// certificate it signs, which names no address the client reaches, as a
// member's often does not.
func certificates(t testing.TB) ([]byte, tls.Certificate) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Proxmox Virtual Environment", Organization: []string{"PVE Cluster Manager CA"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err = x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "pve-1"},
		DNSNames:     []string{"pve-1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: key}
}

// Authority returns the cluster's certificate authority, in PEM, as
// /etc/pve/pve-root-ca.pem holds it.
func (c *Cluster) Authority() []byte {
	return c.authority
}

// Address returns where the cluster answers, whatever member is asked.
func (c *Cluster) Address() string {
	return c.srv.Listener.Addr().String()
}

// Update changes the cluster's state.
func (c *Cluster) Update(change func(*State)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change(&c.state)
}

// State returns the cluster's state now.
func (c *Cluster) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// AddToken creates the API token id, or replaces its secret, as pveum does,
// and returns the secret.
func (c *Cluster) AddToken(id string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b [16]byte
	_, _ = rand.Read(b[:])
	secret := fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
	c.tokens[id] = secret
	return secret
}

// RemoveToken removes the API token id, as pveum does.
func (c *Cluster) RemoveToken(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.tokens, id)
}

// Tokens lists the API tokens' IDs.
func (c *Cluster) Tokens() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var ids []string
	for id := range c.tokens {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// StatusJSON returns the cluster's status as a member's
// "pvesh get /cluster/status --output-format json" prints it.
func (c *Cluster) StatusJSON() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	out, _ := json.Marshal(c.status())
	return out
}

// Requests lists the paths asked so far, below /api2/json.
func (c *Cluster) Requests() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.requests)
}

var guestPath = regexp.MustCompile(`^/nodes/([^/]+)/(qemu|lxc)/(\d+)/(config|snapshot|interfaces|agent/network-get-interfaces|status/current)$`)

func (c *Cluster) serve(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	delay := c.state.Slow[strings.TrimPrefix(r.URL.Path, "/api2/json")]
	c.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state.Down {
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	path, ok := strings.CutPrefix(r.URL.Path, "/api2/json")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		c.requests = append(c.requests, r.Method+" "+path)
	} else {
		c.requests = append(c.requests, path)
	}
	if !c.authorized(r.Header.Get("Authorization")) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if status, ok := c.state.Fail[path]; ok {
		refuse(w, status, "pretend failure")
		return
	}
	if r.Method != http.MethodGet {
		c.serveWrite(w, r, path)
		return
	}
	if c.serveRead(w, r, path) || c.serveStorage(w, path) || c.servePoolRead(w, path) || c.serveBackupScan(w, r, path) || c.serveBackupRead(w, path) {
		return
	}
	switch path {
	case "/version":
		answer(w, map[string]string{"version": "9.3.1", "release": "9.3", "repoid": "4cbab754"})
	case "/cluster/status":
		answer(w, c.status())
	case "/cluster/resources":
		answer(w, c.resources())
	default:
		m := guestPath.FindStringSubmatch(path)
		if m == nil {
			refuse(w, http.StatusNotImplemented, "Method '"+path+"' not implemented")
			return
		}
		id, _ := strconv.Atoi(m[3])
		g := c.guest(m[1], m[2], id)
		if g == nil {
			refuse(w, http.StatusInternalServerError, fmt.Sprintf("Configuration file 'nodes/%s/%s/%d.conf' does not exist", m[1], m[2], id))
			return
		}
		c.serveGuest(w, *g, m[4])
	}
}

func (c *Cluster) authorized(header string) bool {
	rest, ok := strings.CutPrefix(header, "PVEAPIToken=")
	if !ok {
		return false
	}
	at := strings.LastIndex(rest, "=")
	if at < 0 {
		return false
	}
	secret, kept := c.tokens[rest[:at]]
	return kept && secret == rest[at+1:]
}

func answer(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func refuse(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "message": message + "\n"})
}

func flag(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (c *Cluster) status() []map[string]any {
	s := c.state
	var out []map[string]any
	if s.Name != "" {
		out = append(out, map[string]any{
			"type": "cluster", "id": "cluster", "name": s.Name, "nodes": len(s.Members), "quorate": flag(s.Quorate),
			"version": 3, "cluster-id": s.ID,
		})
	}
	for i, m := range s.Members {
		entry := map[string]any{
			"type": "node", "id": "node/" + m.Name, "name": m.Name, "ip": m.Address, "online": flag(m.Online),
			"local": flag(i == 0), "nodeid": i + 1, "level": "",
		}
		if s.Name == "" {
			entry["cluster-id"] = s.ID
		}
		out = append(out, entry)
	}
	return out
}

// Settle has the cluster's list of resources catch up with its members.
func (c *Cluster) Settle() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listed = slices.Clone(c.state.Guests)
}

func (c *Cluster) resources() []map[string]any {
	s := c.state
	if s.Lags {
		s.Guests = c.listed
	}
	var out []map[string]any
	for _, m := range s.Members {
		status := "offline"
		if m.Online {
			status = "online"
		}
		load := m.Load
		if load == 0 {
			load = 0.05
		}
		out = append(out, map[string]any{
			"type": "node", "id": "node/" + m.Name, "node": m.Name, "status": status, "maxcpu": m.CPUs, "cpu": load,
			"maxmem": m.Memory, "mem": m.Used, "maxdisk": m.Disk, "disk": m.Disk / 4,
		})
	}
	for _, g := range s.Guests {
		var disk int64
		for _, d := range g.Disks {
			disk += d.Size
		}
		listed := g.State
		if g.Listed != "" {
			listed = g.Listed
		}
		out = append(out, map[string]any{
			"type": g.Kind, "id": g.Kind + "/" + strconv.Itoa(g.ID), "vmid": g.ID, "uid": g.UID, "name": g.Name, "node": g.Node,
			"status": listed, "template": flag(g.Template), "maxcpu": g.CPUs, "maxmem": g.Memory, "maxdisk": disk,
		})
	}
	for _, st := range s.Storage {
		entry := map[string]any{
			"type": "storage", "id": "storage/" + st.Node + "/" + st.Name, "storage": st.Name, "node": st.Node,
			"plugintype": st.Type, "shared": flag(st.Shared), "maxdisk": st.Size, "disk": st.Used, "status": "available",
			"content": strings.Join(st.Content, ","),
		}
		if m := c.member(st.Node); m != nil && slices.Contains(m.Unreported, st.Name) {
			delete(entry, "maxdisk")
			delete(entry, "disk")
			entry["status"] = "unknown"
		}
		out = append(out, entry)
	}
	return out
}

func (c *Cluster) guest(node, kind string, id int) *Guest {
	for i, g := range c.state.Guests {
		if g.ID == id && g.Kind == kind && g.Node == node {
			return &c.state.Guests[i]
		}
	}
	return nil
}

// size writes bytes as Proxmox VE writes sizes.
func size(n int64) string {
	if n%(1<<30) == 0 {
		return strconv.FormatInt(n>>30, 10) + "G"
	}
	return strconv.FormatInt(n>>20, 10) + "M"
}

func (c *Cluster) serveGuest(w http.ResponseWriter, g Guest, what string) {
	switch what {
	case "status/current":
		answer(w, map[string]any{"status": g.State, "vmid": g.ID, "name": g.Name})
	case "config":
		cfg := map[string]any{"cores": g.CPUs, "memory": strconv.FormatInt(g.Memory>>20, 10), "name": g.Name}
		for _, card := range g.Cards {
			value := "virtio=" + strings.ToUpper(card.MAC) + ",bridge=" + card.Bridge
			if g.Kind == proxmox.Container {
				value = "name=eth" + strings.TrimPrefix(card.Name, "net") + ",bridge=" + card.Bridge +
					",hwaddr=" + strings.ToUpper(card.MAC) + ",ip=dhcp,type=veth"
			}
			if card.VLAN != 0 {
				value += ",tag=" + strconv.Itoa(card.VLAN)
			}
			// A container's card set through the API keeps what it was set
			// with, with the MAC address Proxmox VE gave it.
			if set, ok := g.Settings[card.Name]; ok && g.Kind == proxmox.Container {
				value = set
				if !strings.Contains(set, "hwaddr=") {
					value += ",hwaddr=" + strings.ToUpper(card.MAC)
				}
			}
			cfg[card.Name] = value
		}
		for _, d := range g.Disks {
			cfg[d.Name] = d.Storage + ":" + d.Volume + ",size=" + size(d.Size)
		}
		if g.Kind == proxmox.VirtualMachine {
			cfg["sockets"] = 1
			cfg["smbios1"] = "uuid=" + g.UUID
			cfg["agent"] = strconv.Itoa(flag(g.Agent))
			cfg["ide2"] = "none,media=cdrom"
		} else {
			cfg["hostname"] = g.Name
			delete(cfg, "name")
		}
		// The settings it was created or changed with, beside what the
		// fields above give.
		for k, v := range g.Settings {
			if _, set := cfg[k]; !set || k == "ide2" {
				cfg[k] = v
			}
		}
		answer(w, cfg)
	case "snapshot":
		var out []map[string]any
		for _, s := range g.Snapshots {
			out = append(out, map[string]any{"name": s.Name, "snaptime": s.Taken.Unix(), "description": s.Description, "parent": s.Parent})
		}
		out = append(out, map[string]any{"name": "current", "description": "You are here!"})
		answer(w, out)
	case "interfaces":
		if g.State != "running" {
			refuse(w, http.StatusInternalServerError, "CT "+strconv.Itoa(g.ID)+" not running")
			return
		}
		out := []map[string]any{{"name": "lo", "hwaddr": "00:00:00:00:00:00", "inet": "127.0.0.1/8"}}
		for _, i := range g.Interfaces {
			entry := map[string]any{"name": i.Name, "hwaddr": i.MAC}
			for _, a := range i.Addresses {
				if ip, _, err := net.ParseCIDR(a); err == nil && ip.To4() != nil {
					entry["inet"] = a
				} else {
					entry["inet6"] = a
				}
			}
			out = append(out, entry)
		}
		answer(w, out)
	case "agent/network-get-interfaces":
		if g.State != "running" || !g.Agent {
			refuse(w, http.StatusInternalServerError, "QEMU guest agent is not running")
			return
		}
		result := []map[string]any{{"name": "lo", "hardware-address": "00:00:00:00:00:00",
			"ip-addresses": []map[string]any{{"ip-address": "127.0.0.1", "ip-address-type": "ipv4", "prefix": 8}}}}
		for _, i := range g.Interfaces {
			var addrs []map[string]any
			for _, a := range i.Addresses {
				ip, n, err := net.ParseCIDR(a)
				if err != nil {
					continue
				}
				prefix, _ := n.Mask.Size()
				kind := "ipv6"
				if ip.To4() != nil {
					kind = "ipv4"
				}
				addrs = append(addrs, map[string]any{"ip-address": ip.String(), "ip-address-type": kind, "prefix": prefix})
			}
			result = append(result, map[string]any{"name": i.Name, "hardware-address": i.MAC, "ip-addresses": addrs})
		}
		answer(w, map[string]any{"result": result})
	}
}
