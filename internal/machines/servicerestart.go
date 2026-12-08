package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// RestartServiceKind restarts a system service on a machine, as
// design/features/services.md describes: the service stopping is what the
// engineer chose, so the change is risky only when other units stop with it.
const RestartServiceKind = "restart-service"

const (
	// restartServiceWait bounds how long systemctl restart may take.
	restartServiceWait = 3 * time.Minute
	// defaultServiceSettle is how long a restarted daemon must keep running.
	defaultServiceSettle = 5 * time.Second
	// serviceLogLines is how many of its latest log lines a failed restart
	// reports.
	serviceLogLines = 20
)

// anyUnitName is a unit's name of any type, as systemd forms them.
var anyUnitName = regexp.MustCompile(`^[A-Za-z0-9:_.\\@-]+\.[a-z]+$`)

// reachedThrough are the units Lanvoy reaches a machine through.
var reachedThrough = []string{"ssh.service", "sshd.service", "systemd-networkd.service", "NetworkManager.service"}

// RestartServiceParameters name the machine and the unit, with the running
// units that systemd restarts along with it, as the preview found them, so a
// retry after a failure that stopped them keeps to the preview.
type RestartServiceParameters struct {
	Machine int64    `json:"machine"`
	Unit    string   `json:"unit"`
	With    []string `json:"with"`
}

// RestartServiceParametersFor returns the parameters that restart a unit
// from a machine's last read, with the running units that would restart
// along with it now.
func (s *Service) RestartServiceParametersFor(ctx context.Context, machine int64, unit string) (RestartServiceParameters, error) {
	m, err := s.operable(ctx, machine, true)
	if err != nil {
		return RestartServiceParameters{}, err
	}
	if _, err := restartable(m, unit); err != nil {
		return RestartServiceParameters{}, err
	}
	with, err := s.restartsWith(ctx, m, unit)
	if err != nil {
		return RestartServiceParameters{}, err
	}
	return RestartServiceParameters{Machine: machine, Unit: unit, With: with}, nil
}

// restartable returns the unit a machine's last read found, if Lanvoy
// offers to restart it.
func restartable(m Machine, unit string) (SystemService, error) {
	u, ok := m.Services.Unit(unit)
	switch {
	case !ok:
		return SystemService{}, fmt.Errorf("%s has no service %s among those Lanvoy read last", m.HostName, unit)
	case u.State() == ServiceSkipped:
		return SystemService{}, fmt.Errorf("systemd skipped %s on %s, since its conditions are not met; restarting it would skip it again", unit, m.HostName)
	case !u.Restartable():
		return SystemService{}, fmt.Errorf("%s on %s is a job that runs once, and it did not fail", unit, m.HostName)
	}
	return u, nil
}

// restartsWithScript prints each unit that requires the unit on its input,
// is bound to it or is part of it, as systemctl shows it, one per line.
const restartsWithScript = `IFS= read -r unit
systemctl show "$unit" -p RequiredBy -p BoundBy -p ConsistsOf | cut -d= -f2- | tr " " "\n" | grep . | sort -u |
while IFS= read -r other; do
  systemctl show "$other" -p Id -p Type -p ActiveState -p SubState | tr "\n" " "
  echo
done`

// restartsWith reads the units that systemd restarts along with a unit and
// that run now: those that require it, are bound to it or are part of it,
// but jobs that ran once and stay active, which only run again.
func (s *Service) restartsWith(ctx context.Context, m Machine, unit string) ([]string, error) {
	out, err := s.runAsLanvoy(ctx, m, restartsWithScript, []byte(unit+"\n"))
	if err != nil {
		return nil, fmt.Errorf("read what restarts along with %s: %w", unit, err)
	}
	with := []string{}
	for line := range strings.Lines(string(out)) {
		p := map[string]string{}
		for field := range strings.FieldsSeq(line) {
			if k, v, ok := strings.Cut(field, "="); ok {
				p[k] = v
			}
		}
		if p["Id"] == "" || p["ActiveState"] != "active" && p["ActiveState"] != "reloading" || p["Type"] == "oneshot" {
			continue
		}
		with = append(with, p["Id"])
	}
	slices.Sort(with)
	return with, nil
}

