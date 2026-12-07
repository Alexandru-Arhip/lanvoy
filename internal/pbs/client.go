// Package pbs speaks the Proxmox Backup Server API, as much as
// design/features/storage-and-backups.md needs to attach a backup server to
// a cluster and read its datastores. It keeps nothing itself;
// internal/machines records what it reads.
//
// A backup server shows a certificate it signed itself, so a client trusts
// the one certificate whose SHA-256 fingerprint Lanvoy recorded when it
// connected the server, and nothing else. Lanvoy signs in with an API token.
package pbs

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// Port is where a backup server serves its API.
	Port = 8007

	// RequestTimeout bounds one request.
	RequestTimeout = 20 * time.Second

	// TaskPoll is how often a client asks whether a task has ended.
	TaskPoll = time.Second

	// maxBody bounds what one answer may hold.
	maxBody = 16 << 20

	// root is where the API starts.
	root = "/api2/json"
)

// ErrUnauthorized means the backup server refuses the token.
var ErrUnauthorized = errors.New("the backup server refuses Lanvoy's API token")

// CertificateError means the backup server shows another certificate than
// the one Lanvoy trusts.
type CertificateError struct {
	Shown string // The fingerprint of the certificate it shows.
}

func (e *CertificateError) Error() string {
	return "the backup server shows another certificate than the one Lanvoy trusts, SHA-256 " + e.Shown
}

// Error is a request the backup server refused, with the reason it gave.
type Error struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *Error) Error() string {
	text := fmt.Sprintf("%s %s: %d", e.Method, e.Path, e.Status)
	if e.Message != "" {
		text += " " + e.Message
	}
	return text
}

// NotFound reports whether err is the backup server answering that what was
// asked for does not exist.
func NotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && (e.Status == http.StatusNotFound ||
		(e.Status == http.StatusBadRequest && strings.Contains(e.Message, "does not exist")))
}

// Fingerprint returns the SHA-256 fingerprint of a DER certificate, as
// Proxmox writes it: pairs of small hexadecimal digits joined by colons.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02x", b)
	}
	return strings.Join(parts, ":")
}

// NormalFingerprint writes a fingerprint as Proxmox does, whatever case it
// was given in; empty for text that is no SHA-256 fingerprint.
func NormalFingerprint(text string) string {
	text = strings.ToLower(strings.TrimSpace(text))
	parts := strings.Split(text, ":")
	if len(parts) != sha256.Size {
		return ""
	}
	for _, p := range parts {
		if len(p) != 2 || strings.Trim(p, "0123456789abcdef") != "" {
			return ""
		}
	}
	return text
}

// Client reaches one backup server with one token.
type Client struct {
	address   string
	token     string
	http      *http.Client
	transport *http.Transport
	poll      time.Duration
}

// New returns a client for the backup server at address, a host name or IP
// address with an optional port, Port when none is given. It signs in with
// the token tokenID, such as lanvoy@pam!lanvoy, and its secret, and trusts
// only the certificate whose SHA-256 fingerprint is given.
func New(address, tokenID, secret, fingerprint string) (*Client, error) {
	want := NormalFingerprint(fingerprint)
	if want == "" {
		return nil, fmt.Errorf("%q is no SHA-256 fingerprint", fingerprint)
	}
	if _, _, err := net.SplitHostPort(address); err != nil {
		address = net.JoinHostPort(address, strconv.Itoa(Port))
	}
	c := &Client{address: address, token: "PBSAPIToken=" + tokenID + ":" + secret, poll: TaskPoll}
	c.transport = &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			// The certificate is checked below against the fingerprint
			// Lanvoy trusts, as Proxmox VE checks a backup server's.
			InsecureSkipVerify: true, //nolint:gosec // Verified against the trusted fingerprint in VerifyConnection.
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return errors.New("the backup server shows no certificate")
				}
				if shown := Fingerprint(cs.PeerCertificates[0].Raw); shown != want {
					return &CertificateError{Shown: shown}
				}
				return nil
			},
		},
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     30 * time.Second,
	}
	c.http = &http.Client{Transport: c.transport}
	return c, nil
}

// SetTaskPoll changes how often the client asks whether a task has ended;
// tests shorten it.
func (c *Client) SetTaskPoll(d time.Duration) { c.poll = d }

