// Package pbstest is a pretend Proxmox Backup Server for tests: its API over
// HTTPS, with a certificate it signed itself, that keeps API tokens, users,
// permissions, datastores, verification and prune jobs, as a test gives them
// or Lanvoy creates them, and the backups members send it.
package pbstest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/pbs"
)

// Datastore is one datastore of the pretend server, with its space.
type Datastore struct {
	Name       string
	Path       string
	GCSchedule string
	Comment    string
	Total      int64
	Used       int64
}

// ACL is one permission: AuthID, a user or a token, has Role on Path.
type ACL struct {
	Path   string
	AuthID string
	Role   string
}

// Snapshot is one backup a datastore of the pretend server holds: of a
// guest, by kind, vm or ct, and ID, taken at a time, with its notes and
// size, encrypted with the key of Fingerprint, empty for none, by Owner, the
// token that made it; Verified is ok or failed once a verification read it,
// at VerifiedAt.
type Snapshot struct {
	Store       string
	Kind        string
	ID          string
	Taken       time.Time
	Notes       string
	Size        int64
	Fingerprint string
	Owner       string
	Verified    string
	VerifiedAt  time.Time
}

// Key names a backup: its datastore, kind, guest and time.
func (s Snapshot) Key() string {
	return s.Store + ":" + s.Kind + "/" + s.ID + "/" + strconv.FormatInt(s.Taken.Unix(), 10)
}

// State is what the pretend server is now.
type State struct {
	Datastores []Datastore
	VerifyJobs []pbs.VerifyJob
	PruneJobs  []pbs.PruneJob
	Snapshots  []Snapshot
	// VerifyFails lists the backups, by Snapshot.Key, a verification finds
	// damaged.
	VerifyFails map[string]bool
	// Users are the users' IDs; Tokens, each user's tokens' names.
	Users  []string
	Tokens map[string][]string
	ACLs   []ACL
	// Folders are the empty folders a datastore may be created in, with
	// the space of the file system each is on, as a ZFS dataset just
	// created.
	Folders map[string]int64
	// Down: the server stops answering, as when the network fails.
	Down bool
	// Fail answers the paths it holds, below /api2/json, with their status.
	Fail map[string]int
	// UsageError is what the usage of each datastore named says instead of
	// its space, as for one whose disk failed.
	UsageError map[string]string
	// ACLLag is how many checks of a token's datastores, its own listing or
	// a member's scan, still see the permissions from before the last one
	// given, as the server's cache does for a few seconds.
	ACLLag int
}

// Server is a pretend Proxmox Backup Server.
type Server struct {
	srv         *httptest.Server
	fingerprint string

	mu       sync.Mutex
	state    State
	secrets  map[string]string // By token ID.
	requests []string
	scans    []string // The tokens members scanned with.
	cached   []ACL    // The permissions the cache holds while lag lasts.
	lag      int
}

// New starts a pretend backup server in state. It stops when the test ends.
func New(t testing.TB, state State) *Server {
	t.Helper()
	cert, der := certificate(t)
	s := &Server{state: state, secrets: map[string]string{}, fingerprint: pbs.Fingerprint(der)}
	if s.state.Tokens == nil {
		s.state.Tokens = map[string][]string{}
	}
	if s.state.Folders == nil {
		s.state.Folders = map[string]int64{}
	}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	s.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	s.srv.StartTLS()
	t.Cleanup(s.srv.Close)
	return s
}

// certificate makes the server's own certificate, as its installer does,
// naming no address a client reaches.
func certificate(t testing.TB) (tls.Certificate, []byte) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "pbs", Organization: []string{"Proxmox Backup Server"}},
		DNSNames:     []string{"pbs"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, der
}

// Address returns where the server answers.
func (s *Server) Address() string {
	return s.srv.Listener.Addr().String()
}

// HostPort returns the host and port the server answers at.
func (s *Server) HostPort() (string, int) {
	host, port, _ := net.SplitHostPort(s.Address())
	n, _ := strconv.Atoi(port)
	return host, n
}

