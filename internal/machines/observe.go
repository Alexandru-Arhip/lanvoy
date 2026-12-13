package machines

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/names"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// Observation, as design/architecture.md sets it.
const (
	// ReadInterval is how often every machine is read.
	ReadInterval = 30 * time.Second

	// ReadTimeout bounds one read, so a slow machine never delays the next
	// round.
	ReadTimeout = 20 * time.Second

	// MissedReadsAllowed is how many reads in a row may fail before a
	// machine counts as unreachable: about 90 seconds.
	MissedReadsAllowed = 3

	// observers is how many machines are read at a time.
	observers = 16
)

// Observe reads every connected machine every ReadInterval, until ctx ends.
func (s *Service) Observe(ctx context.Context) {
	ticker := time.NewTicker(s.readInterval)
	defer ticker.Stop()
	for {
		if err := s.ObserveOnce(ctx); err != nil && ctx.Err() == nil {
			slog.Error("observing machines", "error", err)
		}
		select {
		case <-ctx.Done():
			s.pendingWork.Wait()
			return
		case <-ticker.C:
		}
	}
}

// workOutLater works out m's pending updates beside the reads, one at a time
// per machine: fetching package lists can wait minutes on a machine's own
// apt, and no read waits on it. A failure is recorded with the updates, and
// tried again later.
func (s *Service) workOutLater(ctx context.Context, m Machine) {
	if _, busy := s.pendingBusy.LoadOrStore(m.ID, true); busy {
		return
	}
	s.pendingWork.Go(func() {
		defer s.pendingBusy.Delete(m.ID)
		_ = s.recordPending(ctx, m, false)
		s.notify(m.ID)
	})
}