// Close lets go of the client's open connections.
func (c *Client) Close() {
	c.transport.CloseIdleConnections()
}

// do sends one request, with form as its body unless it is a read, and
// reads the answer's data into out unless out is nil. It returns the data
// as it came.
func (c *Client) do(ctx context.Context, method, path string, form url.Values, out any) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	target := "https://" + c.address + root + path
	var body io.Reader
	if method == http.MethodGet && len(form) > 0 {
		target += "?" + form.Encode()
	} else if method != http.MethodGet {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		var cert *CertificateError
		if errors.As(err, &cert) {
			return nil, cert
		}
		return nil, fmt.Errorf("reach %s: %w", c.address, err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("read the answer of %s: %w", c.address, err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, ErrUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{Method: method, Path: path, Status: resp.StatusCode, Message: reason(resp, answer)}
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(answer, &envelope); err != nil {
		return nil, fmt.Errorf("read the answer to %s %s: %w", method, path, err)
	}
	if out != nil {
		if err := json.Unmarshal(envelope.Data, out); err != nil {
			return nil, fmt.Errorf("read the answer to %s %s: %w", method, path, err)
		}
	}
	return envelope.Data, nil
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	_, err := c.do(ctx, http.MethodGet, path, nil, out)
	return err
}

// The roles the server gives, as it names them.
const (
	// AdminRole may do anything, as Lanvoy's own account does.
	AdminRole = "Admin"
	// BackupRole may create backups and restore those it owns, and
	// nothing else: no pruning, no deleting.
	BackupRole = "DatastoreBackup"
)

// send sends a request that changes something; an answer naming a task
// waits until the task ends.
func (c *Client) send(ctx context.Context, method, path string, form url.Values, out any) error {
	data, err := c.do(ctx, method, path, form, out)
	if err != nil {
		return err
	}
	var upid string
	if json.Unmarshal(data, &upid) == nil && strings.HasPrefix(upid, "UPID:") {
		return c.wait(ctx, upid)
	}
	return nil
}

// reason is what a refusal says: the message in its body, or else the one
// the backup server puts in the status line.
func reason(resp *http.Response, body []byte) string {
	var e struct {
		Message string            `json:"message"`
		Errors  map[string]string `json:"errors"`
	}
	if json.Unmarshal(body, &e) == nil {
		text := strings.TrimSpace(e.Message)
		for field, why := range e.Errors {
			text = strings.TrimSpace(text + " " + field + ": " + strings.TrimSpace(why))
		}
		if text != "" {
			return text
		}
	}
	_, text, _ := strings.Cut(resp.Status, " ")
	return strings.TrimSpace(text)
}

// TaskError is a task that ended in failure.
type TaskError struct {
	UPID   string
	Status string
}

func (e *TaskError) Error() string {
	return fmt.Sprintf("the backup server's task %s ended with %s", e.UPID, e.Status)
}

// wait waits until the task upid ends, and fails unless it ended well.
func (c *Client) wait(ctx context.Context, upid string) error {
	for {
		var st struct {
			Status     string `json:"status"`
			ExitStatus string `json:"exitstatus"`
		}
		if err := c.get(ctx, "/nodes/localhost/tasks/"+url.PathEscape(upid)+"/status", &st); err != nil {
			return err
		}
		if st.Status == "stopped" {
			if st.ExitStatus != "OK" {
				return &TaskError{UPID: upid, Status: st.ExitStatus}
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(c.poll):
		}
	}
}

// Version is the Proxmox Backup Server version the server runs.
type Version struct {
	Version string `json:"version"`
	Release string `json:"release"`
}

// Version reads the server's version, which also proves the token works.
func (c *Client) Version(ctx context.Context) (Version, error) {
	var v Version
	err := c.get(ctx, "/version", &v)
	return v, err
}

// Datastore is one datastore as the server's configuration defines it.
type Datastore struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	GCSchedule string `json:"gc-schedule,omitempty"`
	Comment    string `json:"comment,omitempty"`
}

// Datastores reads the server's datastores.
func (c *Client) Datastores(ctx context.Context) ([]Datastore, error) {
	var out []Datastore
	err := c.get(ctx, "/config/datastore", &out)
	return out, err
}

// CreateDatastore creates a datastore at path, an empty folder, with
// garbage collection on gcSchedule, and waits until it exists.
func (c *Client) CreateDatastore(ctx context.Context, name, path, gcSchedule, comment string) error {
	form := url.Values{"name": {name}, "path": {path}, "gc-schedule": {gcSchedule}}
	if comment != "" {
		form.Set("comment", comment)
	}
	return c.send(ctx, http.MethodPost, "/config/datastore", form, nil)
}

// Visible lists the datastores the client's token may see or back up to,
// as a Proxmox VE member's scan lists them. The server applies a new
// permission from its cache, a few seconds after it is given.
func (c *Client) Visible(ctx context.Context) ([]string, error) {
	var entries []struct {
		Store string `json:"store"`
	}
	if err := c.get(ctx, "/admin/datastore", &entries); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Store)
	}
	return out, nil
}