// Fingerprint returns the SHA-256 fingerprint of the server's certificate,
// as proxmox-backup-manager cert info prints it.
func (s *Server) Fingerprint() string {
	return s.fingerprint
}

// Update changes the server's state.
func (s *Server) Update(change func(*State)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(&s.state)
}

// State returns the server's state now.
func (s *Server) State() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// Requests lists what was asked so far, below /api2/json: a read by its
// path, anything else by its method and path.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// newSecret makes a token's secret, as the server writes them.
func newSecret() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// AddToken creates the token id, user@realm!name, or replaces its secret,
// creating its user if need be, as proxmox-backup-manager does, and returns
// the secret.
func (s *Server) AddToken(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addToken(id)
}

// Secret returns the secret of the token id, or nothing if it has none.
func (s *Server) Secret(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.secrets[id]
}

func (s *Server) addToken(id string) string {
	user, name, _ := strings.Cut(id, "!")
	if !slices.Contains(s.state.Users, user) {
		s.state.Users = append(s.state.Users, user)
	}
	if !slices.Contains(s.state.Tokens[user], name) {
		s.state.Tokens[user] = append(s.state.Tokens[user], name)
	}
	secret := newSecret()
	s.secrets[id] = secret
	return secret
}

// Grant gives authID role on path, as proxmox-backup-manager acl update
// does.
func (s *Server) Grant(path, role, authID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.grant(path, role, authID)
}

func (s *Server) grant(path, role, authID string) {
	acl := ACL{Path: path, AuthID: authID, Role: role}
	if slices.Contains(s.state.ACLs, acl) {
		return
	}
	if s.state.ACLLag > 0 {
		if s.lag == 0 {
			s.cached = slices.Clone(s.state.ACLs)
		}
		s.lag = s.state.ACLLag
	}
	s.state.ACLs = append(s.state.ACLs, acl)
}

// allowed reports whether acls give authID role on path, or Admin on the
// root.
func allowed(acls []ACL, authID, path, role string) bool {
	return slices.ContainsFunc(acls, func(a ACL) bool {
		return a.AuthID == authID && ((a.Path == path && a.Role == role) || (a.Path == "/" && a.Role == pbs.AdminRole))
	})
}

// may reports whether authID has role on path, or Admin on the root.
func (s *Server) may(authID, path, role string) bool {
	return allowed(s.state.ACLs, authID, path, role)
}

// visible lists the datastores a token, and its user, may back up to, by
// the permissions the server's cache holds.
func (s *Server) visible(tokenID string) []string {
	acls := s.state.ACLs
	if s.lag > 0 {
		acls, s.lag = s.cached, s.lag-1
	}
	user, _, _ := strings.Cut(tokenID, "!")
	out := []string{}
	for _, d := range s.state.Datastores {
		path := "/datastore/" + d.Name
		if allowed(acls, tokenID, path, pbs.BackupRole) && allowed(acls, user, path, pbs.BackupRole) {
			out = append(out, d.Name)
		}
	}
	return out
}

// mayToken reports whether a token, and its user, have role on path, as the
// server requires of a token.
func (s *Server) mayToken(tokenID, path, role string) bool {
	user, _, _ := strings.Cut(tokenID, "!")
	return s.may(tokenID, path, role) && s.may(user, path, role)
}

// Scans lists the tokens each scan that signed in used, in order.
func (s *Server) Scans() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.scans)
}

// Scan lists the datastores a token may back up to, as a Proxmox VE
// member's scan of a backup server does: it reaches the server, checks its
// certificate against fingerprint, and signs in with the token.
func (s *Server) Scan(tokenID, secret, fingerprint string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.state.Down:
		return nil, fmt.Errorf("error fetching datastores - connect to %s failed: no route to host", s.Address())
	case !strings.EqualFold(fingerprint, s.fingerprint):
		return nil, fmt.Errorf("error fetching datastores - fingerprint '%s' not verified", s.fingerprint)
	case s.secrets[tokenID] == "" || s.secrets[tokenID] != secret:
		return nil, fmt.Errorf("error fetching datastores - 401 Unauthorized")
	}
	s.scans = append(s.scans, tokenID)
	return s.visible(tokenID), nil
}