func (s *Service) restartServiceAction(raw json.RawMessage) (changes.Action, error) {
	var p RestartServiceParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	switch {
	case p.Machine == 0:
		return nil, errors.New("restarting a service needs a machine")
	case !unitName.MatchString(p.Unit):
		return nil, fmt.Errorf("%q is not a service unit's name", p.Unit)
	}
	for _, w := range p.With {
		if !anyUnitName.MatchString(w) {
			return nil, fmt.Errorf("%q is not a unit's name", w)
		}
	}
	return &restartService{s: s, p: p}, nil
}

type restartService struct {
	s *Service
	p RestartServiceParameters
}

func (a *restartService) Targets() []string { return []string{machineTarget(a.p.Machine)} }

// ScopeTargets: a system service is a workload, which a scope on its
// machine at any level covers.
func (a *restartService) ScopeTargets() []string {
	return []string{fmt.Sprintf("workloads:%d", a.p.Machine)}
}

func (a *restartService) Access() bool { return false }

func (a *restartService) Steps(ctx context.Context) ([]changes.Step, error) {
	m, err := a.s.operable(ctx, a.p.Machine, true)
	if err != nil {
		return nil, err
	}
	u, err := restartable(m, a.p.Unit)
	if err != nil {
		return nil, err
	}
	return []changes.Step{&restartServiceStep{s: a.s, m: m, u: u, with: a.p.With}}, nil
}

// restartServiceStep restarts a unit, then checks a daemon is still running
// a few seconds later, or a job ran to its end.
type restartServiceStep struct {
	s    *Service
	m    Machine
	u    SystemService
	with []string
	// restarts is how often systemd had restarted the daemon on its own
	// right after Lanvoy restarted it.
	restarts string
}

func (st *restartServiceStep) Name() string {
	var name string
	if st.u.Daemon() {
		name = fmt.Sprintf("Restart %s on %s and check it is still running %s later",
			st.u.Unit, st.m.HostName, secondsText(defaultServiceSettle))
	} else {
		name = fmt.Sprintf("Run %s on %s again, a job that runs once and failed, and check it ends successfully", st.u.Unit, st.m.HostName)
	}
	if slices.Contains(reachedThrough, st.u.Unit) {
		name += fmt.Sprintf("; Lanvoy reaches %s through it, so the step fails if Lanvoy cannot reach %s afterwards", st.m.HostName, st.m.HostName)
	}
	return name
}

// secondsText says a duration in whole seconds.
func secondsText(d time.Duration) string {
	n := int(d.Round(time.Second) / time.Second)
	if n == 1 {
		return "1 second"
	}
	return strconv.Itoa(n) + " seconds"
}

// Effects: the unit itself stopping is what the engineer chose; the units
// that restart along with it stop too, which makes the change risky.
func (st *restartServiceStep) Effects() changes.Effects {
	e := changes.Effects{Undoable: true}
	for _, w := range st.with {
		e.Stops = append(e.Stops, w+", which systemd restarts along with "+st.u.Unit)
	}
	return e
}

// Done: a restart leaves nothing to tell it by, so a retry restarts again.
func (st *restartServiceStep) Done(context.Context) (bool, error) { return false, nil }

// restartScript restarts the unit on its input, as root, waiting until it
// started, then prints how often systemd has restarted it on its own since.
// It holds no single quote.
const restartScript = `IFS= read -r unit
systemctl restart "$unit" || exit
systemctl show "$unit" -p NRestarts --value`

