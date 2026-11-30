package redfish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// InsertTimeout bounds inserting an image: some interfaces fetch the whole
// image before they answer.
const InsertTimeout = 10 * time.Minute

// ErrNoVirtualMedia means the interface offers no CD as virtual media, which
// some vendors sell as a license.
var ErrNoVirtualMedia = errors.New("the management interface offers no CD as virtual media")

type virtualMedia struct {
	ID         string   `json:"@odata.id"`
	MediaTypes []string `json:"MediaTypes"`
	Image      string   `json:"Image"`
	Inserted   bool     `json:"Inserted"`
	Actions    struct {
		Insert struct {
			Target string `json:"target"`
		} `json:"#VirtualMedia.InsertMedia"`
		Eject struct {
			Target string `json:"target"`
		} `json:"#VirtualMedia.EjectMedia"`
	} `json:"Actions"`
}

// cd finds the system's virtual CD: interfaces list virtual media under the
// system, or under its manager.
func (c *Client) cd(ctx context.Context, systemPath string) (virtualMedia, error) {
	var s system
	if err := c.get(ctx, systemPath, &s); err != nil {
		return virtualMedia{}, err
	}
	collection := s.VirtualMedia
	for _, m := range s.Links.ManagedBy {
		if collection != nil {
			break
		}
		var manager struct {
			VirtualMedia *link `json:"VirtualMedia"`
		}
		if err := c.get(ctx, m.ID, &manager); err != nil {
			return virtualMedia{}, err
		}
		collection = manager.VirtualMedia
	}
	media, err := members[virtualMedia](ctx, c, collection)
	if err != nil {
		return virtualMedia{}, err
	}
	for _, m := range media {
		if slices.Contains(m.MediaTypes, "CD") || slices.Contains(m.MediaTypes, "DVD") {
			return m, nil
		}
	}
	return virtualMedia{}, ErrNoVirtualMedia
}

// VirtualMedia reports whether the interface offers a CD as virtual media.
func (c *Client) VirtualMedia(ctx context.Context, systemPath string) (bool, error) {
	_, err := c.cd(ctx, systemPath)
	if errors.Is(err, ErrNoVirtualMedia) {
		return false, nil
	}
	return err == nil, err
}

// InsertedCD returns the address of the image in the virtual CD, or nothing
// when it holds none.
func (c *Client) InsertedCD(ctx context.Context, systemPath string) (string, error) {
	cd, err := c.cd(ctx, systemPath)
	if err != nil || !cd.Inserted {
		return "", err
	}
	return cd.Image, nil
}

// InsertCD puts the image at address in the virtual CD, write-protected, in
// place of any image it holds.
func (c *Client) InsertCD(ctx context.Context, systemPath, address string) error {
	cd, err := c.cd(ctx, systemPath)
	if err != nil {
		return err
	}
	if cd.Inserted {
		if err := c.eject(ctx, cd); err != nil {
			return err
		}
	}
	fields := map[string]any{"Image": address, "Inserted": true, "WriteProtected": true}
	if cd.Actions.Insert.Target != "" {
		if strings.HasPrefix(address, "https://") {
			fields["TransferProtocolType"] = "HTTPS"
		}
		_, _, err = c.do(ctx, http.MethodPost, cd.Actions.Insert.Target, fields, true, InsertTimeout)
	} else {
		// Interfaces before the InsertMedia action take the image as a
		// property.
		_, _, err = c.do(ctx, http.MethodPatch, cd.ID, fields, true, InsertTimeout)
	}
	if err != nil {
		return fmt.Errorf("insert the image into the virtual CD: %w", err)
	}
	return nil
}

// EjectCD empties the virtual CD.
func (c *Client) EjectCD(ctx context.Context, systemPath string) error {
	cd, err := c.cd(ctx, systemPath)
	if err != nil {
		return err
	}
	if !cd.Inserted {
		return nil
	}
	return c.eject(ctx, cd)
}

func (c *Client) eject(ctx context.Context, cd virtualMedia) error {
	var err error
	if cd.Actions.Eject.Target != "" {
		_, err = c.send(ctx, http.MethodPost, cd.Actions.Eject.Target, map[string]any{})
	} else {
		_, err = c.send(ctx, http.MethodPatch, cd.ID, map[string]any{"Image": nil, "Inserted": false})
	}
	if err != nil {
		return fmt.Errorf("eject the virtual CD: %w", err)
	}
	return nil
}

// BootOnceFromCD has the system start from its CD the next time it starts,
// and from its usual order after.
func (c *Client) BootOnceFromCD(ctx context.Context, systemPath string) error {
	var s system
	if err := c.get(ctx, systemPath, &s); err != nil {
		return err
	}
	if allowed := s.Boot.Allowed; len(allowed) > 0 && !slices.Contains(allowed, "Cd") {
		return fmt.Errorf("the management interface cannot start the system from its CD; it offers %s", strings.Join(allowed, ", "))
	}
	_, err := c.send(ctx, http.MethodPatch, systemPath, map[string]any{
		"Boot": map[string]string{"BootSourceOverrideTarget": "Cd", "BootSourceOverrideEnabled": "Once"},
	})
	if err != nil {
		return fmt.Errorf("start the system from its CD once: %w", err)
	}
	return nil
}