// Backup takes a backup of a guest, as a Proxmox VE member's backup client
// sends one: it reaches the server, checks its certificate against
// fingerprint, signs in with the token, which may back up to store or is
// refused, and keeps the backup, of kind vm or ct, taken at a time,
// encrypted with the key of keyFingerprint, empty for none.
func (s *Server) Backup(tokenID, secret, fingerprint, store, kind, id, notes, keyFingerprint string, size int64, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.state.Down:
		return fmt.Errorf("connect to %s failed: no route to host", s.Address())
	case !strings.EqualFold(fingerprint, s.fingerprint):
		return fmt.Errorf("certificate validation failed - fingerprint '%s' not verified", s.fingerprint)
	case s.secrets[tokenID] == "" || s.secrets[tokenID] != secret:
		return errors.New("authentication failed - invalid credentials")
	case !slices.ContainsFunc(s.state.Datastores, func(d Datastore) bool { return d.Name == store }):
		return fmt.Errorf("datastore '%s' does not exist", store)
	case !s.mayToken(tokenID, "/datastore/"+store, pbs.BackupRole):
		return fmt.Errorf("permission check failed - missing Datastore.Backup on /datastore/%s", store)
	}
	s.state.Snapshots = append(s.state.Snapshots, Snapshot{Store: store, Kind: kind, ID: id, Taken: at.Truncate(time.Second), Notes: notes, Size: size,
		Fingerprint: keyFingerprint, Owner: tokenID})
	return nil
}

var (
	tokenPath     = regexp.MustCompile(`^/access/users/([^/]+)/token(?:/([^/]+))?$`)
	taskPath      = regexp.MustCompile(`^/nodes/localhost/tasks/([^/]+)/status$`)
	verifyOne     = regexp.MustCompile(`^/config/verify/([^/]+)$`)
	verifyRun     = regexp.MustCompile(`^/admin/verify/([^/]+)/run$`)
	pruneOne      = regexp.MustCompile(`^/config/prune/([^/]+)$`)
	snapshotsPath = regexp.MustCompile(`^/admin/datastore/([^/]+)/snapshots$`)
)

// snapshots answers a datastore's backups, as the server lists them.
func (s *Server) snapshots(store string) []map[string]any {
	out := []map[string]any{}
	for _, sn := range s.state.Snapshots {
		if sn.Store != store {
			continue
		}
		mode := "none"
		if sn.Fingerprint != "" {
			mode = "encrypt"
		}
		archive := "root.pxar.didx"
		config := "pct.conf.blob"
		if sn.Kind == pbs.VirtualMachineBackup {
			archive, config = "drive-scsi0.img.fidx", "qemu-server.conf.blob"
		}
		entry := map[string]any{
			"backup-type": sn.Kind, "backup-id": sn.ID, "backup-time": sn.Taken.Unix(), "comment": sn.Notes, "size": sn.Size, "owner": sn.Owner,
			"protected": false,
			"files": []map[string]any{
				{"filename": config, "crypt-mode": mode, "size": 260}, {"filename": archive, "crypt-mode": mode, "size": sn.Size},
				{"filename": "index.json.blob", "crypt-mode": "sign-only", "size": 577}, {"filename": "client.log.blob"},
			},
		}
		if sn.Fingerprint != "" {
			entry["fingerprint"] = sn.Fingerprint
		}
		if sn.Verified != "" {
			entry["verification"] = map[string]any{"state": sn.Verified,
				"upid": fmt.Sprintf("UPID:pbs:00000390:00000296:00000002:%08X:verificationjob:%s:root@pam:", sn.VerifiedAt.Unix(), store)}
		}
		out = append(out, entry)
	}
	return out
}