// ObserveOnce reads every connected machine once, through its operating
// system and through its management interface, at most observers at a time,
// and records what it found.
func (s *Service) ObserveOnce(ctx context.Context) error {
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error
	turns := make(chan struct{}, observers)
	for _, reads := range []struct {
		query   string
		observe func(context.Context, int64) error
		what    string
	}{
		{"SELECT machine_id FROM live.machine_access ORDER BY machine_id", s.observe, "machine"},
		{"SELECT machine_id FROM live.machine_interfaces ORDER BY machine_id", s.observeInterface, "management interface of machine"},
		{"SELECT id FROM live.clusters ORDER BY id", s.observeCluster, "cluster"},
		{"SELECT id FROM live.kubernetes_clusters ORDER BY id", s.observeKubernetes, "Kubernetes cluster"},
		{"SELECT machine_id FROM live.backup_servers ORDER BY machine_id", s.observeBackupServer, "backup server"},
	} {
		rows, err := s.db.Query(ctx, reads.query)
		if err != nil {
			return fmt.Errorf("list the machines to read: %w", err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return fmt.Errorf("list the machines to read: %w", err)
		}
		for _, id := range ids {
			wg.Go(func() {
				turns <- struct{}{}
				defer func() { <-turns }()
				if err := reads.observe(ctx, id); err != nil {
					mu.Lock()
					errs = append(errs, fmt.Errorf("%s %d: %w", reads.what, id, err))
					mu.Unlock()
				}
			})
		}
	}
	wg.Wait()
	if ctx.Err() == nil {
		if err := s.EndExpiredSticks(ctx); err != nil && ctx.Err() == nil {
			errs = append(errs, fmt.Errorf("USB sticks: %w", err))
		}
	}
	if s.round != nil {
		s.round(ctx)
	}
	return errors.Join(errs...)
}

// OnRound has the observer call f after each round of reads, as the address
// plan does to compare what the machines see with itself.
func (s *Service) OnRound(f func(context.Context)) {
	s.round = f
}

// observe reads one machine and records the result: its facts, or one more
// missed read.
func (s *Service) observe(ctx context.Context, id int64) error {
	m, err := s.Machine(ctx, id)
	if err != nil {
		return err
	}
	// What a change owed the machine while it did not answer, it gets now;
	// the users it changes are Lanvoy's doing, not outside changes.
	caughtUp, catchErr := s.catchUp(ctx, m)
	facts, readErr := s.readMachine(ctx, m)
	if ctx.Err() != nil {
		// Lanvoy is stopping: that is no missed read.
		return nil
	}
	if catchErr != nil && readErr == nil && !errors.Is(catchErr, errUnreachable) {
		readErr = catchErr
	}
	if readErr != nil && m.Management != nil && m.Management.Reachable && m.Management.State.Power == management.PowerOff {
		readErr = errors.New("its management interface reports the power off")
	}
	now := s.now()

	defer s.notify(id)
	// Whether the pending updates need working out again, which takes a
	// while, so it waits until the read is recorded.
	stale := false
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var reachable, changing bool
		var missed int
		var held Facts
		var heldUpdates *Updates
		// The terminal session open on the machine, or closed since the
		// last read, that an outside change was made during.
		var during *int64
		if err := tx.QueryRow(ctx, `
			SELECT reachable, missed_reads, host_name, distribution, version, kernel, started_at, time_zone, boot_id, products,
			       local_users, settings, packages, updates, network, EXISTS (SELECT FROM engine.locks WHERE target = $2),
			       (SELECT s.id FROM history.terminal_sessions s
			        LEFT JOIN history.terminal_session_ends e ON e.session_id = s.id
			        WHERE s.machine_id = $1 AND (e.session_id IS NULL OR e.recorded_at >= m.read_at)
			        ORDER BY s.id DESC LIMIT 1)
			FROM live.machines m WHERE id = $1 FOR UPDATE`, id, machineTarget(id)).Scan(
			&reachable, &missed, &held.HostName, &held.Distribution, &held.Version, &held.Kernel,
			&held.StartedAt, &held.TimeZone, &held.BootID, &held.Products, &held.Users, &held.Settings, &held.Packages, &heldUpdates, &held.Network, &changing, &during); err != nil {
			return err
		}

		if readErr == nil {
			// While a change holds the machine, what differs is its doing.
			if caughtUp {
				held.Users = nil
			}
			// The machine's own updates since the last read are one outside
			// change; what a change of Lanvoy's installs is its own.
			updates := heldUpdates
			if facts.updates != nil {
				u := Updates{}
				if heldUpdates != nil {
					u = *heldUpdates
				}
				var self *difference
				self, u.DpkgSeen = selfUpdates(u.DpkgSeen, facts.updates.Upgrades)
				u.RestartNeeded, u.UpdatesItself = facts.updates.RestartNeeded, facts.updates.UpdatesItself
				if self != nil && heldUpdates != nil && !changing {
					if _, err := tx.Exec(ctx, `
						INSERT INTO history.outside_changes (machine_id, fact, before, after, during_session)
						VALUES ($1, $2, $3, $4, $5)`, id, self.fact, self.before, self.after, during); err != nil {
						return err
					}
				}
				updates = &u
				stale = !changing && s.pendingStale(heldUpdates, facts.updates)
			}
			if !changing {
				kept, err := keptUsers(ctx, tx, id)
				if err != nil {
					return err
				}
				for _, d := range differences(held, facts) {
					// A person's account is named by number, so the history
					// keeps no user name a replaced name could be traced by.
					if person, ok := kept[strings.TrimPrefix(d.fact, "user ")]; ok && strings.HasPrefix(d.fact, "user ") {
						d.fact = "user " + names.User(person)
					}
					if _, err := tx.Exec(ctx, `
						INSERT INTO history.outside_changes (machine_id, fact, before, after, during_session)
						VALUES ($1, $2, $3, $4, $5)`, id, d.fact, d.before, d.after, during); err != nil {
						return err
					}
				}
			}
			serial := ""
			if usableSerial(facts.SerialNumber) {
				serial = facts.SerialNumber
			}
			// A management interface tells the maker and model, where the
			// machine has one.
			maker, model := facts.Maker, facts.Model
			if m.Management != nil {
				maker, model = m.Maker, m.Model
			}
			if _, err := tx.Exec(ctx, `
				UPDATE live.machines
				SET read_at = $2, host_name = $3, distribution = $4, version = $5, kernel = $6,
				    started_at = $7, time_zone = $8, boot_id = $9, products = $10, local_users = $11, settings = $12, packages = $13, updates = $14, network = $15,
				    serial_number = CASE WHEN $16 <> '' THEN $16 ELSE serial_number END,
				    maker = $17, model = $18, virtualization = $19, hardware = $20, services = $21, docker = $22, answered_uuid = NULL, answered_serial = '',
				    reachable = true, missed_reads = 0, read_error = ''
				WHERE id = $1`,
				id, now, facts.HostName, facts.Distribution, facts.Version, facts.Kernel,
				facts.StartedAt, facts.TimeZone, facts.BootID, facts.Products, facts.Users, facts.Settings, facts.Packages, updates, facts.Network, serial,
				maker, model, facts.Virtualization, facts.Hardware, facts.Services, facts.Docker); err != nil {
				return err
			}
			if err := s.recordSeen(ctx, tx, m, facts.Network, now); err != nil {
				return err
			}
			if !reachable {
				return recordReachability(ctx, tx, id, "regained", "")
			}
			return nil
		}

		missed++
		stillReachable := reachable && missed < MissedReadsAllowed
		if _, err := tx.Exec(ctx, `
			UPDATE live.machines SET missed_reads = $2, reachable = $3, read_error = $4 WHERE id = $1`,
			id, missed, stillReachable, readErr.Error()); err != nil {
			return err
		}
		// Through Lanvoy's own account, so with its host key, the machine
		// tells another identity: an engineer confirms whether it is the
		// same machine.
		if answered := (*identityError)(nil); errors.As(readErr, &answered) {
			if _, err := tx.Exec(ctx, "UPDATE live.machines SET answered_uuid = $2, answered_serial = $3 WHERE id = $1",
				id, answered.uuid, answered.serial); err != nil {
				return err
			}
		}
		if reachable && !stillReachable {
			return recordReachability(ctx, tx, id, "lost", readErr.Error())
		}
		return nil
	})
	if err == nil && stale {
		s.workOutLater(ctx, m)
	}
	if err == nil && readErr == nil {
		_ = s.flagPlan(ctx, m, facts.Network)
		_ = s.checkSupport(ctx, m, facts)
		s.flagServices(ctx, m, facts.Services)
		s.flagDocker(ctx, m, m.Docker, facts.Docker)
		// The interface's rounds keep the asset of a machine that has one.
		if m.Management == nil {
			m.Virtualization = facts.Virtualization
			s.keepAsset(ctx, m)
		}
	}
	if answered := (*identityError)(nil); err == nil && (errors.As(readErr, &answered) || readErr == nil && m.Answered != nil) {
		s.flagIdentity(ctx, id)
	}
	return err
}

