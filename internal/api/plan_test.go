package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestTheAddressPlanIsEditedAndEachEditEntersTheHistory(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	lab1 := f.adoptedMachine(t, "lab-1")
	enter := func(path, body string) int64 {
		t.Helper()
		resp, out := f.do(t, http.MethodPost, path, body)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("POST %s: %d %s", path, resp.StatusCode, out)
		}
		return decode[Entered](t, out).Id
	}
	vlan := enter("/plan/vlans", `{"vlanId": 150, "name": "Lab"}`)
	subnet := enter("/plan/subnets", fmt.Sprintf(`{"network": "192.168.150.0/24", "vlan": %d, "gateway": "192.168.150.1", "dnsServers": ["192.168.150.1"], "purpose": "The lab"}`, vlan))
	enter(fmt.Sprintf("/plan/subnets/%d/reserved", subnet), `{"first": "192.168.150.100", "last": "192.168.150.199", "purpose": "DHCP"}`)
	enter("/plan/assignments", fmt.Sprintf(`{"address": "192.168.150.11", "machine": %d, "interface": "eth0", "device": "", "note": ""}`, lab1))

	_, body := f.do(t, http.MethodGet, "/plan", "")
	p := decode[AddressPlan](t, body)
	if len(p.Subnets) != 1 || p.Subnets[0].NextFree != "192.168.150.2" || p.Subnets[0].Vlan == nil || p.Subnets[0].Vlan.VlanId != 150 ||
		len(p.Subnets[0].Assignments) != 1 || p.Subnets[0].Assignments[0].HostName != "lab-1" {
		t.Errorf("the plan is %s", body)
	}
	if resp, body := f.do(t, http.MethodDelete, fmt.Sprintf("/plan/subnets/%d", subnet), ""); resp.StatusCode != http.StatusConflict || !strings.Contains(body, "move them first") {
		t.Errorf("removing a subnet holding an assignment: %d %s, want 409", resp.StatusCode, body)
	}
	for _, c := range []struct {
		name, path, body, want string
	}{
		{"an overlapping subnet", "/plan/subnets", `{"network": "192.168.150.0/25", "vlan": 0, "gateway": "", "dnsServers": [], "purpose": ""}`, "overlaps"},
		{"a range that is not one", "/plan/subnets", `{"network": "192.168.300.0/24", "vlan": 0, "gateway": "", "dnsServers": [], "purpose": ""}`, "not a range"},
		{"a reserved address", "/plan/assignments", `{"address": "192.168.150.150", "machine": 0, "interface": "", "device": "printer", "note": ""}`, "reserved range"},
		{"an address that is not one", "/plan/assignments", `{"address": "lab-1", "machine": 0, "interface": "", "device": "printer", "note": ""}`, "not an IPv4 address"},
	} {
		if resp, body := f.do(t, http.MethodPost, c.path, c.body); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d %s, want 422 saying %q", c.name, resp.StatusCode, body, c.want)
		}
	}
	if resp, _ := f.do(t, http.MethodDelete, "/plan/assignments/999999", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("removing an assignment that does not exist: %d, want 404", resp.StatusCode)
	}
	_, body = f.do(t, http.MethodGet, "/history", "")
	entries := decode[[]Entry](t, body)
	n := 0
	for _, e := range entries {
		if e.Kind == EntryKindPlanEdit {
			n++
		}
	}
	if n != 4 {
		t.Errorf("the history holds %d plan edits, want 4: %s", n, body)
	}
}

func TestOnlyAnAdminSwitchesScanningOn(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	ada, _ := f.newPerson(t, "Ada Example", "ada", "engineer")
	_, body := f.do(t, http.MethodPost, "/plan/subnets", `{"network": "192.168.150.0/24", "vlan": 0, "gateway": "", "dnsServers": [], "purpose": ""}`)
	subnet := decode[Entered](t, body).Id
	if resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/plan/subnets/%d/scan", subnet), ""); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "an admin switches it on") {
		t.Errorf("a scan while scanning is off: %d %s", resp.StatusCode, body)
	}
	if resp, _ := ada.do(t, http.MethodPut, fmt.Sprintf("/plan/subnets/%d/scanning", subnet), `{"on": true}`); resp.StatusCode != http.StatusForbidden {
		t.Errorf("an engineer switching scanning on: %d, want 403", resp.StatusCode)
	}
	if resp, body := f.do(t, http.MethodPut, fmt.Sprintf("/plan/subnets/%d/scanning", subnet), `{"on": true}`); resp.StatusCode != http.StatusNoContent {
		t.Errorf("an admin switching scanning on: %d %s", resp.StatusCode, body)
	}
	_, body = f.do(t, http.MethodGet, "/plan", "")
	if p := decode[AddressPlan](t, body); !p.Subnets[0].Scanning {
		t.Errorf("the plan is %s, want scanning on", body)
	}
	if resp, body := f.do(t, http.MethodPost, "/plan/suggestions/dismiss", `{"network": "10.99.0.0/24"}`); resp.StatusCode != http.StatusNoContent {
		t.Errorf("dismissing a range: %d %s", resp.StatusCode, body)
	}
}

func TestASubnetsDNSDomainGoesThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	resp, body := f.do(t, http.MethodPost, "/plan/subnets", `{"network": "192.168.150.0/24", "vlan": 0, "gateway": "", "dnsServers": ["192.168.150.1"], "domain": "Lab.Example.", "purpose": ""}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("adding a subnet with a domain: %d %s", resp.StatusCode, body)
	}
	_, body = f.do(t, http.MethodGet, "/plan", "")
	if p := decode[AddressPlan](t, body); p.Subnets[0].Domain != "lab.example" {
		t.Errorf("the plan is %s, want the domain lab.example", body)
	}
	if resp, body := f.do(t, http.MethodPost, "/plan/subnets", `{"network": "10.20.0.0/24", "vlan": 0, "gateway": "", "dnsServers": [], "domain": "not a domain", "purpose": ""}`); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "is not a DNS domain") {
		t.Errorf("a domain that is no DNS name: %d %s", resp.StatusCode, body)
	}
}