// verify runs a verification job: it reads the backups of its datastore not
// verified yet, or every one when the job rereads verified ones, and marks
// each ok or failed, as VerifyFails says.
func (s *Server) verify(w http.ResponseWriter, id string) {
	i := slices.IndexFunc(s.state.VerifyJobs, func(j pbs.VerifyJob) bool { return j.ID == id })
	if i < 0 {
		refuse(w, http.StatusBadRequest, "job '"+id+"' does not exist.")
		return
	}
	j := s.state.VerifyJobs[i]
	now := time.Now()
	for k, sn := range s.state.Snapshots {
		if sn.Store != j.Store || (sn.Verified != "" && j.IgnoreVerified != nil && *j.IgnoreVerified) {
			continue
		}
		s.state.Snapshots[k].Verified, s.state.Snapshots[k].VerifiedAt = "ok", now
		if s.state.VerifyFails[sn.Key()] {
			s.state.Snapshots[k].Verified = "failed"
		}
	}
	answer(w, fmt.Sprintf("UPID:pbs:00000390:00000296:00000003:%08X:verificationjob:%s:lanvoy@pam!lanvoy:", now.Unix(), id))
}

// prune creates or changes a prune job from its form.
func (s *Server) prune(w http.ResponseWriter, id string, form url.Values, create bool) {
	i := slices.IndexFunc(s.state.PruneJobs, func(j pbs.PruneJob) bool { return j.ID == id })
	switch {
	case create && i >= 0:
		refuse(w, http.StatusBadRequest, "job '"+id+"' already exists.")
		return
	case !create && i < 0:
		refuse(w, http.StatusBadRequest, "job '"+id+"' does not exist.")
		return
	case create && !slices.ContainsFunc(s.state.Datastores, func(d Datastore) bool { return d.Name == form.Get("store") }):
		refuse(w, http.StatusBadRequest, "datastore '"+form.Get("store")+"' does not exist.")
		return
	}
	var j pbs.PruneJob
	if create {
		j = pbs.PruneJob{ID: id, Store: form.Get("store")}
	} else {
		j = s.state.PruneJobs[i]
	}
	for _, d := range form["delete"] {
		switch d {
		case "keep-daily":
			j.KeepDaily = 0
		case "keep-weekly":
			j.KeepWeekly = 0
		case "keep-monthly":
			j.KeepMonthly = 0
		}
	}
	if v := form.Get("schedule"); v != "" {
		j.Schedule = v
	}
	if v := form.Get("comment"); v != "" {
		j.Comment = v
	}
	for name, keep := range map[string]*int{"keep-daily": &j.KeepDaily, "keep-weekly": &j.KeepWeekly, "keep-monthly": &j.KeepMonthly} {
		if v := form.Get(name); v != "" {
			*keep, _ = strconv.Atoi(v)
		}
	}
	if create {
		s.state.PruneJobs = append(s.state.PruneJobs, j)
	} else {
		s.state.PruneJobs[i] = j
	}
	answer(w, nil)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Down {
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
	if r.Method == http.MethodGet {
		s.requests = append(s.requests, path)
	} else {
		s.requests = append(s.requests, r.Method+" "+path)
	}
	auth, ok := s.authorized(r.Header.Get("Authorization"))
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if status, ok := s.state.Fail[path]; ok {
		refuse(w, status, "pretend failure")
		return
	}
	// Any token lists the datastores it may see.
	if path == "/admin/datastore" && r.Method == http.MethodGet {
		out := []map[string]any{}
		for _, name := range s.visible(auth) {
			out = append(out, map[string]any{"store": name, "backend-type": "filesystem", "mount-status": "nonremovable"})
		}
		answer(w, out)
		return
	}
	// Only Lanvoy's own account administers the server here.
	if !s.mayToken(auth, "/", pbs.AdminRole) {
		refuse(w, http.StatusForbidden, "permission check failed")
		return
	}
	_ = r.ParseForm()
	form := r.Form
	switch {
	case path == "/version" && r.Method == http.MethodGet:
		answer(w, map[string]string{"version": "4.2", "release": "15", "repoid": "bce28e9fd61111e4"})
	case taskPath.MatchString(path):
		answer(w, map[string]string{"status": "stopped", "exitstatus": "OK"})
	case path == "/config/datastore" && r.Method == http.MethodGet:
		out := []map[string]any{}
		for _, d := range s.state.Datastores {
			entry := map[string]any{"name": d.Name, "path": d.Path}
			if d.GCSchedule != "" {
				entry["gc-schedule"] = d.GCSchedule
			}
			if d.Comment != "" {
				entry["comment"] = d.Comment
			}
			out = append(out, entry)
		}
		answer(w, out)
	case path == "/config/datastore" && r.Method == http.MethodPost:
		s.createDatastore(w, form)
	case path == "/status/datastore-usage":
		out := []map[string]any{}
		for _, d := range s.state.Datastores {
			if why := s.state.UsageError[d.Name]; why != "" {
				out = append(out, map[string]any{"store": d.Name, "error": why})
				continue
			}
			out = append(out, map[string]any{"store": d.Name, "total": d.Total, "used": d.Used, "avail": d.Total - d.Used, "history": []any{}})
		}
		answer(w, out)
	case path == "/config/verify" && r.Method == http.MethodGet:
		answer(w, s.state.VerifyJobs)
	case path == "/config/verify" && r.Method == http.MethodPost:
		s.createVerifyJob(w, form)
	case verifyRun.MatchString(path) && r.Method == http.MethodPost:
		s.verify(w, verifyRun.FindStringSubmatch(path)[1])
	case path == "/config/prune" && r.Method == http.MethodGet:
		out := s.state.PruneJobs
		if out == nil {
			out = []pbs.PruneJob{}
		}
		answer(w, out)
	case path == "/config/prune" && r.Method == http.MethodPost:
		s.prune(w, form.Get("id"), form, true)
	case pruneOne.MatchString(path) && r.Method == http.MethodPut:
		s.prune(w, pruneOne.FindStringSubmatch(path)[1], form, false)
	case snapshotsPath.MatchString(path) && r.Method == http.MethodGet:
		store := snapshotsPath.FindStringSubmatch(path)[1]
		if !slices.ContainsFunc(s.state.Datastores, func(d Datastore) bool { return d.Name == store }) {
			refuse(w, http.StatusBadRequest, "datastore '"+store+"' does not exist.")
			return
		}
		answer(w, s.snapshots(store))
	case verifyOne.MatchString(path) && r.Method == http.MethodGet:
		id := verifyOne.FindStringSubmatch(path)[1]
		i := slices.IndexFunc(s.state.VerifyJobs, func(j pbs.VerifyJob) bool { return j.ID == id })
		if i < 0 {
			refuse(w, http.StatusBadRequest, "job '"+id+"' does not exist.")
			return
		}
		answer(w, s.state.VerifyJobs[i])
	case path == "/access/users" && r.Method == http.MethodGet:
		out := []map[string]any{}
		for _, u := range s.state.Users {
			out = append(out, map[string]any{"userid": u, "enable": true})
		}
		answer(w, out)
	case path == "/access/users" && r.Method == http.MethodPost:
		user := form.Get("userid")
		if slices.Contains(s.state.Users, user) {
			refuse(w, http.StatusBadRequest, "user '"+user+"' already exists.")
			return
		}
		s.state.Users = append(s.state.Users, user)
		answer(w, nil)
	case tokenPath.MatchString(path):
		m := tokenPath.FindStringSubmatch(path)
		user, _ := url.PathUnescape(m[1])
		s.serveToken(w, r.Method, user, m[2])
	case path == "/access/acl" && r.Method == http.MethodGet:
		out := []map[string]any{}
		for _, a := range s.state.ACLs {
			if a.Path != form.Get("path") {
				continue
			}
			kind := "user"
			if strings.Contains(a.AuthID, "!") {
				kind = "token"
			}
			out = append(out, map[string]any{"path": a.Path, "ugid": a.AuthID, "ugid_type": kind, "roleid": a.Role, "propagate": true})
		}
		answer(w, out)
	case path == "/access/acl" && r.Method == http.MethodPut:
		s.grant(form.Get("path"), form.Get("role"), form.Get("auth-id"))
		answer(w, nil)
	default:
		refuse(w, http.StatusNotImplemented, "Path '"+path+"' not found.")
	}
}

func (s *Server) authorized(header string) (string, bool) {
	rest, ok := strings.CutPrefix(header, "PBSAPIToken=")
	if !ok {
		return "", false
	}
	at := strings.LastIndex(rest, ":")
	if at < 0 {
		return "", false
	}
	secret, kept := s.secrets[rest[:at]]
	return rest[:at], kept && secret == rest[at+1:]
}

// datastoreName is what a datastore may be named, as the server checks.
var datastoreName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._\-]{2,31}$`)

func (s *Server) createDatastore(w http.ResponseWriter, form url.Values) {
	name, path := form.Get("name"), form.Get("path")
	size, folder := s.state.Folders[path]
	switch {
	case !datastoreName.MatchString(name):
		refuse(w, http.StatusBadRequest, "parameter verification errors: name: value does not match the regex pattern")
		return
	case slices.ContainsFunc(s.state.Datastores, func(d Datastore) bool { return d.Name == name }):
		refuse(w, http.StatusBadRequest, "datastore '"+name+"' already exists.")
		return
	case !folder:
		refuse(w, http.StatusBadRequest, "unable to open "+path+" - No such file or directory")
		return
	}
	delete(s.state.Folders, path)
	s.state.Datastores = append(s.state.Datastores, Datastore{Name: name, Path: path, GCSchedule: form.Get("gc-schedule"), Comment: form.Get("comment"), Total: size})
	answer(w, "UPID:pbs:00001A2B:0000C3D4:00000002:6750A1B2:create-datastore:"+name+":lanvoy@pam!lanvoy:")
}

func (s *Server) createVerifyJob(w http.ResponseWriter, form url.Values) {
	id, store := form.Get("id"), form.Get("store")
	switch {
	case slices.ContainsFunc(s.state.VerifyJobs, func(j pbs.VerifyJob) bool { return j.ID == id }):
		refuse(w, http.StatusBadRequest, "job '"+id+"' already exists.")
		return
	case !slices.ContainsFunc(s.state.Datastores, func(d Datastore) bool { return d.Name == store }):
		refuse(w, http.StatusBadRequest, "datastore '"+store+"' does not exist.")
		return
	}
	j := pbs.VerifyJob{ID: id, Store: store, Schedule: form.Get("schedule"), Comment: form.Get("comment")}
	if v := form.Get("ignore-verified"); v != "" {
		b := v == "true" || v == "1"
		j.IgnoreVerified = &b
	}
	if v := form.Get("outdated-after"); v != "" {
		n, _ := strconv.Atoi(v)
		j.OutdatedAfter = &n
	}
	s.state.VerifyJobs = append(s.state.VerifyJobs, j)
	answer(w, nil)
}

func (s *Server) serveToken(w http.ResponseWriter, method, user, name string) {
	if !slices.Contains(s.state.Users, user) {
		refuse(w, http.StatusBadRequest, "user '"+user+"' does not exist.")
		return
	}
	id := user + "!" + name
	switch {
	case name == "" && method == http.MethodGet:
		out := []map[string]any{}
		for _, t := range s.state.Tokens[user] {
			out = append(out, map[string]any{"token-name": t, "tokenid": user + "!" + t, "enable": true})
		}
		answer(w, out)
	case method == http.MethodPost:
		if slices.Contains(s.state.Tokens[user], name) {
			refuse(w, http.StatusBadRequest, "token '"+name+"' for user '"+user+"' already exists.")
			return
		}
		answer(w, map[string]string{"tokenid": id, "value": s.addToken(id)})
	case method == http.MethodDelete:
		s.state.Tokens[user] = slices.DeleteFunc(s.state.Tokens[user], func(t string) bool { return t == name })
		delete(s.secrets, id)
		// The token's permissions go with it.
		s.state.ACLs = slices.DeleteFunc(s.state.ACLs, func(a ACL) bool { return a.AuthID == id })
		answer(w, nil)
	default:
		refuse(w, http.StatusMethodNotAllowed, "method not allowed")
	}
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
