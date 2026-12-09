package terminal

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// Logs is a reading of a workload's logs, a system service's or a
// container's, as design/features/services.md describes: its latest lines,
// then each new one, under the terminal's rules for closing, recorded
// without the lines.
const Logs = "logs"

// coverageEvery is how often an open reading of logs checks that its
// person's scopes still cover the machine: a scope at the workloads level
// gives no account, so losing one closes no session on its own.
const coverageEvery = 5 * time.Second

// AllowedLogs checks that person may read the logs of a workload on
// machine: an active account whose scopes cover the machine at any level,
// since logs carry data, as design/concepts/access.md says; a machine Lanvoy
// reaches; a service or container its last read found. Reading is not a
// change, so a machine that asks approval for every change asks none for it.
func (s *Service) AllowedLogs(ctx context.Context, person, machine int64, w machines.Workload) error {
	if err := s.coversWorkloads(ctx, person, machine); err != nil {
		return err
	}
	m, err := s.machines.Machine(ctx, machine)
	if err != nil {
		return err
	}
	switch {
	case m.State == machines.Observed:
		return refuse(Logs, "%s is only observed; adopt it first", m.HostName)
	case !m.Reachable:
		return refuse(Logs, "%s does not answer", m.HostName)
	}
	if err := w.Find(m); err != nil {
		_, why, _ := strings.Cut(err.Error(), ": ")
		return refuse(Logs, "%s", why)
	}
	return nil
}

