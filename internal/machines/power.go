package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// The power actions of design/features/bare-metal.md. Restarting is
// RestartKind, which goes through a machine's management interface where it
// cannot go through its operating system.
const (
	// PowerOnKind powers machines on.
	PowerOnKind = "power-on-machines"
	// ShutDownKind shuts machines down cleanly.
	ShutDownKind = "shut-down-machines"
	// ForceOffKind cuts machines' power.
	ForceOffKind = "force-off-machines"

	// powerTimeout is how long a machine may take to switch its power, and
	// to come up: a server's own checks at start can take minutes.
	powerTimeout = 10 * time.Minute
)

// PowerParameters name the machines, switched one at a time.
type PowerParameters struct {
	Machines []int64 `json:"machines"`
}

func (s *Service) powerOnAction(raw json.RawMessage) (changes.Action, error) {
	p, err := powerParameters(raw)
	if err != nil {
		return nil, err
	}
	return &powerOn{s: s, p: p}, nil
}

func (s *Service) shutDownAction(raw json.RawMessage) (changes.Action, error) {
	p, err := powerParameters(raw)
	if err != nil {
		return nil, err
	}
	return &powerOff{s: s, p: p, force: false}, nil
}

func (s *Service) forceOffAction(raw json.RawMessage) (changes.Action, error) {
	p, err := powerParameters(raw)
	if err != nil {
		return nil, err
	}
	return &powerOff{s: s, p: p, force: true}, nil
}

func powerParameters(raw json.RawMessage) (PowerParameters, error) {
	var p PowerParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return PowerParameters{}, err
	}
	return p, checkMachines(p.Machines)
}

// switchable returns a machine whose power Lanvoy can switch now: through a
// management interface that answers, as design/features/bare-metal.md says.
// Any machine with one qualifies, an observed one too.
func (s *Service) switchable(ctx context.Context, id int64) (Machine, error) {
	m, err := s.Machine(ctx, id)
	if err != nil {
		return Machine{}, err
	}
	if m.Management == nil {
		return Machine{}, fmt.Errorf("%s has no management interface; connect one first", m.HostName)
	}
	if !m.Management.Reachable {
		return Machine{}, fmt.Errorf("%s's management interface has been unreachable since %s (%s); actions through it wait until it answers",
			m.HostName, m.Management.ReadAt.Format(time.RFC3339), m.Management.ReadError)
	}
	return m, nil
}

// throughOS reports whether Lanvoy shuts a machine down or restarts it
// through its operating system: one it reaches over SSH, adopted or built.
func throughOS(m Machine) bool {
	return m.OSReached && m.Reachable && m.State != Observed
}

// everything says what stops on a machine whose power goes off.
func everything(m Machine, how string) string {
	what := "everything running on " + m.HostName
	if slices.ContainsFunc(m.Products, func(p Product) bool { return p.Name == "Proxmox VE" }) {
		what += ", its guests among them"
	}
	return what + how
}

type powerOn struct {
	s *Service
	p PowerParameters
}

func (a *powerOn) Targets() []string { return machineTargets(a.p.Machines) }

func (a *powerOn) Access() bool { return false }

func (a *powerOn) Steps(ctx context.Context) ([]changes.Step, error) {
	steps := make([]changes.Step, 0, len(a.p.Machines))
	for _, id := range a.p.Machines {
		// A guest starts through its cluster.
		if step, guest, err := a.s.guestPowerStep(ctx, id, proxmox.Start); guest {
			if err != nil {
				return nil, err
			}
			steps = append(steps, step)
			continue
		}
		m, err := a.s.switchable(ctx, id)
		if err != nil {
			return nil, err
		}
		steps = append(steps, &powerOnStep{s: a.s, m: m})
	}
	return steps, nil
}

// Undo: shutting the machines down again, approved as such.
func (a *powerOn) Undo() (string, any) {
	return ShutDownKind, a.p
}

type powerOff struct {
	s     *Service
	p     PowerParameters
	force bool
}

func (a *powerOff) Targets() []string { return machineTargets(a.p.Machines) }

func (a *powerOff) Access() bool { return false }

func (a *powerOff) Steps(ctx context.Context) ([]changes.Step, error) {
	steps := make([]changes.Step, 0, len(a.p.Machines))
	for _, id := range a.p.Machines {
		action := proxmox.Shutdown
		if a.force {
			action = proxmox.Stop
		}
		if step, guest, err := a.s.guestPowerStep(ctx, id, action); guest {
			if err != nil {
				return nil, err
			}
			steps = append(steps, step)
			continue
		}
		m, err := a.s.switchable(ctx, id)
		if err != nil {
			return nil, err
		}
		if a.force {
			steps = append(steps, &forceOffStep{s: a.s, m: m})
		} else {
			steps = append(steps, &shutDownStep{s: a.s, m: m, throughOS: throughOS(m)})
		}
	}
	return steps, nil
}