// readMachine reads a machine with Lanvoy's own account, within the read
// timeout, and checks that the machine is still the one connected.
func (s *Service) readMachine(ctx context.Context, m Machine) (Facts, error) {
	ctx, cancel := context.WithTimeout(ctx, s.readTimeout)
	defer cancel()
	session, err := s.dialAsLanvoy(ctx, m)
	if err != nil {
		return Facts{}, err
	}
	defer func() { _ = session.Close() }()
	facts, err := read(ctx, session)
	if err != nil {
		return Facts{}, err
	}
	if m.Cluster != nil && m.Cluster.Guest != nil && m.Cluster.Guest.Kind == proxmox.Container {
		// A container has no system UUID; its cluster's MAC address tells it.
		if !Container(facts.Virtualization) || !slices.ContainsFunc(m.Cluster.Guest.MACs(), func(mac string) bool { return hasMAC(facts, mac) }) {
			return Facts{}, fmt.Errorf("the machine at %s is no longer the container %s: none of its MAC addresses is the one its cluster gave it",
				m.Address, m.Cluster.Guest.Name)
		}
		return facts, nil
	}
	if facts.SystemUUID != m.SystemUUID {
		return Facts{}, &identityError{what: "machine", address: m.Address, uuid: facts.SystemUUID, serial: facts.SerialNumber}
	}
	return facts, nil
}

// hasMAC reports whether a machine's read found a card with mac.
func hasMAC(facts Facts, mac string) bool {
	if facts.Network == nil {
		return false
	}
	for _, i := range facts.Network.Interfaces {
		if strings.EqualFold(i.MAC, mac) {
			return true
		}
	}
	return false
}

func recordReachability(ctx context.Context, tx pgx.Tx, machineID int64, event, reason string) error {
	_, err := tx.Exec(ctx,
		"INSERT INTO history.machine_reachability (machine_id, event, reason) VALUES ($1, $2, $3)",
		machineID, event, reason)
	return err
}

// difference is one fact that changed between two readings.
type difference struct {
	fact, before, after string
}

// differences lists what changed from the facts the record held to the ones
// just read. A fact the record did not hold yet is no difference.
func differences(held, read Facts) []difference {
	var found []difference
	compare := func(fact, before, after string) {
		if before != "" && before != after {
			found = append(found, difference{fact, before, after})
		}
	}
	compare("host name", held.HostName, read.HostName)
	compare("system", strings.TrimSpace(held.Distribution+" "+held.Version), strings.TrimSpace(read.Distribution+" "+read.Version))
	compare("kernel", held.Kernel, read.Kernel)
	compare("time zone", held.TimeZone, read.TimeZone)
	compare("products", productsText(held.Products), productsText(read.Products))
	if read.Settings != nil {
		compare("time servers", held.Settings.timeServersText(), read.Settings.timeServersText())
		compare("console", held.Settings.ConsoleText(), read.Settings.ConsoleText())
		compare("DNS resolvers", held.Settings.resolversText(), read.Settings.resolversText())
	}
	found = append(found, userDifferences(held.Users, read.Users)...)
	found = append(found, packageDifferences(held.Packages, read.Packages)...)
	found = append(found, networkDifferences(held.Network, read.Network)...)
	if held.BootID != "" && held.BootID != read.BootID {
		found = append(found, difference{"restart",
			"started " + held.StartedAt.UTC().Format(time.RFC3339), "started " + read.StartedAt.UTC().Format(time.RFC3339)})
	}
	return found
}

// keptUsers returns the people whose accounts Lanvoy keeps on machine, by
// the user name each has there.
func keptUsers(ctx context.Context, tx pgx.Tx, machine int64) (map[string]int64, error) {
	rows, err := tx.Query(ctx, "SELECT coalesce(held_as, username), person_id FROM live.machine_accounts WHERE machine_id = $1", machine)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var username string
		var person int64
		if err := rows.Scan(&username, &person); err != nil {
			return nil, err
		}
		out[username] = person
	}
	return out, rows.Err()
}
