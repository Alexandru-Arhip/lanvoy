package proxmox

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// The features of a guest's disks Proxmox VE checks before acting on them.
const (
	// FeatureSnapshot: every disk's storage takes snapshots.
	FeatureSnapshot = "snapshot"
	// FeatureCopy: every disk can be copied whole, as a full clone does.
	FeatureCopy = "copy"
)

// HasFeature reports whether a guest's disks allow a feature, as Proxmox VE
// checks it from their storage and format.
func (c *Client) HasFeature(ctx context.Context, node, kind string, id int, feature string) (bool, error) {
	var answer struct {
		HasFeature json.RawMessage `json:"hasFeature"`
	}
	if err := c.get(ctx, guestPath(node, kind, id)+"/feature?feature="+url.QueryEscape(feature), &answer); err != nil {
		return false, err
	}
	switch strings.TrimSpace(string(answer.HasFeature)) {
	case "1", "true":
		return true, nil
	}
	return false, nil
}

// Clone copies a guest whole, as newID called name, onto storage on the
// same member, and waits until the copy exists, stopped: as it is, or as a
// snapshot of it holds it, unless snapshot is empty. Proxmox VE gives the
// copy cards of new MAC addresses, and a virtual machine a new system UUID;
// it copies a running virtual machine through its guest agent, which
// freezes the filesystems while the copy completes, and a running container
// only from a snapshot.
func (c *Client) Clone(ctx context.Context, node, kind string, id, newID int, name, storage, snapshot string) error {
	form := url.Values{"newid": {strconv.Itoa(newID)}, "full": {"1"}, "storage": {storage}}
	if snapshot != "" {
		form.Set("snapname", snapshot)
	}
	if kind == Container {
		form.Set("hostname", name)
	} else {
		form.Set("name", name)
	}
	return c.send(ctx, http.MethodPost, guestPath(node, kind, id)+"/clone", form, nil)
}

// Snapshot takes a snapshot of a guest's disks, called name, and waits
// until it is taken. A virtual machine's memory stays out of it; its guest
// agent freezes its filesystems while it is taken.
func (c *Client) Snapshot(ctx context.Context, node, kind string, id int, name, description string) error {
	form := url.Values{"snapname": {name}}
	if description != "" {
		form.Set("description", description)
	}
	if kind == VirtualMachine {
		form.Set("vmstate", "0")
	}
	return c.send(ctx, http.MethodPost, guestPath(node, kind, id)+"/snapshot", form, nil)
}

// Rollback returns a guest's disks to a snapshot, and waits until they are.
// Proxmox VE stops a running guest first, and leaves it stopped.
func (c *Client) Rollback(ctx context.Context, node, kind string, id int, name string) error {
	return c.send(ctx, http.MethodPost, guestPath(node, kind, id)+"/snapshot/"+url.PathEscape(name)+"/rollback", url.Values{}, nil)
}

// DeleteSnapshot deletes a guest's snapshot, and waits until it is gone.
func (c *Client) DeleteSnapshot(ctx context.Context, node, kind string, id int, name string) error {
	return c.send(ctx, http.MethodDelete, guestPath(node, kind, id)+"/snapshot/"+url.PathEscape(name), url.Values{}, nil)
}

// MigrationCheck is what Proxmox VE says of moving a virtual machine: the
// members it refuses, each with why, and the devices of its member's own
// it uses, which keep it there.
type MigrationCheck struct {
	Refused map[string]string
	Local   []string
}

// CheckMigration asks Proxmox VE where a virtual machine can move. Proxmox
// VE lists every other member among those it refuses, each with what it
// misses there, which is nothing for a member it takes.
func (c *Client) CheckMigration(ctx context.Context, node string, id int) (MigrationCheck, error) {
	var answer struct {
		NotAllowed     map[string]map[string]json.RawMessage `json:"not_allowed_nodes"`
		LocalResources []string                              `json:"local_resources"`
		Mapped         []string                              `json:"mapped-resources"`
	}
	if err := c.get(ctx, guestPath(node, VirtualMachine, id)+"/migrate", &answer); err != nil {
		return MigrationCheck{}, err
	}
	check := MigrationCheck{Refused: map[string]string{}, Local: answer.LocalResources}
	for member, reasons := range answer.NotAllowed {
		var why []string
		for _, key := range slices.Sorted(mapKeys(reasons)) {
			var names []string
			if json.Unmarshal(reasons[key], &names) != nil {
				switch text := strings.Trim(string(reasons[key]), `"`); text {
				case "", "null", "0", "{}", "[]":
				default:
					names = []string{text}
				}
			}
			if len(names) == 0 {
				continue
			}
			if key == "unavailable_storages" {
				why = append(why, "it lacks the storage "+strings.Join(names, ", "))
				continue
			}
			why = append(why, fmt.Sprintf("Proxmox VE refuses it: %s %s", strings.ReplaceAll(key, "_", " "), strings.Join(names, ", ")))
		}
		if len(why) > 0 {
			check.Refused[member] = strings.Join(why, "; ")
		}
	}
	return check, nil
}

// Migrate moves a guest to the member target, and waits until it has
// moved: a running virtual machine while it runs, with its disks on the
// member's own storage copied across; anything else while it is stopped.
// A move that fails leaves a running virtual machine running where it was.
func (c *Client) Migrate(ctx context.Context, node, kind string, id int, target string, running bool) error {
	form := url.Values{"target": {target}}
	if kind == VirtualMachine {
		form.Set("with-local-disks", "1")
		if running {
			form.Set("online", "1")
		}
	}
	return c.send(ctx, http.MethodPost, guestPath(node, kind, id)+"/migrate", form, nil)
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
