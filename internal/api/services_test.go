package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// withServices records what a read found of lab-1's services.
func (f *fixture) withServices(t *testing.T, machine int64) {
	t.Helper()
	if _, err := f.db.Superuser.Exec(t.Context(), `UPDATE live.machines SET services = '{"state": "degraded", "units": [
		{"unit": "chrony.service", "description": "chrony, an NTP client/server", "type": "notify", "active": "failed", "sub": "failed", "unitFile": "enabled", "skipped": false, "result": "exit-code"},
		{"unit": "smartmontools.service", "description": "SMART daemon", "type": "notify", "active": "inactive", "sub": "dead", "unitFile": "enabled", "skipped": true, "result": "success"},
		{"unit": "ssh.service", "description": "OpenBSD Secure Shell server", "type": "notify", "active": "active", "sub": "running", "unitFile": "enabled", "skipped": false, "result": "success"}
	]}' WHERE id = $1`, machine); err != nil {
		t.Fatal(err)
	}
}

func TestAMachineShowsItsServices(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	lab1 := f.adoptedMachine(t, "lab-1")
	_, body := f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d", lab1), "")
	if m := decode[Machine](t, body); m.Services != nil {
		t.Errorf("services before a read: %+v", m.Services)
	}
	f.withServices(t, lab1)
	_, body = f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d", lab1), "")
	s := decode[Machine](t, body).Services
	if s == nil || s.State != "degraded" || len(s.Units) != 3 {
		t.Fatalf("the services: %+v", s)
	}
	want := []SystemService{
		{Unit: "chrony.service", Description: "chrony, an NTP client/server", State: SystemServiceStateFailed, AtBoot: "yes", Daemon: true, Restartable: true, Result: "exit-code"},
		{Unit: "smartmontools.service", Description: "SMART daemon", State: SystemServiceStateSkipped, AtBoot: "yes", Daemon: true, Restartable: false, Result: "success"},
		{Unit: "ssh.service", Description: "OpenBSD Secure Shell server", State: SystemServiceStateRunning, AtBoot: "yes", Daemon: true, Restartable: true, Result: "success"},
	}
	for i, u := range s.Units {
		if u != want[i] {
			t.Errorf("unit %d: %+v, want %+v", i, u, want[i])
		}
	}
}

func TestAServicesLogsSayWhyTheyCannotOpenBeforeTheUpgrade(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	lab1 := f.adoptedMachine(t, "lab-1")
	f.withServices(t, lab1)
	check := func(unit string) TerminalCheck {
		t.Helper()
		resp, body := f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d/services/%s/logs/check", lab1, unit), "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("check: %d %s", resp.StatusCode, body)
		}
		return decode[TerminalCheck](t, body)
	}
	if c := check("ssh.service"); c.State != NotAllowed || c.Reason != "no logs may open there: your scopes do not cover lab-1" {
		t.Errorf("without a scope: %+v", c)
	}
	resp, body := f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d/services/ssh.service/logs", lab1), "", upgrade...)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "your scopes do not cover lab-1") {
		t.Errorf("the socket answers %d %s, want 403 with the reason", resp.StatusCode, body)
	}
	// A scope at the workloads level covers them.
	if _, err := f.db.Superuser.Exec(t.Context(), "INSERT INTO accounts.scopes (person_id, machine_id, level, given_at) VALUES ($1, $2, 'workloads', now())",
		f.grace, lab1); err != nil {
		t.Fatal(err)
	}
	if c := check("ssh.service"); c.State != Allowed || c.Reason != "" {
		t.Errorf("with the workloads scope: %+v", c)
	}
	if c := check("nginx.service"); c.State != NotAllowed || c.Reason != "no logs may open there: lab-1 has no service nginx.service among those Lanvoy read last" {
		t.Errorf("a service the read did not find: %+v", c)
	}
	if resp, _ := f.do(t, http.MethodGet, "/machines/999999/services/ssh.service/logs/check", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("checking an unknown machine: %d, want 404", resp.StatusCode)
	}
}

func TestRestartingAServiceIsPreviewedOnlyWhereLanvoyOffersIt(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	lab1 := f.adoptedMachine(t, "lab-1")
	f.withServices(t, lab1)
	for unit, reason := range map[string]string{
		"smartmontools.service": "systemd skipped smartmontools.service on lab-1, since its conditions are not met",
		"nginx.service":         "lab-1 has no service nginx.service among those Lanvoy read last",
	} {
		resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/services/%s/restart", lab1, unit), "")
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, reason) {
			t.Errorf("restarting %s: %d %s", unit, resp.StatusCode, body)
		}
	}
	if resp, _ := f.do(t, http.MethodPost, "/machines/999999/services/ssh.service/restart", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("restarting a service of an unknown machine: %d, want 404", resp.StatusCode)
	}
}