// Usage is the space of one datastore: its size, what is used and what is
// left; Error says why it could not be read, when it could not.
type Usage struct {
	Store     string `json:"store"`
	Total     int64  `json:"total"`
	Used      int64  `json:"used"`
	Available int64  `json:"avail"`
	Error     string `json:"error,omitempty"`
}

// Usage reads the space of every datastore.
func (c *Client) Usage(ctx context.Context) ([]Usage, error) {
	var out []Usage
	err := c.get(ctx, "/status/datastore-usage", &out)
	return out, err
}

// VerifyJob is a job that rereads a datastore's backups on a schedule:
// those not verified yet, and those whose last verification is older than
// OutdatedAfter days, unless IgnoreVerified is false, which rereads all.
type VerifyJob struct {
	ID             string `json:"id"`
	Store          string `json:"store"`
	Schedule       string `json:"schedule,omitempty"`
	IgnoreVerified *bool  `json:"ignore-verified,omitempty"`
	OutdatedAfter  *int   `json:"outdated-after,omitempty"`
	Comment        string `json:"comment,omitempty"`
}

// VerifyJobs reads the server's verification jobs.
func (c *Client) VerifyJobs(ctx context.Context) ([]VerifyJob, error) {
	var out []VerifyJob
	err := c.get(ctx, "/config/verify", &out)
	return out, err
}

// CreateVerifyJob creates a verification job.
func (c *Client) CreateVerifyJob(ctx context.Context, j VerifyJob) error {
	form := url.Values{"id": {j.ID}, "store": {j.Store}, "schedule": {j.Schedule}}
	if j.IgnoreVerified != nil {
		form.Set("ignore-verified", strconv.FormatBool(*j.IgnoreVerified))
	}
	if j.OutdatedAfter != nil {
		form.Set("outdated-after", strconv.Itoa(*j.OutdatedAfter))
	}
	if j.Comment != "" {
		form.Set("comment", j.Comment)
	}
	return c.send(ctx, http.MethodPost, "/config/verify", form, nil)
}

// RunVerifyJob starts a verification job at once, and waits until it ends.
func (c *Client) RunVerifyJob(ctx context.Context, id string) error {
	return c.send(ctx, http.MethodPost, "/admin/verify/"+url.PathEscape(id)+"/run", url.Values{}, nil)
}

// PruneJob is a job that prunes a datastore's backups on a schedule,
// keeping, for each guest, the last backup of each of so many days, weeks
// and months.
type PruneJob struct {
	ID          string `json:"id"`
	Store       string `json:"store"`
	Schedule    string `json:"schedule"`
	KeepDaily   int    `json:"keep-daily,omitempty"`
	KeepWeekly  int    `json:"keep-weekly,omitempty"`
	KeepMonthly int    `json:"keep-monthly,omitempty"`
	Comment     string `json:"comment,omitempty"`
}

// PruneJobs reads the server's prune jobs.
func (c *Client) PruneJobs(ctx context.Context) ([]PruneJob, error) {
	var out []PruneJob
	err := c.get(ctx, "/config/prune", &out)
	return out, err
}