func (st *restartServiceStep) Do(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, restartServiceWait)
	defer cancel()
	out, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, restartScript), []byte(st.u.Unit+"\n"))
	if err != nil {
		return st.failure(context.WithoutCancel(ctx), fmt.Sprintf("restarting it failed: %v", err))
	}
	st.restarts = strings.TrimSpace(string(out))
	return nil
}

// unitStateScript prints the state of the unit on its input. It holds no
// single quote.
const unitStateScript = `IFS= read -r unit
systemctl show "$unit" -p ActiveState -p SubState -p Result -p NRestarts`

// unitLogScript prints the latest lines of the unit's log, as root, from
// the unit and the number of lines on its input. It holds no single quote.
const unitLogScript = `IFS= read -r unit
IFS= read -r lines
journalctl -u "$unit" -n "$lines" -o short-iso --no-pager`

// Check waits, then reads the unit: a daemon must be active, and systemd
// must not have restarted it on its own since; a job must have ended well.
// The machine must answer, which also proves Lanvoy still reaches it.
func (st *restartServiceStep) Check(ctx context.Context) error {
	if st.u.Daemon() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(st.s.serviceSettle):
		}
	}
	out, err := st.s.runAsLanvoy(ctx, st.m, unitStateScript, []byte(st.u.Unit+"\n"))
	if err != nil {
		return fmt.Errorf("after restarting %s, Lanvoy cannot reach %s: %w", st.u.Unit, st.m.HostName, err)
	}
	state := map[string]string{}
	for line := range strings.Lines(string(out)) {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			state[k] = v
		}
	}
	switch {
	case st.u.Daemon() && state["ActiveState"] != "active":
		return st.failure(ctx, fmt.Sprintf("it is %s (%s) %s after its restart", state["ActiveState"], state["Result"], secondsText(defaultServiceSettle)))
	case st.u.Daemon() && st.restarts != "" && state["NRestarts"] != st.restarts:
		return st.failure(ctx, fmt.Sprintf("it stopped and systemd started it again within %s of its restart", secondsText(defaultServiceSettle)))
	case !st.u.Daemon() && (state["ActiveState"] == "failed" || state["Result"] != "success"):
		return st.failure(ctx, fmt.Sprintf("it ended with %s", state["Result"]))
	}
	st.s.refreshServices(ctx, st.m)
	return nil
}

// failure says why the restart failed, with the unit's latest log lines, and
// reads the machine's services again, so its page and flags show the unit as
// it is.
func (st *restartServiceStep) failure(ctx context.Context, why string) error {
	defer st.s.refreshServices(ctx, st.m)
	text := fmt.Sprintf("%s on %s: %s", st.u.Unit, st.m.HostName, why)
	out, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, unitLogScript), fmt.Appendf(nil, "%s\n%d\n", st.u.Unit, serviceLogLines))
	if err != nil {
		return fmt.Errorf("%s; its log could not be read: %w", text, err)
	}
	if lines := strings.TrimRight(string(out), "\n"); lines != "" {
		text += "; its latest log lines:\n" + lines
	}
	return errors.New(text)
}

// refreshServices reads a machine's services now and records them, with
// their flags, so a change's result shows before the next read.
func (s *Service) refreshServices(ctx context.Context, m Machine) {
	out, err := s.runAsLanvoy(ctx, m, readServicesShell, nil)
	if err != nil {
		return
	}
	var state string
	var lines []string
	read := false
	for line := range strings.Lines(string(out)) {
		key, value, _ := strings.Cut(strings.TrimRight(line, "\n"), "=")
		switch key {
		case "service_state":
			state = value
		case "service":
			lines = append(lines, value)
		case "services_read":
			read = value == "yes"
		}
	}
	if !read {
		return
	}
	services := parseServices(state, lines)
	if _, err := s.db.Exec(ctx, "UPDATE live.machines SET services = $2 WHERE id = $1", m.ID, services); err != nil {
		return
	}
	s.flagServices(ctx, m, services)
	s.notify(m.ID)
}
