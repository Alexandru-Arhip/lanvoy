package machines

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/ipmi"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/redfish"
)

// Reading management interfaces, as design/architecture.md sets it: the
// power and the health each round; the hardware, the firmware and the
// sensors every hour, and after a change of Lanvoy's, since a full read
// takes dozens of requests, which some interfaces answer slowly.
const (
	// HardwareInterval is how often the full read comes.
	HardwareInterval = time.Hour

	// hardwareRetry is how soon a full read that failed is tried again.
	hardwareRetry = 5 * time.Minute

	// hardwareTimeout bounds one full read.
	hardwareTimeout = 3 * time.Minute
)

// observeInterface reads a machine's management interface: its power and
// health, and, beside the round, its hardware when due.
func (s *Service) observeInterface(ctx context.Context, id int64) error {
	m, err := s.Machine(ctx, id)
	if err != nil {
		return err
	}
	if m.Management == nil {
		return nil
	}
	state, readErr := s.readState(ctx, m)
	if ctx.Err() != nil {
		return nil
	}
	if err := s.recordState(ctx, m, state, readErr); err != nil {
		return err
	}
	if errors.Is(readErr, redfish.ErrCertificateChanged) {
		_ = s.flagCertificate(ctx, m)
	}
	if answered := (*identityError)(nil); errors.As(readErr, &answered) || readErr == nil && m.Management.AnsweredUUID != "" {
		s.flagIdentity(ctx, id)
	}
	if readErr != nil {
		return nil
	}
	s.keepAsset(ctx, m)
	i := m.Management
	// Over IPMI, each round reads every sensor already, so a change of
	// health needs no full read.
	due := i.Hardware == nil || s.now().Sub(i.HardwareReadAt) >= HardwareInterval ||
		i.Protocol == Redfish && state.Health != i.State.Health
	if tried, ok := s.hardwareTried.Load(id); ok && s.now().Sub(tried.(time.Time)) < hardwareRetry && i.HardwareError != "" {
		due = false
	}
	if due {
		s.readHardwareLater(ctx, id)
	}
	return s.flagHardware(ctx, id)
}

// readState reads the power and the health, within the read timeout, and
// checks that the interface still manages the machine connected.
func (s *Service) readState(ctx context.Context, m Machine) (management.State, error) {
	ctx, cancel := context.WithTimeout(ctx, s.readTimeout)
	defer cancel()
	client, err := s.dialInterface(ctx, m.Management)
	if err != nil {
		return management.State{}, err
	}
	defer client.Close()
	state, err := client.State(ctx)
	if err == nil && state.UUID != m.Management.UUID {
		err = &identityError{what: "system", address: m.Management.Address, uuid: state.UUID}
	}
	return state, err
}

// settled reports whether a power state is on or off, not on the way.
func settled(power string) bool {
	return power == management.PowerOn || power == management.PowerOff
}

// recordState records a round's read of the interface: its power and
// health, or one more missed read. Power switched outside Lanvoy is an
// outside change; while a change holds the machine, it is the change's
// doing. A power state on its way between on and off is not kept.
func (s *Service) recordState(ctx context.Context, m Machine, state management.State, readErr error) error {
	defer s.notify(m.ID)
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var power string
		var reachable, changing bool
		var missed int
		if err := tx.QueryRow(ctx, `
			SELECT power, reachable, missed_reads, EXISTS (SELECT FROM engine.locks WHERE target = $3)
			FROM live.machine_interfaces WHERE machine_id = $1 AND protocol = $2 FOR UPDATE`,
			m.ID, m.Management.Protocol, machineTarget(m.ID)).Scan(&power, &reachable, &missed, &changing); err != nil {
			return err
		}
		if readErr == nil {
			if settled(state.Power) {
				if !changing && settled(power) && power != state.Power {
					if _, err := tx.Exec(ctx, `
						INSERT INTO history.outside_changes (machine_id, fact, before, after)
						VALUES ($1, 'power', $2, $3)`, m.ID, strings.ToLower(power), strings.ToLower(state.Power)); err != nil {
						return err
					}
				}
				power = state.Power
			}
			if _, err := tx.Exec(ctx, `
				UPDATE live.machine_interfaces
				SET read_at = $3, power = $4, health = $5, reachable = true, missed_reads = 0, read_error = '', answered_uuid = NULL
				WHERE machine_id = $1 AND protocol = $2`,
				m.ID, m.Management.Protocol, s.now(), power, string(state.Health)); err != nil {
				return err
			}
			// Over IPMI, the round's sensors are the ones to show and flag.
			if m.Management.Protocol == IPMI {
				sensors := state.Sensors
				if sensors == nil {
					sensors = []management.Sensor{}
				}
				if _, err := tx.Exec(ctx, `
					UPDATE live.machine_interfaces SET hardware = jsonb_set(hardware, '{sensors}', $2)
					WHERE machine_id = $1 AND hardware IS NOT NULL`, m.ID, sensors); err != nil {
					return err
				}
			}
			if !reachable {
				return recordReachability(ctx, tx, m.ID, "interface regained", "")
			}
			return nil
		}
		missed++
		// A certificate Lanvoy does not trust is no passing failure: the
		// interface counts as unreachable at once.
		untrusted := errors.Is(readErr, redfish.ErrCertificateChanged)
		stillReachable := reachable && missed < MissedReadsAllowed && !untrusted
		if _, err := tx.Exec(ctx, `
			UPDATE live.machine_interfaces SET missed_reads = $3, reachable = $4, read_error = $5
			WHERE machine_id = $1 AND protocol = $2`,
			m.ID, m.Management.Protocol, missed, stillReachable, readErr.Error()); err != nil {
			return err
		}
		// Through Lanvoy's own account, the interface tells another system:
		// an engineer confirms whether it is the same machine.
		if answered := (*identityError)(nil); errors.As(readErr, &answered) {
			if _, err := tx.Exec(ctx, "UPDATE live.machine_interfaces SET answered_uuid = $3 WHERE machine_id = $1 AND protocol = $2",
				m.ID, m.Management.Protocol, answered.uuid); err != nil {
				return err
			}
		}
		if reachable && !stillReachable {
			return recordReachability(ctx, tx, m.ID, "interface lost", readErr.Error())
		}
		return nil
	})
}

