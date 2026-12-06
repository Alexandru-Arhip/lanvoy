package proxmox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The power actions of a guest, as the API names them.
const (
	Start    = "start"
	Shutdown = "shutdown"
	Reboot   = "reboot"
	Stop     = "stop"
)

// TaskPoll is how often a client asks whether a task has ended.
const TaskPoll = time.Second

// taskLog is how many of a failed task's last lines its error holds.
const taskLog = 20

// SetTaskPoll changes how often the client asks whether a task has ended;
// tests shorten it.
func (c *Client) SetTaskPoll(d time.Duration) { c.poll = d }

// unreached reports whether err means the request never reached the member:
// the connection could not be made, so no other member has done it either.
func unreached(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// send sends a request that changes something, to the member that answered
// last, or else the next one that can be reached. A member that took the
// request and then failed is not passed over, since the change may stand.
// An answer naming a task waits until the task ends.
func (c *Client) send(ctx context.Context, method, path string, form url.Values, out any) error {
	body := func() (io.Reader, string) {
		return strings.NewReader(form.Encode()), "application/x-www-form-urlencoded"
	}
	return c.sendBody(ctx, method, path, body, out)
}

func (c *Client) sendBody(ctx context.Context, method, path string, body func() (io.Reader, string), out any) error {
	c.mu.Lock()
	first := c.last
	c.mu.Unlock()
	var errs []error
	for i := range c.addresses {
		n := (first + i) % len(c.addresses)
		data, err := c.sendTo(ctx, c.addresses[n], method, path, body)
		if err != nil && unreached(err) && ctx.Err() == nil {
			errs = append(errs, err)
			continue
		}
		c.mu.Lock()
		c.last = n
		c.mu.Unlock()
		if err != nil {
			return err
		}
		var upid string
		if json.Unmarshal(data, &upid) == nil && strings.HasPrefix(upid, "UPID:") {
			if err := c.wait(ctx, upid); err != nil {
				return err
			}
		}
		if out != nil {
			if err := json.Unmarshal(data, out); err != nil {
				return fmt.Errorf("read the answer to %s %s: %w", method, path, err)
			}
		}
		return nil
	}
	return errors.Join(errs...)
}

func (c *Client) sendTo(ctx context.Context, address, method, path string, body func() (io.Reader, string)) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	content, contentType := body()
	req, err := http.NewRequestWithContext(ctx, method, "https://"+address+root+path, content)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", c.token)
	req.Header.Set("Content-Type", contentType)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("reach %s: %w", address, err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("read the answer of %s: %w", address, err)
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
		return nil, fmt.Errorf("read the answer to %s %s from %s: %w", method, path, address, err)
	}
	return envelope.Data, nil
}

// TaskError is a task that ended in failure, with its last lines.
type TaskError struct {
	UPID   string
	Status string
	Log    []string
}

func (e *TaskError) Error() string {
	text := "the task " + e.UPID + " failed: " + e.Status
	if len(e.Log) > 0 {
		text += "; its log ends with:\n" + strings.Join(e.Log, "\n")
	}
	return text
}

// wait waits until the task upid ends, and fails with its last lines when
// it did not end well. A task that ends with warnings ended well.
func (c *Client) wait(ctx context.Context, upid string) error {
	fields := strings.Split(upid, ":")
	if len(fields) < 2 {
		return fmt.Errorf("%q names no task", upid)
	}
	base := "/nodes/" + url.PathEscape(fields[1]) + "/tasks/" + url.PathEscape(upid)
	poll := c.poll
	if poll <= 0 {
		poll = TaskPoll
	}
	for {
		var status struct {
			Status     string `json:"status"`
			ExitStatus string `json:"exitstatus"`
		}
		if err := c.get(ctx, base+"/status", &status); err != nil {
			return fmt.Errorf("follow the task %s: %w", upid, err)
		}
		if status.Status == "stopped" {
			if status.ExitStatus == "OK" || strings.HasPrefix(status.ExitStatus, "WARNINGS") {
				return nil
			}
			e := &TaskError{UPID: upid, Status: status.ExitStatus}
			var lines []struct {
				N int    `json:"n"`
				T string `json:"t"`
			}
			if c.get(ctx, base+"/log?limit=500", &lines) == nil {
				for _, l := range lines {
					e.Log = append(e.Log, l.T)
				}
				if len(e.Log) > taskLog {
					e.Log = e.Log[len(e.Log)-taskLog:]
				}
			}
			return e
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the task %s had not ended: %w", upid, ctx.Err())
		case <-time.After(poll):
		}
	}
}

