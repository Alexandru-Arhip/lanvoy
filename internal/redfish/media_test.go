package redfish_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/Alexandru-Arhip/lanvoy/internal/redfish"
	"github.com/Alexandru-Arhip/lanvoy/internal/redfish/redfishtest"
)

const image = "https://192.0.2.5:8443/media/token/lanvoy-boot.img"

func TestTheSystemStartsOnceFromAnImageInItsVirtualCD(t *testing.T) {
	for name, form := range map[string]func(*redfishtest.System){
		"under the system":     func(*redfishtest.System) {},
		"under the manager":    func(s *redfishtest.System) { s.MediaUnderManager = true },
		"taken as a property":  func(s *redfishtest.System) { s.MediaAsProperty = true },
		"under both, property": func(s *redfishtest.System) { s.MediaUnderManager, s.MediaAsProperty = true, true },
	} {
		t.Run(name, func(t *testing.T) {
			f := redfishtest.New(t, "admin", "secret", server())
			f.Update(form)
			c := connect(t, f)
			ctx := t.Context()
			path, _, err := c.System(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if offered, err := c.VirtualMedia(ctx, path); err != nil || !offered {
				t.Fatalf("virtual media offered: %v, %v", offered, err)
			}
			if err := c.InsertCD(ctx, path, image); err != nil {
				t.Fatal(err)
			}
			if inserted, err := c.InsertedCD(ctx, path); err != nil || inserted != image {
				t.Fatalf("the CD holds %q, %v", inserted, err)
			}
			if err := c.BootOnceFromCD(ctx, path); err != nil {
				t.Fatal(err)
			}
			if err := c.Reset(ctx, path, redfish.On); err != nil {
				t.Fatal(err)
			}
			if err := c.Reset(ctx, path, redfish.GracefulRestart); err != nil {
				t.Fatal(err)
			}
			if starts := f.Starts(); !slices.Equal(starts, []string{image, ""}) {
				t.Errorf("the system started from %q, want the CD once, then its disk", starts)
			}
			if err := c.EjectCD(ctx, path); err != nil {
				t.Fatal(err)
			}
			if inserted, err := c.InsertedCD(ctx, path); err != nil || inserted != "" {
				t.Errorf("after ejecting, the CD holds %q, %v", inserted, err)
			}
			// Ejecting an empty CD changes nothing.
			if err := c.EjectCD(ctx, path); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestInsertingReplacesTheImageInTheCD(t *testing.T) {
	f := redfishtest.New(t, "admin", "secret", server())
	f.Update(func(s *redfishtest.System) { s.CD = "https://192.0.2.9/other.iso" })
	c := connect(t, f)
	path, _, err := c.System(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.InsertCD(t.Context(), path, image); err != nil {
		t.Fatal(err)
	}
	if got := f.System().CD; got != image {
		t.Errorf("the CD holds %q", got)
	}
}

func TestAnInterfaceWithoutVirtualMediaSaysSo(t *testing.T) {
	f := redfishtest.New(t, "admin", "secret", server())
	f.Update(func(s *redfishtest.System) { s.NoVirtualMedia = true })
	c := connect(t, f)
	ctx := t.Context()
	path, _, err := c.System(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if offered, err := c.VirtualMedia(ctx, path); err != nil || offered {
		t.Errorf("virtual media offered: %v, %v", offered, err)
	}
	if err := c.InsertCD(ctx, path, image); !errors.Is(err, redfish.ErrNoVirtualMedia) {
		t.Errorf("inserting gives %v", err)
	}
}