// power reads the power state through the machine's interface.
func (s *Service) power(ctx context.Context, m Machine) (string, error) {
	state, err := s.readState(ctx, m)
	return state.Power, err
}

// switchPower asks the machine's interface to switch its power.
func (s *Service) switchPower(ctx context.Context, m Machine, command powerCommand) error {
	client, err := s.dialInterface(ctx, m.Management)
	if err != nil {
		return err
	}
	defer client.Close()
	return client.Switch(ctx, command)
}

// waitFor polls until done reports true, within the power timeout; on
// timeout it returns late's error.
func (s *Service) waitFor(ctx context.Context, done func(context.Context) bool, late func() error) error {
	ctx, cancel := context.WithTimeout(ctx, s.powerTimeout)
	defer cancel()
	for {
		if done(ctx) {
			return nil
		}
		select {
		case <-ctx.Done():
			return late()
		case <-time.After(s.powerPoll):
		}
	}
}

// powerIs returns a check that the interface reports the power as want.
func (s *Service) powerIs(m Machine, want string) func(context.Context) bool {
	return func(ctx context.Context) bool {
		power, err := s.power(ctx, m)
		return err == nil && power == want
	}
}

// settlePower records the power a step of Lanvoy's left, and reads the
// hardware again, as after any change of Lanvoy's; the machine is still held,
// so neither is an outside change.
func (s *Service) settlePower(ctx context.Context, m Machine) error {
	state, err := s.readState(ctx, m)
	if err != nil {
		return err
	}
	if err := s.recordState(ctx, m, state, nil); err != nil {
		return err
	}
	_ = s.readHardware(ctx, m.ID)
	return nil
}

// powerOnStep powers a machine on and waits until it is up: until its
// operating system answers, where Lanvoy reaches one, or else until the
// interface reports the power on.
type powerOnStep struct {
	s *Service
	m Machine
}

func (st *powerOnStep) Name() string {
	if st.m.OSReached {
		return fmt.Sprintf("Power on %s through its management interface, and wait until its operating system answers", st.m.HostName)
	}
	return fmt.Sprintf("Power on %s through its management interface, and wait until it reports the power on", st.m.HostName)
}

// Effects: nothing stops, and shutting down undoes it.
func (st *powerOnStep) Effects() changes.Effects {
	return changes.Effects{Undoable: true}
}

func (st *powerOnStep) Done(ctx context.Context) (bool, error) {
	power, err := st.s.power(ctx, st.m)
	return power == management.PowerOn, err
}

func (st *powerOnStep) Do(ctx context.Context) error {
	if err := st.s.switchPower(ctx, st.m, powerUp); err != nil {
		return err
	}
	if !st.m.OSReached {
		return st.s.waitFor(ctx, st.s.powerIs(st.m, management.PowerOn), func() error {
			return fmt.Errorf("%s's management interface did not report the power on within %s", st.m.HostName, st.s.powerTimeout)
		})
	}
	return st.s.waitFor(ctx, func(ctx context.Context) bool {
		_, err := st.s.readNow(ctx, st.m)
		return err == nil
	}, func() error {
		return fmt.Errorf("%s's operating system did not answer within %s of powering on; reach it through its console", st.m.HostName, st.s.powerTimeout)
	})
}

// Check records the power and, where Lanvoy reaches the operating system,
// the new start, so neither is an outside change.
func (st *powerOnStep) Check(ctx context.Context) error {
	if st.m.OSReached {
		if err := st.s.recordStart(ctx, st.m); err != nil {
			return err
		}
	}
	return st.s.settlePower(ctx, st.m)
}

// recordStart records when a machine started, as its operating system reads
// it.
func (s *Service) recordStart(ctx context.Context, m Machine) error {
	facts, err := s.readNow(ctx, m)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, "UPDATE live.machines SET boot_id = $2, started_at = $3, kernel = $4 WHERE id = $1",
		m.ID, facts.BootID, facts.StartedAt, facts.Kernel)
	return err
}

// shutDownStep shuts a machine down cleanly: through its operating system
// where Lanvoy acts on it, otherwise by pressing its power button through
// the interface, which the operating system answers if it listens. It never
// goes on to cut the power.
type shutDownStep struct {
	s         *Service
	m         Machine
	throughOS bool
}

func (st *shutDownStep) Name() string {
	if st.throughOS {
		return fmt.Sprintf("Shut down %s through its operating system, and wait until its management interface reports the power off", st.m.HostName)
	}
	return fmt.Sprintf("Shut down %s by pressing its power button through its management interface, and wait until it reports the power off", st.m.HostName)
}

func (st *shutDownStep) Effects() changes.Effects {
	return changes.Effects{Stops: []string{everything(st.m, "")}}
}

func (st *shutDownStep) Done(ctx context.Context) (bool, error) {
	power, err := st.s.power(ctx, st.m)
	return power == management.PowerOff, err
}