// pruneForm is what a prune job is created or changed with; a count of
// zero is left out, or deleted when changing.
func pruneForm(j PruneJob, changing bool) url.Values {
	form := url.Values{"schedule": {j.Schedule}}
	if j.Comment != "" {
		form.Set("comment", j.Comment)
	}
	var deleted []string
	for _, keep := range []struct {
		name string
		n    int
	}{{"keep-daily", j.KeepDaily}, {"keep-weekly", j.KeepWeekly}, {"keep-monthly", j.KeepMonthly}} {
		if keep.n > 0 {
			form.Set(keep.name, strconv.Itoa(keep.n))
		} else {
			deleted = append(deleted, keep.name)
		}
	}
	if changing {
		for _, d := range deleted {
			form.Add("delete", d)
		}
	}
	return form
}

// CreatePruneJob creates a prune job.
func (c *Client) CreatePruneJob(ctx context.Context, j PruneJob) error {
	form := pruneForm(j, false)
	form.Set("id", j.ID)
	form.Set("store", j.Store)
	return c.send(ctx, http.MethodPost, "/config/prune", form, nil)
}

// UpdatePruneJob changes a prune job's schedule and what it keeps.
func (c *Client) UpdatePruneJob(ctx context.Context, j PruneJob) error {
	return c.send(ctx, http.MethodPut, "/config/prune/"+url.PathEscape(j.ID), pruneForm(j, true), nil)
}

// The kinds of backup a datastore holds, as the server names them.
const (
	VirtualMachineBackup = "vm"
	ContainerBackup      = "ct"
)

// Verification is the result of a backup's last verification: ok or
// failed, by the task that verified it, at the time that task started.
type Verification struct {
	State string
	UPID  string
	At    time.Time
}

// Snapshot is one backup a datastore holds: of a guest, by its kind, vm or
// ct, and ID, taken at a time, with its notes and size. Encrypted says
// whether its data is encrypted, with the key of Fingerprint; Verification
// is nil until it is verified.
type Snapshot struct {
	Kind         string
	ID           string
	Taken        time.Time
	Notes        string
	Size         int64
	Encrypted    bool
	Fingerprint  string
	Owner        string
	Verification *Verification
}

// Snapshots reads the backups a datastore holds.
func (c *Client) Snapshots(ctx context.Context, store string) ([]Snapshot, error) {
	var entries []struct {
		Type        string `json:"backup-type"`
		ID          string `json:"backup-id"`
		Time        int64  `json:"backup-time"`
		Comment     string `json:"comment"`
		Size        int64  `json:"size"`
		Fingerprint string `json:"fingerprint"`
		Owner       string `json:"owner"`
		Files       []struct {
			Filename  string `json:"filename"`
			CryptMode string `json:"crypt-mode"`
		} `json:"files"`
		Verification *struct {
			State string `json:"state"`
			UPID  string `json:"upid"`
		} `json:"verification"`
	}
	if err := c.get(ctx, "/admin/datastore/"+url.PathEscape(store)+"/snapshots", &entries); err != nil {
		return nil, err
	}
	out := make([]Snapshot, 0, len(entries))
	for _, e := range entries {
		s := Snapshot{Kind: e.Type, ID: e.ID, Taken: time.Unix(e.Time, 0), Notes: e.Comment, Size: e.Size, Fingerprint: e.Fingerprint, Owner: e.Owner}
		// Its data is encrypted when every archive is; the index is signed
		// only, and the client's log not at all.
		data := 0
		s.Encrypted = true
		for _, f := range e.Files {
			if strings.HasSuffix(f.Filename, ".didx") || strings.HasSuffix(f.Filename, ".fidx") || (strings.HasSuffix(f.Filename, ".blob") &&
				f.Filename != "index.json.blob" && f.Filename != "client.log.blob") {
				data++
				if f.CryptMode != "encrypt" {
					s.Encrypted = false
				}
			}
		}
		if data == 0 {
			s.Encrypted = false
		}
		if v := e.Verification; v != nil {
			s.Verification = &Verification{State: v.State, UPID: v.UPID, At: upidStart(v.UPID)}
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Snapshot) int {
		if a.Kind != b.Kind || a.ID != b.ID {
			return strings.Compare(a.Kind+"/"+a.ID, b.Kind+"/"+b.ID)
		}
		return a.Taken.Compare(b.Taken)
	})
	return out, nil
}