// WaitTask waits until the task upid ends, as the calls that start tasks
// do: for a task started on a member outside the API, through pvesh.
func (c *Client) WaitTask(ctx context.Context, upid string) error {
	return c.wait(ctx, upid)
}

// NextID returns the lowest guest ID the cluster has not given.
func (c *Client) NextID(ctx context.Context) (int, error) {
	var id json.RawMessage
	if err := c.get(ctx, "/cluster/nextid", &id); err != nil {
		return 0, err
	}
	var text string
	if json.Unmarshal(id, &text) != nil {
		text = string(id)
	}
	return strconv.Atoi(strings.TrimSpace(text))
}

// Volume is one file a storage holds: its volume ID, as in
// local:import/debian.qcow2, and its size.
type Volume struct {
	ID   string
	Size int64
}

// Volumes lists what a storage holds on a member, of one kind of content.
func (c *Client) Volumes(ctx context.Context, node, storage, content string) ([]Volume, error) {
	var entries []struct {
		VolID string `json:"volid"`
		Size  int64  `json:"size"`
	}
	path := "/nodes/" + url.PathEscape(node) + "/storage/" + url.PathEscape(storage) + "/content?content=" + url.QueryEscape(content)
	if err := c.get(ctx, path, &entries); err != nil {
		return nil, err
	}
	volumes := make([]Volume, len(entries))
	for i, e := range entries {
		volumes[i] = Volume{ID: e.VolID, Size: e.Size}
	}
	return volumes, nil
}

// StorageContent returns the kinds of content the cluster's storage
// configuration lets a storage hold.
func (c *Client) StorageContent(ctx context.Context, storage string) ([]string, error) {
	var cfg struct {
		Content string `json:"content"`
	}
	if err := c.get(ctx, "/storage/"+url.PathEscape(storage), &cfg); err != nil {
		return nil, err
	}
	if cfg.Content == "" {
		return nil, nil
	}
	return strings.Split(cfg.Content, ","), nil
}

// SetStorageContent sets the kinds of content a storage holds, for every
// member.
func (c *Client) SetStorageContent(ctx context.Context, storage string, content []string) error {
	return c.send(ctx, http.MethodPut, "/storage/"+url.PathEscape(storage), url.Values{"content": {strings.Join(content, ",")}}, nil)
}

// Download is a file a member downloads into its storage: from URL, as
// Filename, of a kind of content, checked against Checksum, a hash of
// Algorithm as Proxmox VE names it. Certificates go unchecked unless
// VerifyCertificates: the checksum is what guards the file.
type Download struct {
	URL                string
	Content            string
	Filename           string
	Algorithm          string
	Checksum           string
	VerifyCertificates bool
}

// DownloadURL has a member download a file into a storage, and waits until
// it has, checked.
func (c *Client) DownloadURL(ctx context.Context, node, storage string, d Download) error {
	form := url.Values{
		"url": {d.URL}, "content": {d.Content}, "filename": {d.Filename},
		"checksum": {d.Checksum}, "checksum-algorithm": {d.Algorithm},
		"verify-certificates": {strconv.Itoa(flag(d.VerifyCertificates))},
	}
	return c.send(ctx, http.MethodPost, "/nodes/"+url.PathEscape(node)+"/storage/"+url.PathEscape(storage)+"/download-url", form, nil)
}

// Upload puts a small file into a storage on a member, through the API, as
// a kind of content, and waits until the member keeps it.
func (c *Client) Upload(ctx context.Context, node, storage, content, filename string, data []byte) error {
	body := func() (io.Reader, string) {
		var b bytes.Buffer
		w := multipart.NewWriter(&b)
		_ = w.WriteField("content", content)
		part, _ := w.CreateFormFile("filename", filename)
		_, _ = part.Write(data)
		_ = w.Close()
		return &b, w.FormDataContentType()
	}
	return c.sendBody(ctx, http.MethodPost, "/nodes/"+url.PathEscape(node)+"/storage/"+url.PathEscape(storage)+"/upload", body, nil)
}

// DeleteVolume deletes a file a storage holds on a member.
func (c *Client) DeleteVolume(ctx context.Context, node, storage, volume string) error {
	return c.send(ctx, http.MethodDelete, "/nodes/"+url.PathEscape(node)+"/storage/"+url.PathEscape(storage)+"/content/"+url.PathEscape(volume), url.Values{}, nil)
}