// poweroffScript has systemd shut the machine down without waiting for it.
const poweroffScript = "sudo -n systemctl poweroff --no-block"

func (st *shutDownStep) Do(ctx context.Context) error {
	if st.throughOS {
		// SSH may stop before the command's status leaves, as the machine
		// goes down; the power, read after, tells then.
		var missing *ssh.ExitMissingError
		if _, err := st.s.runAsLanvoy(ctx, st.m, poweroffScript, nil); err != nil && !errors.As(err, &missing) {
			return fmt.Errorf("ask %s's operating system to shut down: %w", st.m.HostName, err)
		}
	} else if err := st.s.switchPower(ctx, st.m, powerButton); err != nil {
		return err
	}
	return st.s.waitFor(ctx, st.s.powerIs(st.m, management.PowerOff), func() error {
		return fmt.Errorf("%s still had power %s after it was asked to shut down; Lanvoy never forces it off on its own: force it off if it hangs",
			st.m.HostName, st.s.powerTimeout)
	})
}

func (st *shutDownStep) Check(ctx context.Context) error {
	return st.s.settlePower(ctx, st.m)
}

// forceOffStep cuts a machine's power through its interface.
type forceOffStep struct {
	s *Service
	m Machine
}

func (st *forceOffStep) Name() string {
	return fmt.Sprintf("Force %s off through its management interface, cutting its power", st.m.HostName)
}

func (st *forceOffStep) Effects() changes.Effects {
	return changes.Effects{Stops: []string{everything(st.m, ", without shutting down: unsaved data may be lost")}}
}

func (st *forceOffStep) Done(ctx context.Context) (bool, error) {
	power, err := st.s.power(ctx, st.m)
	return power == management.PowerOff, err
}

func (st *forceOffStep) Do(ctx context.Context) error {
	if err := st.s.switchPower(ctx, st.m, forceOff); err != nil {
		return err
	}
	return st.s.waitFor(ctx, st.s.powerIs(st.m, management.PowerOff), func() error {
		return fmt.Errorf("%s's management interface did not report the power off within %s", st.m.HostName, st.s.powerTimeout)
	})
}

func (st *forceOffStep) Check(ctx context.Context) error {
	return st.s.settlePower(ctx, st.m)
}

// interfaceRestartStep restarts a machine cleanly through its interface,
// for a machine Lanvoy does not act on through its operating system. Without
// an operating system to ask, Lanvoy can confirm only that the interface took
// the restart and reports the power on. IPMI has no clean restart, only ones
// that cut the power, so over IPMI Lanvoy presses the power button, waits
// until the power is off, and powers the machine on.
type interfaceRestartStep struct {
	s *Service
	m Machine
}

func (st *interfaceRestartStep) Name() string {
	if st.m.Management.Protocol == IPMI {
		return fmt.Sprintf("Restart %s through its management interface: press its power button, wait until it reports the power off, "+
			"then power it on and wait until it reports the power on", st.m.HostName)
	}
	return fmt.Sprintf("Restart %s cleanly through its management interface, and wait until it reports the power on", st.m.HostName)
}

func (st *interfaceRestartStep) Effects() changes.Effects {
	return changes.Effects{Stops: []string{everything(st.m, ", briefly")}}
}

// Done: a restart is done only by restarting.
func (st *interfaceRestartStep) Done(context.Context) (bool, error) { return false, nil }

func (st *interfaceRestartStep) Do(ctx context.Context) error {
	power, err := st.s.power(ctx, st.m)
	if err != nil {
		return err
	}
	if power != management.PowerOn {
		return fmt.Errorf("%s is not on; power it on in place of restarting it", st.m.HostName)
	}
	if st.m.Management.Protocol == IPMI {
		if err := st.s.switchPower(ctx, st.m, powerButton); err != nil {
			return err
		}
		if err := st.s.waitFor(ctx, st.s.powerIs(st.m, management.PowerOff), func() error {
			return fmt.Errorf("%s still had power %s after its power button was pressed, so it was not restarted; "+
				"Lanvoy never forces it off on its own: force it off and power it on if it hangs", st.m.HostName, st.s.powerTimeout)
		}); err != nil {
			return err
		}
		if err := st.s.switchPower(ctx, st.m, powerUp); err != nil {
			return fmt.Errorf("power %s on again after it shut down: %w", st.m.HostName, err)
		}
	} else if err := st.s.switchPower(ctx, st.m, cleanRestart); err != nil {
		return err
	}
	return st.s.waitFor(ctx, st.s.powerIs(st.m, management.PowerOn), func() error {
		return fmt.Errorf("%s's management interface did not report the power on within %s of the restart", st.m.HostName, st.s.powerTimeout)
	})
}

func (st *interfaceRestartStep) Check(ctx context.Context) error {
	return st.s.settlePower(ctx, st.m)
}
