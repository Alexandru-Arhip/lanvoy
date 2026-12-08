package terminal

import (
	"context"
	"errors"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/access"
	"github.com/Alexandru-Arhip/lanvoy/internal/machines"
)

// Logs is a reading of a service's logs, as design/features/services.md
// describes: its latest lines, then each new one, under the terminal's
// rules for closing, recorded without the lines.
const Logs = "logs"

// coverageEvery is how often an open reading of logs checks that its
// person's scopes still cover the machine: a scope at the workloads level
// gives no account, so losing one closes no session on its own.
const coverageEvery = 5 * time.Second

// AllowedLogs checks that person may read the logs of unit on machine: an
// active account whose scopes cover the machine at any level, since logs
// carry data, as design/concepts/access.md says; a machine Lanvoy reaches;
// a service its last read found. Reading is not a change, so a machine that
// asks approval for every change asks none for it.
func (s *Service) AllowedLogs(ctx context.Context, person, machine int64, unit string) error {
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
	if _, ok := m.Services.Unit(unit); !ok {
		return refuse(Logs, "%s has no service %s among those Lanvoy read last", m.HostName, unit)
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

// OpenLogs opens a reading of the logs of unit on machine for person, and
// records it. It closes when the log ends, when it is closed, or once the
// person's scopes no longer cover the machine.
func (s *Service) OpenLogs(ctx context.Context, person, machine int64, unit string) (*Session, error) {
	if err := s.AllowedLogs(ctx, person, machine, unit); err != nil {
		return nil, err
	}
	var id int64
	if err := s.db.QueryRow(ctx, "INSERT INTO history.log_readings (person_id, machine_id, unit) VALUES ($1, $2, $3) RETURNING id",
		person, machine, unit).Scan(&id); err != nil {
		return nil, err
	}
	end := func() {
		_, _ = s.db.Exec(context.Background(), "INSERT INTO history.log_reading_ends (reading_id) VALUES ($1) ON CONFLICT DO NOTHING", id)
	}
	stream, err := s.machines.ServiceLogs(context.WithoutCancel(ctx), machine, unit)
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