// coversWorkloads checks that person's account is active and their scopes
// cover machine at any level.
func (s *Service) coversWorkloads(ctx context.Context, person, machine int64) error {
	p, err := s.people.Person(ctx, person)
	if err != nil {
		return err
	}
	if p.State != access.Active {
		return refuse(Logs, "your account is %s", p.State)
	}
	var covered bool
	var hostName string
	if err := s.db.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM accounts.coverage WHERE person_id = $1 AND machine_id = $2), host_name
		FROM live.machines WHERE id = $2`, person, machine).Scan(&covered, &hostName); err != nil {
		return err
	}
	if !covered {
		return refuse(Logs, "your scopes do not cover %s", hostName)
	}
	return nil
}

// OpenLogs opens a reading of the logs of a workload on machine for
// person, and records it. It closes when the log ends, when it is closed, or
// once the person's scopes no longer cover the machine.
func (s *Service) OpenLogs(ctx context.Context, person, machine int64, w machines.Workload) (*Session, error) {
	if err := s.AllowedLogs(ctx, person, machine, w); err != nil {
		return nil, err
	}
	var unit, container *string
	if w.Kind == machines.WorkloadContainer {
		container = &w.Name
	} else {
		unit = &w.Name
	}
	var id int64
	if err := s.db.QueryRow(ctx, "INSERT INTO history.log_readings (person_id, machine_id, unit, container) VALUES ($1, $2, $3, $4) RETURNING id",
		person, machine, unit, container).Scan(&id); err != nil {
		return nil, err
	}
	end := func() {
		_, _ = s.db.Exec(context.Background(), "INSERT INTO history.log_reading_ends (reading_id) VALUES ($1) ON CONFLICT DO NOTHING", id)
	}
	stream, err := s.machines.Logs(context.WithoutCancel(ctx), machine, w)
	if err != nil {
		end()
		return nil, err
	}
	t := &Session{ID: id, Kind: Logs, Person: person, Machine: machine, Opened: s.now(), output: stream,
		end: func() { _ = stream.Close() }, recordEnd: end, s: s, closed: make(chan struct{})}
	s.mu.Lock()
	s.open[t] = struct{}{}
	s.mu.Unlock()
	// The checks outlive the request that opened the reading.
	checks := context.WithoutCancel(ctx)
	go func() {
		check := time.NewTicker(s.coverageEvery)
		defer check.Stop()
		for {
			select {
			case <-t.closed:
				return
			case <-check.C:
				if err := s.coversWorkloads(checks, person, machine); errors.Is(err, ErrNotAllowed) {
					t.Close()
					return
				}
			}
		}
	}()
	return t, nil
}

// PodLogs names the logs of a pod's container on a Kubernetes cluster, of
// its current run or of the one before; Container empty for the pod's
// default container.
type PodLogs struct {
	Cluster   int64
	Namespace string
	Pod       string
	Container string
	Previous  bool
}

// AllowedPodLogs checks that person may read the logs of a pod's container:
// an active account whose scopes cover the Kubernetes cluster at any level,
// as design/concepts/access.md says; a pod the cluster's last read found,
// with that container, and a run before the current one when that is what
// is asked. It returns the container read.
func (s *Service) AllowedPodLogs(ctx context.Context, person int64, l PodLogs) (string, error) {
	if err := s.coversKubernetes(ctx, person, l.Cluster); err != nil {
		return "", err
	}
	_, pod, err := s.machines.PodOf(ctx, l.Cluster, l.Namespace, l.Pod)
	if err != nil {
		_, why, _ := strings.Cut(err.Error(), ": ")
		return "", refuse(Logs, "%s", why)
	}
	container := l.Container
	if container == "" {
		container = pod.Default
	}
	switch {
	case !slices.Contains(pod.Containers, container):
		return "", refuse(Logs, "the pod %s/%s has no container %s", l.Namespace, l.Pod, container)
	case l.Previous && pod.Restarts == 0:
		return "", refuse(Logs, "the pod %s/%s has not restarted, so it has no run before this one", l.Namespace, l.Pod)
	}
	return container, nil
}

// coversKubernetes checks that person's account is active and their scopes
// cover a Kubernetes cluster at any level.
func (s *Service) coversKubernetes(ctx context.Context, person, cluster int64) error {
	p, err := s.people.Person(ctx, person)
	if err != nil {
		return err
	}
	if p.State != access.Active {
		return refuse(Logs, "your account is %s", p.State)
	}
	var covered bool
	var name string
	err = s.db.QueryRow(ctx, `
		SELECT EXISTS (SELECT FROM accounts.scopes WHERE person_id = $1 AND kubernetes_cluster_id = $2), name
		FROM live.kubernetes_clusters WHERE id = $2`, person, cluster).Scan(&covered, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return machines.ErrNoKubernetesCluster
	}
	if err != nil {
		return err
	}
	if !covered {
		return refuse(Logs, "your scopes do not cover the Kubernetes cluster %s", name)
	}
	return nil
}

// OpenPodLogs opens a reading of the logs of a pod's container for person,
// and records it. It closes when the log ends, when it is closed, or once
// the person's scopes no longer cover the cluster.
func (s *Service) OpenPodLogs(ctx context.Context, person int64, l PodLogs) (*Session, error) {
	container, err := s.AllowedPodLogs(ctx, person, l)
	if err != nil {
		return nil, err
	}
	var id int64
	if err := s.db.QueryRow(ctx, `
		INSERT INTO history.log_readings (person_id, kubernetes_cluster_id, namespace, pod, container, previous)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`, person, l.Cluster, l.Namespace, l.Pod, container, l.Previous).Scan(&id); err != nil {
		return nil, err
	}
	end := func() {
		_, _ = s.db.Exec(context.Background(), "INSERT INTO history.log_reading_ends (reading_id) VALUES ($1) ON CONFLICT DO NOTHING", id)
	}
	stream, err := s.machines.PodLogs(context.WithoutCancel(ctx), l.Cluster, l.Namespace, l.Pod, container, l.Previous)
	if err != nil {
		end()
		return nil, err
	}
	t := &Session{ID: id, Kind: Logs, Person: person, Opened: s.now(), output: stream,
		end: func() { _ = stream.Close() }, recordEnd: end, s: s, closed: make(chan struct{})}
	s.mu.Lock()
	s.open[t] = struct{}{}
	s.mu.Unlock()
	checks := context.WithoutCancel(ctx)
	go func() {
		check := time.NewTicker(s.coverageEvery)
		defer check.Stop()
		for {
			select {
			case <-t.closed:
				return
			case <-check.C:
				if err := s.coversKubernetes(checks, person, l.Cluster); errors.Is(err, ErrNotAllowed) {
					t.Close()
					return
				}
			}
		}
	}()
	return t, nil
}
