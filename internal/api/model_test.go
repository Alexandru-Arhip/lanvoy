package api

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestTheLayersTraceAndSearchShowThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	cluster, member, guest := f.addCluster(t)

	_, body := f.do(t, http.MethodGet, "/layers/guests", "")
	groups := decode[[]LayerGroup](t, body)
	if len(groups) != 1 || groups[0].Name != "Proxmox VE cluster lab-pve" || value(groups[0].Thing) != fmt.Sprintf("cluster:%d", cluster) ||
		len(groups[0].Rows) != 1 {
		t.Fatalf("the guests: %s", body)
	}
	row := groups[0].Rows[0]
	if row.Name != "db" || row.Kind != "virtual machine" || row.State != "running" || row.Level != ThingLevelOk ||
		row.On == nil || value(row.On.Thing) != fmt.Sprintf("machine:%d", member) || value(row.Thing) != fmt.Sprintf("machine:%d", guest) {
		t.Errorf("the guest: %+v", row)
	}
	if resp, body := f.do(t, http.MethodGet, "/layers/storage", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("an unknown layer: %d %s", resp.StatusCode, body)
	}

	resp, body := f.do(t, http.MethodGet, "/trace?thing="+url.QueryEscape(fmt.Sprintf("machine:%d", guest)), "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("trace: %d %s", resp.StatusCode, body)
	}
	tr := decode[Trace](t, body)
	var tiers []string
	for _, tier := range tr.Tiers {
		tiers = append(tiers, tier.Name)
	}
	if tr.Thing.Name != "db" || strings.Join(tiers, " ") != "This Members Storage" || !tr.Tiers[0].This ||
		tr.Tiers[1].Boxes[0].Name != "lab-pve" || tr.Tiers[2].Boxes[0].Name != "local" {
		t.Errorf("the guest's trace: %s", body)
	}
	for thing, want := range map[string]int{"machine:999": http.StatusNotFound, "nonsense": http.StatusBadRequest, "pod:1:shop": http.StatusBadRequest} {
		if resp, body := f.do(t, http.MethodGet, "/trace?thing="+url.QueryEscape(thing), ""); resp.StatusCode != want {
			t.Errorf("the trace of %s: %d %s, want %d", thing, resp.StatusCode, body, want)
		}
	}

	_, body = f.do(t, http.MethodGet, "/search?q=LAB-PVE", "")
	found := decode[SearchResults](t, body)
	if len(found.Groups) != 2 || found.Groups[0].Name != "Machines" || found.Groups[0].Results[0].Thing != fmt.Sprintf("machine:%d", member) ||
		found.Groups[1].Name != "Clusters" || found.Groups[1].Results[0].Kind != "Proxmox VE cluster" {
		t.Errorf("the search: %s", body)
	}
	if _, body := f.do(t, http.MethodGet, "/search?q=l", ""); !strings.Contains(body, `"groups":[]`) {
		t.Errorf("a one-letter search: %s", body)
	}
}

func TestTheHistoryFiltersByThingAndKindThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	lab1 := f.adoptedMachine(t, "lab-1")
	other := f.adoptedMachine(t, "lab-2")
	for _, m := range []int64{lab1, other} {
		if _, err := f.db.Superuser.Exec(t.Context(),
			"INSERT INTO history.outside_changes (machine_id, fact, before, after) VALUES ($1, 'time zone', 'Etc/UTC', 'Europe/Bucharest')", m); err != nil {
			t.Fatal(err)
		}
	}
	_, body := f.do(t, http.MethodGet, fmt.Sprintf("/history?thing=machine:%d&kind=outside+change", lab1), "")
	entries := decode[[]Entry](t, body)
	if len(entries) != 1 || entries[0].Kind != EntryKindOutsideChange || value(entries[0].Machine) != lab1 {
		t.Errorf("lab-1's outside changes: %s", body)
	}
	_, body = f.do(t, http.MethodGet, "/history?kind=outside+change&kind=sign-in+lock", "")
	if entries := decode[[]Entry](t, body); len(entries) != 2 {
		t.Errorf("the outside changes and sign-in locks: %s", body)
	}
	for _, thing := range []string{"place:1", "machine:x", "machine:0"} {
		if resp, body := f.do(t, http.MethodGet, "/history?thing="+url.QueryEscape(thing), ""); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("the history of %s: %d %s", thing, resp.StatusCode, body)
		}
	}
}