// Create creates a guest of a kind on a member, with its settings, and
// waits until it exists.
func (c *Client) Create(ctx context.Context, node, kind string, settings url.Values) error {
	return c.send(ctx, http.MethodPost, "/nodes/"+url.PathEscape(node)+"/"+kind, settings, nil)
}

// SetConfig changes a guest's settings. A running virtual machine may hold
// a change as pending until it restarts.
func (c *Client) SetConfig(ctx context.Context, node, kind string, id int, settings url.Values) error {
	return c.send(ctx, http.MethodPut, guestPath(node, kind, id)+"/config", settings, nil)
}

// Pending lists the settings of a guest that wait for its restart.
func (c *Client) Pending(ctx context.Context, node, kind string, id int) ([]string, error) {
	var entries []struct {
		Key     string `json:"key"`
		Pending any    `json:"pending"`
		Delete  int    `json:"delete"`
	}
	if err := c.get(ctx, guestPath(node, kind, id)+"/pending", &entries); err != nil {
		return nil, err
	}
	var keys []string
	for _, e := range entries {
		if e.Pending != nil || e.Delete != 0 {
			keys = append(keys, e.Key)
		}
	}
	slices.Sort(keys)
	return keys, nil
}

// PendingValues returns the settings of a guest that wait for its restart,
// with the values they take then.
func (c *Client) PendingValues(ctx context.Context, node, kind string, id int) (map[string]string, error) {
	var entries []struct {
		Key     string `json:"key"`
		Pending any    `json:"pending"`
	}
	if err := c.get(ctx, guestPath(node, kind, id)+"/pending", &entries); err != nil {
		return nil, err
	}
	values := map[string]string{}
	for _, e := range entries {
		switch v := e.Pending.(type) {
		case nil:
		case string:
			values[e.Key] = v
		case float64:
			values[e.Key] = strconv.FormatFloat(v, 'f', -1, 64)
		default:
			values[e.Key] = fmt.Sprint(v)
		}
	}
	return values, nil
}

// Resize grows a guest's disk to size, as Proxmox VE writes sizes, such as
// 8G.
func (c *Client) Resize(ctx context.Context, node, kind string, id int, disk, size string) error {
	return c.send(ctx, http.MethodPut, guestPath(node, kind, id)+"/resize", url.Values{"disk": {disk}, "size": {size}}, nil)
}

// Power starts, shuts down, restarts or stops a guest, and waits until its
// task ends.
func (c *Client) Power(ctx context.Context, node, kind string, id int, action string, settings url.Values) error {
	if settings == nil {
		settings = url.Values{}
	}
	return c.send(ctx, http.MethodPost, guestPath(node, kind, id)+"/status/"+action, settings, nil)
}

// Destroy deletes a stopped guest with its disks, those its configuration
// no longer names among them, and its place in backup jobs and replication.
func (c *Client) Destroy(ctx context.Context, node, kind string, id int) error {
	path := guestPath(node, kind, id) + "?purge=1&destroy-unreferenced-disks=1"
	return c.send(ctx, http.MethodDelete, path, url.Values{}, nil)
}

// NodeGuests lists the guests of a kind a member holds, as it holds them
// now: the cluster's own list lags by up to ten seconds, so a guest just
// created or deleted shows here first.
func (c *Client) NodeGuests(ctx context.Context, node, kind string) ([]GuestResources, error) {
	var entries []struct {
		VMID   int    `json:"vmid"`
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	if err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/"+kind, &entries); err != nil {
		return nil, err
	}
	guests := make([]GuestResources, len(entries))
	for i, e := range entries {
		guests[i] = GuestResources{ID: e.VMID, Kind: kind, Name: e.Name, Node: node, State: e.Status}
	}
	return guests, nil
}

// Bridges lists a member's bridges, Linux and Open vSwitch ones.
func (c *Client) Bridges(ctx context.Context, node string) ([]string, error) {
	var entries []struct {
		Iface string `json:"iface"`
	}
	if err := c.get(ctx, "/nodes/"+url.PathEscape(node)+"/network?type=any_bridge", &entries); err != nil {
		return nil, err
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Iface
	}
	slices.Sort(names)
	return names, nil
}

func flag(b bool) int {
	if b {
		return 1
	}
	return 0
}
