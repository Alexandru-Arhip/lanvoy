package terminal

import (
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/kube"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// withSSH gives lab-1 the service ssh.service.
func (f *fixture) withSSH() {
	f.machines.machine.Services = &machines.SystemServices{State: "running", Units: []machines.SystemService{
		{Unit: "ssh.service", Type: "notify", Active: "active", Sub: "running", UnitFile: "enabled"},
	}}
}

func TestAServicesLogsOpenForAScopeAtAnyLevel(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.withSSH()
	ctx := t.Context()
	if err := f.s.AllowedLogs(ctx, f.ada, f.machine, machines.Workload{Kind: machines.WorkloadService, Name: "ssh.service"}); !errors.Is(err, ErrNotAllowed) ||
		err.Error() != "no logs may open there: your scopes do not cover lab-1" {
		t.Errorf("without a scope: %v", err)
	}
	// A scope at the workloads level gives no account, yet covers the logs;
	// a machine that asks approval for every change asks none to read them.
	if _, err := f.db.Superuser.Exec(ctx, "INSERT INTO accounts.scopes (person_id, machine_id, level, given_at) VALUES ($1, $2, 'workloads', now())", f.ada, f.machine); err != nil {
		t.Fatal(err)
	}
	f.machines.machine.ApprovalForEveryChange = true
	if err := f.s.AllowedLogs(ctx, f.ada, f.machine, machines.Workload{Kind: machines.WorkloadService, Name: "ssh.service"}); err != nil {
		t.Errorf("with the workloads scope: %v", err)
	}
	if err := f.s.AllowedLogs(ctx, f.ada, f.machine, machines.Workload{Kind: machines.WorkloadService, Name: "nginx.service"}); !errors.Is(err, ErrNotAllowed) ||
		err.Error() != "no logs may open there: lab-1 has no service nginx.service among those Lanvoy read last" {
		t.Errorf("a service the read did not find: %v", err)
	}
	f.machines.machine.Reachable = false
	if err := f.s.AllowedLogs(ctx, f.ada, f.machine, machines.Workload{Kind: machines.WorkloadService, Name: "ssh.service"}); !errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), "does not answer") {
		t.Errorf("a machine that does not answer: %v", err)
	}
	f.machines.machine.Reachable, f.machines.machine.State = true, machines.Observed
	if err := f.s.AllowedLogs(ctx, f.ada, f.machine, machines.Workload{Kind: machines.WorkloadService, Name: "ssh.service"}); !errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), "only observed") {
		t.Errorf("an observed machine: %v", err)
	}
}

func TestAReadingOfLogsIsRecordedAndClosesWithItsScope(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.withSSH()
	f.s.coverageEvery = 10 * time.Millisecond
	ctx := t.Context()
	if _, err := f.db.Superuser.Exec(ctx, "INSERT INTO accounts.scopes (person_id, machine_id, level, given_at) VALUES ($1, $2, 'workloads', now())", f.ada, f.machine); err != nil {
		t.Fatal(err)
	}
	reading, err := f.s.OpenLogs(ctx, f.ada, f.machine, machines.Workload{Kind: machines.WorkloadService, Name: "ssh.service"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reading.Input().Write([]byte("typed")); err != nil {
		t.Errorf("what the page sends is not ignored: %v", err)
	}
	go func() { _, _ = f.machines.logs[0].Write([]byte("Accepted publickey for ada\n")) }()
	line := make([]byte, 64)
	n, err := reading.Output().Read(line)
	if err != nil || string(line[:n]) != "Accepted publickey for ada\n" {
		t.Errorf("the log: %q %v", line[:n], err)
	}
	var unit string
	if err := f.db.Superuser.QueryRow(ctx, "SELECT unit FROM history.log_readings WHERE id = $1 AND person_id = $2 AND machine_id = $3",
		reading.ID, f.ada, f.machine).Scan(&unit); err != nil || unit != "ssh.service" {
		t.Errorf("the reading's record: %q %v", unit, err)
	}
	var summary string
	if err := f.db.Superuser.QueryRow(ctx, "SELECT summary FROM history.entries WHERE key = $1", "log reading:"+strconv.FormatInt(reading.ID, 10)).Scan(&summary); err != nil ||
		summary != "the logs of ssh.service, open" {
		t.Errorf("the history's entry: %q %v", summary, err)
	}

	// Losing the scope, which gives no account, closes the reading.
	if _, err := f.db.Superuser.Exec(ctx, "DELETE FROM accounts.scopes WHERE person_id = $1", f.ada); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reading.Closed():
	case <-time.After(5 * time.Second):
		t.Fatal("the reading stays open once its scope is gone")
	}
	if _, err := f.machines.logs[0].Read(line); !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, io.EOF) {
		t.Errorf("the log stays open on the machine: %v", err)
	}
	if err := f.db.Superuser.QueryRow(ctx, "SELECT summary FROM history.entries WHERE key = $1", "log reading:"+strconv.FormatInt(reading.ID, 10)).Scan(&summary); err != nil ||
		!strings.HasPrefix(summary, "the logs of ssh.service, closed after ") {
		t.Errorf("the history's entry once closed: %q %v", summary, err)
	}
}

