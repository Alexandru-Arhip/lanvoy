package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestTheInventoryIsEditedThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	ada, _ := f.newPerson(t, "Ada Example", "ada", "engineer")
	enter := func(c *fixture, path, body string) int64 {
		t.Helper()
		resp, out := c.do(t, http.MethodPost, path, body)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("POST %s: %d %s", path, resp.StatusCode, out)
		}
		return decode[Entered](t, out).Id
	}

	// Only admins define places.
	if resp, _ := ada.do(t, http.MethodPost, "/inventory/places", `{"parent": 0, "name": "Bucharest", "rack": false}`); resp.StatusCode != http.StatusForbidden {
		t.Errorf("an engineer defining a place: %d, want 403", resp.StatusCode)
	}
	site := enter(f, "/inventory/places", `{"parent": 0, "name": "Bucharest", "rack": false}`)
	room := enter(f, "/inventory/places", fmt.Sprintf(`{"parent": %d, "name": "Room 2", "rack": false}`, site))
	rack := enter(f, "/inventory/places", fmt.Sprintf(`{"parent": %d, "name": "Rack A3", "rack": true}`, room))
	if resp, _ := ada.do(t, http.MethodPatch, fmt.Sprintf("/inventory/places/%d", rack), fmt.Sprintf(`{"parent": %d, "name": "Rack A4", "rack": true}`, room)); resp.StatusCode != http.StatusForbidden {
		t.Errorf("an engineer renaming a rack: %d, want 403", resp.StatusCode)
	}
	if resp, _ := ada.do(t, http.MethodDelete, fmt.Sprintf("/inventory/places/%d", rack), ""); resp.StatusCode != http.StatusForbidden {
		t.Errorf("an engineer deleting a rack: %d, want 403", resp.StatusCode)
	}
	_, body := ada.do(t, http.MethodGet, "/inventory/places", "")
	places := decode[[]Place](t, body)
	if len(places) != 3 || places[2].Path != "Bucharest / Room 2 / Rack A3" || places[2].Height != 42 {
		t.Errorf("the places are %s", body)
	}

	// Any engineer enters assets.
	soon := time.Now().AddDate(0, 0, 30).Format(time.DateOnly)
	sw := enter(ada, "/inventory/assets", fmt.Sprintf(`{"name": "Core switch", "kind": "switch", "tag": "IT-0042", "place": %d, "rackUnit": 40, "rackUnits": 1,
		"supplier": "Example Supply", "purchasedOn": "2024-02-01", "price": "1299.5", "currency": "EUR", "warrantyEnds": %q}`, rack, soon))
	laptop := enter(ada, "/inventory/assets", `{"name": "Grace's laptop", "kind": "laptop"}`)
	mistake := enter(ada, "/inventory/assets", `{"name": "Typo", "kind": "other"}`)
	_, body = ada.do(t, http.MethodGet, fmt.Sprintf("/inventory/assets/%d", sw), "")
	page := decode[AssetPage](t, body)
	if a := page.Asset; a.Warranty != EndsSoon || a.PlacePath != "Bucharest / Room 2 / Rack A3" || a.Price != "1299.50" || a.PurchasedOn != "2024-02-01" ||
		a.State != InUse || len(page.Edits) != 1 || page.Edits[0].Who != "Ada Example" {
		t.Errorf("the switch's page is %s", body)
	}
	_, body = f.do(t, http.MethodGet, "/flags", "")
	if !strings.Contains(body, "The warranty of Core switch (IT-0042) ends on "+soon) {
		t.Errorf("the flags are %s", body)
	}

	for _, c := range []struct {
		name, body, want string
	}{
		{"no name", `{"name": "", "kind": "disk"}`, "a name is needed"},
		{"a date that is not one", `{"name": "Disk", "kind": "disk", "warrantyEnds": "31/03/2029"}`, "a warranty end is a date such as 2026-03-31"},
		{"an overlapping position", fmt.Sprintf(`{"name": "Switch 2", "kind": "switch", "place": %d, "rackUnit": 40, "rackUnits": 1}`, rack), "Core switch takes units"},
		{"a tag taken", `{"name": "Disk", "kind": "disk", "tag": "it-0042"}`, "is Core switch's already"},
		{"an unknown kind", `{"name": "Disk", "kind": "floppy"}`, "an asset's kind is server"},
	} {
		if resp, body := ada.do(t, http.MethodPost, "/inventory/assets", c.body); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d %s, want 422 saying %q", c.name, resp.StatusCode, body, c.want)
		}
	}

	// Retired, then listed on its own; the mistake deleted.
	if resp, body := ada.do(t, http.MethodPut, fmt.Sprintf("/inventory/assets/%d", laptop), `{"name": "Grace's laptop", "kind": "laptop", "state": "retired"}`); resp.StatusCode != http.StatusNoContent {
		t.Errorf("retiring the laptop: %d %s", resp.StatusCode, body)
	}
	if resp, body := ada.do(t, http.MethodDelete, fmt.Sprintf("/inventory/assets/%d", mistake), ""); resp.StatusCode != http.StatusNoContent {
		t.Errorf("deleting the mistake: %d %s", resp.StatusCode, body)
	}
	if resp, _ := ada.do(t, http.MethodGet, fmt.Sprintf("/inventory/assets/%d", mistake), ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("reading the deleted asset: %d, want 404", resp.StatusCode)
	}
	_, body = ada.do(t, http.MethodGet, "/inventory/assets?state=retired", "")
	if list := decode[[]Asset](t, body); len(list) != 1 || list[0].Id != laptop {
		t.Errorf("the retired assets are %s", body)
	}
	_, body = ada.do(t, http.MethodGet, fmt.Sprintf("/inventory/assets?place=%d", site), "")
	if list := decode[[]Asset](t, body); len(list) != 1 || list[0].Id != sw {
		t.Errorf("the site's assets are %s", body)
	}

	// The rack holds the switch, so it stays.
	if resp, body := f.do(t, http.MethodDelete, fmt.Sprintf("/inventory/places/%d", rack), ""); resp.StatusCode != http.StatusConflict || !strings.Contains(body, "holds an asset") {
		t.Errorf("deleting a rack holding the switch: %d %s, want 409", resp.StatusCode, body)
	}

	_, body = f.do(t, http.MethodGet, "/history", "")
	n := 0
	for _, e := range decode[[]Entry](t, body) {
		if e.Kind == EntryKindInventoryEdit {
			n++
		}
	}
	// Three places, three assets added, the laptop's state, the mistake
	// deleted.
	if n != 8 {
		t.Errorf("the history holds %d inventory edits, want 8: %s", n, body)
	}
}