// upidStart reads when a task started from its UPID, where the server
// writes it in hexadecimal: UPID:node:pid:pstart:task:start:...; zero when
// it cannot.
func upidStart(upid string) time.Time {
	fields := strings.Split(upid, ":")
	if len(fields) < 6 {
		return time.Time{}
	}
	n, err := strconv.ParseInt(fields[5], 16, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

// Users reads the IDs of the server's users.
func (c *Client) Users(ctx context.Context) ([]string, error) {
	var entries []struct {
		UserID string `json:"userid"`
	}
	if err := c.get(ctx, "/access/users", &entries); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.UserID)
	}
	return out, nil
}

// CreateUser creates a user of the server's own realm, enabled, with no
// password: it signs in only through its API tokens.
func (c *Client) CreateUser(ctx context.Context, userID, comment string) error {
	return c.send(ctx, http.MethodPost, "/access/users", url.Values{"userid": {userID}, "comment": {comment}, "enable": {"true"}}, nil)
}

// Tokens reads the names of a user's API tokens.
func (c *Client) Tokens(ctx context.Context, userID string) ([]string, error) {
	var entries []struct {
		TokenName string `json:"token-name"`
	}
	if err := c.get(ctx, "/access/users/"+url.PathEscape(userID)+"/token", &entries); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.TokenName)
	}
	return out, nil
}

// GenerateToken creates a user's API token, replacing one of the same name,
// and returns its ID and secret, which the server shows only now.
func (c *Client) GenerateToken(ctx context.Context, userID, name, comment string) (id, secret string, err error) {
	tokens, err := c.Tokens(ctx, userID)
	if err != nil {
		return "", "", err
	}
	path := "/access/users/" + url.PathEscape(userID) + "/token/" + url.PathEscape(name)
	for _, t := range tokens {
		if t == name {
			if err := c.send(ctx, http.MethodDelete, path, url.Values{}, nil); err != nil {
				return "", "", err
			}
		}
	}
	var token struct {
		ID    string `json:"tokenid"`
		Value string `json:"value"`
	}
	if err := c.send(ctx, http.MethodPost, path, url.Values{"comment": {comment}, "enable": {"true"}}, &token); err != nil {
		return "", "", err
	}
	if token.Value == "" {
		return "", "", fmt.Errorf("the backup server gave no secret for the token %s", name)
	}
	return token.ID, token.Value, nil
}

// DeleteToken removes a user's API token, and with it its permissions;
// a token already gone is no error.
func (c *Client) DeleteToken(ctx context.Context, userID, name string) error {
	tokens, err := c.Tokens(ctx, userID)
	if err != nil || !slices.Contains(tokens, name) {
		return err
	}
	return c.send(ctx, http.MethodDelete, "/access/users/"+url.PathEscape(userID)+"/token/"+url.PathEscape(name), url.Values{}, nil)
}

// ACL is one entry of the server's permissions: who, a user or an API
// token, has which role on a path.
type ACL struct {
	Path      string `json:"path"`
	AuthID    string `json:"ugid"`
	Role      string `json:"roleid"`
	Propagate bool   `json:"propagate"`
}

// ACLs reads the permissions given on path.
func (c *Client) ACLs(ctx context.Context, path string) ([]ACL, error) {
	var entries []struct {
		Path      string `json:"path"`
		UGID      string `json:"ugid"`
		Role      string `json:"roleid"`
		Propagate any    `json:"propagate"`
	}
	if _, err := c.do(ctx, http.MethodGet, "/access/acl", url.Values{"path": {path}, "exact": {"true"}}, &entries); err != nil {
		return nil, err
	}
	out := make([]ACL, 0, len(entries))
	for _, e := range entries {
		out = append(out, ACL{Path: e.Path, AuthID: e.UGID, Role: e.Role, Propagate: truth(e.Propagate)})
	}
	return out, nil
}

// truth reads a boolean as the server writes one: true, 1 or "1".
func truth(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case float64:
		return b != 0
	case string:
		return b == "1" || b == "true"
	}
	return false
}

// Grant gives authID, a user or an API token, role on path.
func (c *Client) Grant(ctx context.Context, path, role, authID string) error {
	return c.send(ctx, http.MethodPut, "/access/acl", url.Values{"path": {path}, "role": {role}, "auth-id": {authID}, "propagate": {"true"}}, nil)
}
