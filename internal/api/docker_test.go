package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// withDocker records what a read found of Docker on lab-1: a stack of two,
// its web depending on its db, and three containers alone.
func (f *fixture) withDocker(t *testing.T, machine int64) {
	t.Helper()
	if _, err := f.db.Superuser.Exec(t.Context(), `UPDATE live.machines SET docker = '{"state": "running", "version": "26.1.5+dfsg1", "containers": [
		{"name": "crash", "image": "busybox", "imageId": "sha256:75db", "status": "restarting", "exitCode": 3, "since": "2026-11-25T09:00:00Z", "restartCount": 8, "policy": "always", "dependsOn": []},
		{"name": "byhand", "image": "busybox", "imageId": "sha256:75db", "status": "exited", "exitCode": 137, "since": "2026-11-25T09:00:00Z", "policy": "always", "dependsOn": []},
		{"name": "gone", "image": "busybox", "imageId": "sha256:75db", "status": "dead", "since": "2026-11-25T09:00:00Z", "policy": "no", "dependsOn": []},
		{"name": "limited", "image": "busybox", "imageId": "sha256:75db", "status": "exited", "exitCode": 4, "since": "2026-11-25T09:00:00Z", "restartCount": 2, "policy": "on-failure", "maxRetries": 2, "dependsOn": []},
		{"name": "shop-web-1", "image": "busybox", "imageId": "sha256:75db", "status": "running", "since": "2026-11-25T09:00:00Z", "policy": "always",
		 "project": "shop", "service": "web", "folder": "/srv/shop", "dependsOn": ["db"]},
		{"name": "shop-db-1", "image": "busybox", "imageId": "sha256:75db", "status": "running", "health": "healthy", "since": "2026-11-25T09:00:00Z", "policy": "unless-stopped",
		 "project": "shop", "service": "db", "folder": "/srv/shop", "dependsOn": [], "healthWait": 15000000000}
	]}' WHERE id = $1`, machine); err != nil {
		t.Fatal(err)
	}
}

func TestAMachineShowsItsContainersByStack(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	lab1 := f.adoptedMachine(t, "lab-1")
	_, body := f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d", lab1), "")
	if m := decode[Machine](t, body); m.Docker != nil {
		t.Errorf("Docker on a machine without it: %+v", m.Docker)
	}
	f.withDocker(t, lab1)
	_, body = f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d", lab1), "")
	d := decode[Machine](t, body).Docker
	if d == nil || d.State != MachineDockerStateRunning || d.Version != "26.1.5+dfsg1" || len(d.Stacks) != 1 {
		t.Fatalf("Docker: %+v", d)
	}
	s := d.Stacks[0]
	if s.Project != "shop" || s.Folder != "/srv/shop" || s.State != ComposeStackStateRunning || !s.Restartable || len(s.Containers) != 2 ||
		s.Containers[0].Name != "shop-db-1" || s.Containers[1].Name != "shop-web-1" || s.Containers[0].Health != "healthy" || s.Containers[1].Service != "web" {
		t.Errorf("the stack: %+v", s)
	}
	var names []string
	for _, c := range d.Containers {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, []string{"crash", "byhand", "gone", "limited"}) {
		t.Errorf("the containers alone: %q", names)
	}
	byName := map[string]DockerContainer{}
	for _, c := range d.Containers {
		byName[c.Name] = c
	}
	if c := byName["byhand"]; c.State != DockerContainerStateStoppedByHand || c.Attention || !c.Restartable || c.RestartPolicy != "always" {
		t.Errorf("byhand: %+v", c)
	}
	if c := byName["limited"]; c.State != DockerContainerStateExited || !c.Attention || c.RestartPolicy != "on-failure:2" || c.RestartCount != 2 {
		t.Errorf("limited: %+v", c)
	}
	if c := byName["gone"]; c.Restartable || !c.Attention {
		t.Errorf("gone: %+v", c)
	}
}

func TestAContainersLogsSayWhyTheyCannotOpenBeforeTheUpgrade(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	lab1 := f.adoptedMachine(t, "lab-1")
	f.withDocker(t, lab1)
	check := func(container string) TerminalCheck {
		t.Helper()
		resp, body := f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d/containers/%s/logs/check", lab1, container), "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("check: %d %s", resp.StatusCode, body)
		}
		return decode[TerminalCheck](t, body)
	}
	if c := check("shop-web-1"); c.State != NotAllowed || c.Reason != "no logs may open there: your scopes do not cover lab-1" {
		t.Errorf("without a scope: %+v", c)
	}
	resp, body := f.do(t, http.MethodGet, fmt.Sprintf("/machines/%d/containers/shop-web-1/logs", lab1), "", upgrade...)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "your scopes do not cover lab-1") {
		t.Errorf("the socket answers %d %s, want 403 with the reason", resp.StatusCode, body)
	}
	// A scope at the workloads level covers them.
	if _, err := f.db.Superuser.Exec(t.Context(), "INSERT INTO accounts.scopes (person_id, machine_id, level, given_at) VALUES ($1, $2, 'workloads', now())",
		f.grace, lab1); err != nil {
		t.Fatal(err)
	}
	if c := check("shop-web-1"); c.State != Allowed || c.Reason != "" {
		t.Errorf("with the workloads scope: %+v", c)
	}
	if c := check("nginx"); c.State != NotAllowed || c.Reason != "no logs may open there: lab-1 has no container nginx among those Lanvoy read last" {
		t.Errorf("a container the read did not find: %+v", c)
	}
}

func TestRestartingAContainerOrAStackIsPreviewedOnlyWhereLanvoyOffersIt(t *testing.T) {
	t.Parallel()
	f := signedIn(t)
	lab1 := f.adoptedMachine(t, "lab-1")
	f.withDocker(t, lab1)
	for path, reason := range map[string]string{
		"containers/gone/restart":  "the container gone on lab-1 is dead, which Docker cannot restart",
		"containers/nginx/restart": "lab-1 has no container nginx among those Lanvoy read last",
		"stacks/blog/restart":      "lab-1 has no Compose stack blog among those Lanvoy read last",
	} {
		resp, body := f.do(t, http.MethodPost, fmt.Sprintf("/machines/%d/%s", lab1, path), "")
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, reason) {
			t.Errorf("%s: %d %s", path, resp.StatusCode, body)
		}
	}
	if resp, _ := f.do(t, http.MethodPost, "/machines/999999/stacks/shop/restart", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("restarting a stack of an unknown machine: %d, want 404", resp.StatusCode)
	}
}