// readHardwareLater reads a machine's hardware beside the reads, one at a
// time per machine, so a slow interface delays no round.
func (s *Service) readHardwareLater(ctx context.Context, id int64) {
	if _, busy := s.hardwareBusy.LoadOrStore(id, true); busy {
		return
	}
	s.pendingWork.Go(func() {
		defer s.hardwareBusy.Delete(id)
		_ = s.readHardware(ctx, id)
	})
}

// readHardware reads and records a machine's hardware, firmware and sensors.
func (s *Service) readHardware(ctx context.Context, id int64) error {
	s.hardwareTried.Store(id, s.now())
	m, err := s.Machine(ctx, id)
	if err != nil || m.Management == nil {
		return err
	}
	var console ConsoleAccess
	var virtualMedia *bool
	read := func() (management.Hardware, management.State, error) {
		ctx, cancel := context.WithTimeout(ctx, hardwareTimeout)
		defer cancel()
		client, err := s.dialInterface(ctx, m.Management)
		if err != nil {
			return management.Hardware{}, management.State{}, err
		}
		defer client.Close()
		hw, state, err := client.Hardware(ctx)
		if err == nil && hw.UUID != m.Management.UUID {
			err = fmt.Errorf("another system answers at %s: system UUID %s", m.Management.Address, hw.UUID)
		}
		if err == nil {
			console = consoleAccess(client.Console(ctx))
			if offered, err := client.VirtualMedia(ctx); err == nil {
				virtualMedia = &offered
			}
		}
		return hw, state, err
	}
	hw, state, readErr := read()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	defer s.notify(id)
	if readErr != nil {
		_, err := s.db.Exec(ctx, "UPDATE live.machine_interfaces SET hardware_error = $3 WHERE machine_id = $1 AND protocol = $2",
			id, m.Management.Protocol, readErr.Error())
		return errors.Join(readErr, err)
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var held *management.Hardware
		var changing bool
		if err := tx.QueryRow(ctx, `
			SELECT hardware, EXISTS (SELECT FROM engine.locks WHERE target = $3)
			FROM live.machine_interfaces WHERE machine_id = $1 AND protocol = $2 FOR UPDATE`,
			id, m.Management.Protocol, machineTarget(id)).Scan(&held, &changing); err != nil {
			return err
		}
		if held != nil && !changing {
			for _, d := range hardwareDifferences(*held, hw) {
				if _, err := tx.Exec(ctx, `
					INSERT INTO history.outside_changes (machine_id, fact, before, after)
					VALUES ($1, $2, $3, $4)`, id, d.fact, d.before, d.after); err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE live.machine_interfaces SET hardware = $3, hardware_read_at = $4, hardware_error = '', health = $5,
			                                   console_note = $6, console_address = $7, virtual_media = $8
			WHERE machine_id = $1 AND protocol = $2`,
			id, m.Management.Protocol, hw, s.now(), string(state.Health), console.Note, console.Address, virtualMedia); err != nil {
			return err
		}
		// The interface tells the machine's maker and model.
		_, err := tx.Exec(ctx, `
			UPDATE live.machines SET maker = CASE WHEN $2 <> '' THEN $2 ELSE maker END, model = CASE WHEN $3 <> '' THEN $3 ELSE model END
			WHERE id = $1`, id, strings.TrimSpace(hw.Manufacturer), strings.TrimSpace(hw.Model))
		return err
	})
	if err != nil {
		return err
	}
	return s.flagHardware(ctx, id)
}

// consoleAccess is what a full read found of the console: where its
// serial-over-LAN answers, or why it is not offered.
func consoleAccess(address string, err error) ConsoleAccess {
	switch {
	case err == nil:
		return ConsoleAccess{Address: address}
	case errors.Is(err, redfish.ErrNoConsole):
		return ConsoleAccess{Note: strings.TrimPrefix(err.Error(), redfish.ErrNoConsole.Error()+": ")}
	case errors.Is(err, ipmi.ErrConsoleOff):
		return ConsoleAccess{Note: err.Error()}
	}
	return ConsoleAccess{Note: "Lanvoy could not read whether the interface offers serial-over-LAN: " + err.Error()}
}

// hardwareDifferences lists what changed in the hardware and firmware from
// one full read to the next: parts added or removed, and firmware versions.
// Sensors' readings are no change.
func hardwareDifferences(held, read management.Hardware) []difference {
	var found []difference
	compare := func(fact string, before, after []string) {
		if !slices.Equal(before, after) {
			found = append(found, difference{fact, listed(before), listed(after)})
		}
	}
	compare("processors", describe(held.Processors, processorText), describe(read.Processors, processorText))
	compare("memory", describe(held.Memory, moduleText), describe(read.Memory, moduleText))
	compare("disks", describe(held.Disks, diskText), describe(read.Disks, diskText))
	compare("network cards", describe(held.NetworkCards, cardText), describe(read.NetworkCards, cardText))
	versions := func(list []management.Firmware) map[string]string {
		m := make(map[string]string, len(list))
		for _, f := range list {
			m[f.Name] = f.Version
		}
		return m
	}
	before, after := versions(held.Firmware), versions(read.Firmware)
	names := make([]string, 0, len(before)+len(after))
	for name := range before {
		names = append(names, name)
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		if before[name] != after[name] {
			found = append(found, difference{"firmware " + name, orNone(before[name]), orNone(after[name])})
		}
	}
	return found
}

func describe[T any](parts []T, text func(T) string) []string {
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = text(p)
	}
	slices.Sort(out)
	return out
}

func listed(parts []string) string {
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, "; ")
}

func processorText(p management.Processor) string {
	return strings.TrimSpace(fmt.Sprintf("%s %s", p.Name, p.Model))
}

func moduleText(m management.Module) string {
	return fmt.Sprintf("%s %d MiB", m.Name, m.CapacityMiB)
}

func diskText(d management.Disk) string {
	return strings.Join(slices.DeleteFunc([]string{d.Name, d.Model, d.SerialNumber, fmt.Sprintf("%d bytes", d.CapacityBytes)},
		func(v string) bool { return v == "" }), " ")
}

func cardText(n management.NetworkCard) string {
	return strings.TrimSpace(n.Name + " " + n.MAC)
}

// hardwareFlag is the subject of a machine's hardware flag.
func hardwareFlag(machineID int64) string {
	return fmt.Sprintf("hardware:%d", machineID)
}

// flagHardware raises one flag per machine for its parts that are not
// healthy: to act on when one is critical, for attention when they warn.
// A system that reports trouble in no part Lanvoy reads is flagged as a
// whole.
func (s *Service) flagHardware(ctx context.Context, id int64) error {
	if s.flags == nil {
		return nil
	}
	m, err := s.Machine(ctx, id)
	if err != nil || m.Management == nil {
		return err
	}
	var troubles []management.Trouble
	if m.Management.Hardware != nil {
		troubles = m.Management.Hardware.Troubles()
	}
	if health := m.Management.State.Health; len(troubles) == 0 && (health == management.Warning || health == management.Critical) {
		troubles = []management.Trouble{{Part: "the system", Health: health}}
	}
	if len(troubles) == 0 {
		return s.flags.Clear(ctx, hardwareFlag(id))
	}
	level, parts := flags.Attention, make([]string, len(troubles))
	for i, t := range troubles {
		if t.Health == management.Critical {
			level = flags.ActNow
		}
		parts[i] = fmt.Sprintf("%s (%s)", t.Part, strings.ToLower(string(t.Health)))
	}
	return s.flags.Raise(ctx, hardwareFlag(id), level, fmt.Sprintf(
		"%s's management interface reports trouble: %s.", m.HostName, strings.Join(parts, "; ")))
}