func TestAContainersLogsAreReadAndRecordedAsTheContainers(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.machines.machine.Docker = &machines.Docker{State: machines.DockerRunning, Containers: []machines.DockerContainer{
		{Name: "shop-web-1", Status: "running", Policy: "always"},
	}}
	f.cover(t)
	ctx := t.Context()
	web := machines.Workload{Kind: machines.WorkloadContainer, Name: "shop-web-1"}
	if err := f.s.AllowedLogs(ctx, f.ada, f.machine, machines.Workload{Kind: machines.WorkloadContainer, Name: "nginx"}); !errors.Is(err, ErrNotAllowed) ||
		err.Error() != "no logs may open there: lab-1 has no container nginx among those Lanvoy read last" {
		t.Errorf("a container the read did not find: %v", err)
	}
	reading, err := f.s.OpenLogs(ctx, f.ada, f.machine, web)
	if err != nil {
		t.Fatal(err)
	}
	var unit, container *string
	if err := f.db.Superuser.QueryRow(ctx, "SELECT unit, container FROM history.log_readings WHERE id = $1", reading.ID).Scan(&unit, &container); err != nil ||
		unit != nil || container == nil || *container != "shop-web-1" {
		t.Errorf("the reading's record: %v %v %v", unit, container, err)
	}
	reading.Close()
	var summary string
	if err := f.db.Superuser.QueryRow(ctx, "SELECT summary FROM history.entries WHERE key = $1", "log reading:"+strconv.FormatInt(reading.ID, 10)).Scan(&summary); err != nil ||
		!strings.HasPrefix(summary, "the logs of the container shop-web-1, closed after ") {
		t.Errorf("the history's entry: %q %v", summary, err)
	}
	// A reading names a unit or a container, not both, nor neither.
	for _, values := range []string{"'ssh.service', 'shop-web-1'", "NULL, NULL"} {
		if _, err := f.db.Superuser.Exec(ctx, "INSERT INTO history.log_readings (recorded_at, person_id, machine_id, unit, container) VALUES (now(), $1, $2, "+values+")",
			f.ada, f.machine); err == nil {
			t.Errorf("a reading of %s is recorded", values)
		}
	}
}

func TestReadingsOfLogsCloseWithTheTerminals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.withSSH()
	f.cover(t)
	terminal, err := f.s.Open(t.Context(), f.ada, f.machine, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	reading, err := f.s.OpenLogs(t.Context(), f.ada, f.machine, machines.Workload{Kind: machines.WorkloadService, Name: "ssh.service"})
	if err != nil {
		t.Fatal(err)
	}
	// Their numbers come from different records, and may be equal.
	f.s.CloseFor(f.ada, f.machine)
	for _, s := range []*Session{terminal, reading} {
		select {
		case <-s.Closed():
		case <-time.After(5 * time.Second):
			t.Errorf("the %s stays open once Ada loses lab-1", s.Kind)
		}
	}
	var ends int
	if err := f.db.Superuser.QueryRow(t.Context(), `
		SELECT (SELECT count(*) FROM history.terminal_session_ends WHERE session_id = $1) + (SELECT count(*) FROM history.log_reading_ends WHERE reading_id = $2)`,
		terminal.ID, reading.ID).Scan(&ends); err != nil || ends != 2 {
		t.Errorf("the ends recorded: %d %v", ends, err)
	}
}

func TestAPodsLogsOpenForAScopeOnItsCluster(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.machines.pods = []kube.Pod{
		{Name: "web-a", Containers: []string{"web", "sidecar"}, Default: "web"},
		{Name: "db-0", Containers: []string{"postgres"}, Default: "postgres", Restarts: 2},
	}
	var cluster int64
	if err := f.db.Superuser.QueryRow(ctx, `
		INSERT INTO live.kubernetes_clusters (name, platform_id, server, authority, connected_at)
		VALUES ('lab', 'lab-uid', 'https://192.0.2.1:6443', '', now()) RETURNING id`).Scan(&cluster); err != nil {
		t.Fatal(err)
	}
	web := PodLogs{Cluster: cluster, Namespace: "shop", Pod: "web-a"}
	if _, err := f.s.AllowedPodLogs(ctx, f.ada, web); !errors.Is(err, ErrNotAllowed) ||
		err.Error() != "no logs may open there: your scopes do not cover the Kubernetes cluster lab" {
		t.Errorf("without a scope: %v", err)
	}
	if _, err := f.db.Superuser.Exec(ctx, "INSERT INTO accounts.scopes (person_id, kubernetes_cluster_id, level, given_at) VALUES ($1, $2, 'workloads', now())",
		f.ada, cluster); err != nil {
		t.Fatal(err)
	}
	if container, err := f.s.AllowedPodLogs(ctx, f.ada, web); err != nil || container != "web" {
		t.Errorf("with the workloads scope: %q %v", container, err)
	}
	for l, refusal := range map[PodLogs]string{
		{Cluster: cluster, Namespace: "shop", Pod: "web-a", Container: "nginx"}: "no logs may open there: the pod shop/web-a has no container nginx",
		{Cluster: cluster, Namespace: "shop", Pod: "web-a", Previous: true}:     "no logs may open there: the pod shop/web-a has not restarted, so it has no run before this one",
		{Cluster: cluster, Namespace: "shop", Pod: "gone"}:                      "no logs may open there: the Kubernetes cluster lab has no pod shop/gone among those Lanvoy read last",
	} {
		if _, err := f.s.AllowedPodLogs(ctx, f.ada, l); err == nil || err.Error() != refusal {
			t.Errorf("%+v: %v", l, err)
		}
	}

	// The run before a crash, recorded with the pod and its container.
	reading, err := f.s.OpenPodLogs(ctx, f.ada, PodLogs{Cluster: cluster, Namespace: "shop", Pod: "db-0", Previous: true})
	if err != nil {
		t.Fatal(err)
	}
	reading.Close()
	var summary string
	if err := f.db.Superuser.QueryRow(ctx, "SELECT summary FROM history.entries WHERE key = $1", "log reading:"+strconv.FormatInt(reading.ID, 10)).Scan(&summary); err != nil ||
		!strings.HasPrefix(summary, "the logs of the pod shop/db-0, container postgres, its previous run, on the Kubernetes cluster lab, closed after ") {
		t.Errorf("the history's entry: %q %v", summary, err)
	}
}
