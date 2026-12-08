package machines

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// SystemServices is what a read found of a machine's system services, as
// design/features/services.md describes them: its daemons, and every unit
// that failed.
type SystemServices struct {
	// State is the system's, as systemctl is-system-running tells it:
	// initializing or starting while it boots, then running, or degraded
	// once a unit failed.
	State string `json:"state"`
	// Units are those that need attention first, then the rest by name.
	Units []SystemService `json:"units"`
}

// SystemService is a systemd service unit, as systemctl shows it.
type SystemService struct {
	Unit        string `json:"unit"`
	Description string `json:"description"`
	// Type is how it starts: simple, exec, forking, notify, idle, dbus or
	// oneshot, a job that runs once.
	Type string `json:"type"`
	// Active and Sub are its state: active, reloading, inactive, failed,
	// activating or deactivating, with its finer state, such as running,
	// exited or dead.
	Active string `json:"active"`
	Sub    string `json:"sub"`
	// UnitFile says whether it starts at boot: enabled or enabled-runtime;
	// disabled; masked; static and the like, when another unit pulls it in.
	UnitFile string `json:"unitFile"`
	// Skipped: systemd did not start it, since its conditions were not
	// met, as a daemon for hardware a virtual machine lacks.
	Skipped bool `json:"skipped"`
	// Result is how it last ended: success, exit-code, signal, core-dump,
	// timeout, watchdog, start-limit-hit or the like.
	Result string `json:"result"`
	// Ended: a daemon that starts at boot ran since and ended on its own,
	// as cloud-init's does once the machine is set up, which its journal
	// tells from one stopped by hand. Read for those stopped alone.
	Ended bool `json:"ended"`
	// Unwanted: enabled, yet no running unit wants or requires it, as a
	// daemon enabled for a firewall that is not installed. Read for those
	// stopped alone.
	Unwanted bool `json:"unwanted"`
}

// The states Lanvoy shows a service in.
const (
	ServiceRunning  = "running"
	ServiceStarting = "starting"
	ServiceStopping = "stopping"
	ServiceStopped  = "stopped"
	ServiceEnded    = "ended"
	ServiceFailed   = "failed"
	ServiceSkipped  = "skipped"
)

// State is the service's state, as Lanvoy shows it.
func (u SystemService) State() string {
	switch u.Active {
	case "failed":
		return ServiceFailed
	case "activating":
		return ServiceStarting
	case "deactivating":
		return ServiceStopping
	case "active", "reloading":
		return ServiceRunning
	}
	switch {
	case u.Skipped:
		return ServiceSkipped
	case u.Ended:
		return ServiceEnded
	}
	return ServiceStopped
}

// Daemon reports whether the unit keeps running, as opposed to a job that
// runs once.
func (u SystemService) Daemon() bool { return u.Type != "oneshot" }

// Enabled reports whether it starts at boot.
func (u SystemService) Enabled() bool {
	return u.UnitFile == "enabled" || u.UnitFile == "enabled-runtime"
}

// AtBoot says whether it starts at boot, as people say it.
func (u SystemService) AtBoot() string {
	switch u.UnitFile {
	case "enabled", "enabled-runtime":
		if u.Unwanted {
			return "no: nothing that runs pulls it in"
		}
		return "yes"
	case "disabled":
		return "no"
	case "masked", "masked-runtime":
		return "no: it is masked"
	case "":
		return "unknown"
	}
	return "when another unit needs it"
}

// stoppedThoughEnabled reports a daemon that starts at boot, along with a
// unit that runs, but is not running, and was not skipped.
func (u SystemService) stoppedThoughEnabled() bool {
	return u.Daemon() && u.Enabled() && !u.Unwanted && u.State() == ServiceStopped
}

// needsAttention reports a unit shown first: failed, or a daemon stopped
// though it starts at boot.
func (u SystemService) needsAttention() bool {
	return u.State() == ServiceFailed || u.stoppedThoughEnabled()
}

// Restartable reports whether Lanvoy offers to restart it: any daemon but
// one systemd skipped, and a job that failed, which runs again.
func (u SystemService) Restartable() bool {
	if u.Daemon() {
		return u.State() != ServiceSkipped
	}
	return u.State() == ServiceFailed
}

// sessionUnit matches the units systemd runs for a person who is signed in,
// their service manager and its folder: they end with the person's last
// session, and fail when their account is removed while they are signed in.
var sessionUnit = regexp.MustCompile(`^user(-runtime-dir)?@[0-9]+\.service$`)

// kept reports whether a machine's services include the unit: a daemon
// that runs, starts, stops or starts at boot, or any unit that failed. The
// units of a person's sessions are none of the machine's.
func (u SystemService) kept() bool {
	if sessionUnit.MatchString(u.Unit) {
		return false
	}
	if u.Active == "failed" {
		return true
	}
	return u.Daemon() && (u.Active != "inactive" || u.Enabled())
}

// Unit returns the service called unit, if the read found it.
func (s *SystemServices) Unit(unit string) (SystemService, bool) {
	if s == nil {
		return SystemService{}, false
	}
	i := slices.IndexFunc(s.Units, func(u SystemService) bool { return u.Unit == unit })
	if i < 0 {
		return SystemService{}, false
	}
	return s.Units[i], true
}

// starting reports a system still starting or stopping, whose units are not
// yet, or no longer, where they belong.
func (s *SystemServices) starting() bool {
	switch s.State {
	case "initializing", "starting", "stopping":
		return true
	}
	return false
}

// unitName is a service unit's name as systemd forms them, which keeps it
// safe to quote in a script.
var unitName = regexp.MustCompile(`^[A-Za-z0-9:_.\\@-]+\.service$`)

// readServicesShell prints the system's state and every service unit,
// loaded or enabled, one per line: its name, type, state, finer state, unit
// file state, condition result, no only once systemd checked its conditions
// and they were not met, last result, whether it ended on its own, whether
// no running unit pulls it in, and description. Templates are left out;
// their instances are units of their own. For an enabled daemon that is
// stopped alone, it reads whether a running unit wants or requires it, and
// whether it ended on its own, from its journal for this boot: systemd's
// last line about it says it deactivated, with no line saying it was
// stopped after.
const readServicesShell = `if [ "$(id -u)" -eq 0 ]; then as_root=; else as_root="sudo -n"; fi
printf 'service_state=%s\n' "$(systemctl is-system-running 2>/dev/null)"
{
  systemctl list-units --type=service --all --no-legend --plain 2>/dev/null | awk '{print $1}'
  systemctl list-unit-files --type=service --state=enabled,enabled-runtime --no-legend 2>/dev/null | awk '{print $1}'
} | grep '\.service$' | grep -v '@\.service$' | sort -u |
  xargs -r -d '\n' systemctl show -p Id -p LoadState -p Type -p ActiveState -p SubState -p UnitFileState -p ConditionResult -p ConditionTimestampMonotonic -p Result -p Description -- 2>/dev/null |
  awk 'BEGIN {RS=""; FS="\n"} {
    split("", p)
    for (i = 1; i <= NF; i++) { k = substr($i, 1, index($i, "=") - 1); p[k] = substr($i, index($i, "=") + 1) }
    condition = (p["ConditionResult"] == "no" && p["ConditionTimestampMonotonic"] + 0 > 0) ? "no" : "yes"
    if (p["LoadState"] == "loaded") printf "%s|%s|%s|%s|%s|%s|%s|%s\n", p["Id"], p["Type"], p["ActiveState"], p["SubState"], p["UnitFileState"], condition, p["Result"], p["Description"]
  }' |
  while IFS='|' read -r id type active sub file condition result description; do
    ended=no
    unwanted=no
    case "$type|$active|$file|$condition|$result" in
      oneshot*) ;;
      *"|inactive|enabled|yes|success"|*"|inactive|enabled-runtime|yes|success")
        unwanted=yes
        for wanting in $(systemctl show "$id" -p WantedBy -p RequiredBy --value 2>/dev/null); do
          if systemctl is-active --quiet "$wanting" 2>/dev/null; then unwanted=no; break; fi
        done
        last=$($as_root journalctl -u "$id" -b -o cat --no-pager -n 50 2>/dev/null | grep -E '^Stopped |^Started |: Deactivated successfully\.$' | tail -n 1)
        case "$last" in *": Deactivated successfully.") ended=yes ;; esac ;;
    esac
    printf 'service=%s|%s|%s|%s|%s|%s|%s|%s|%s|%s\n' "$id" "$type" "$active" "$sub" "$file" "$condition" "$result" "$ended" "$unwanted" "$description"
  done
printf 'services_read=yes\n'
`

// parseService reads one line of readServicesShell; the description, last,
// may hold anything.
func parseService(line string) (SystemService, bool) {
	f := strings.SplitN(line, "|", 10)
	if len(f) != 10 || !unitName.MatchString(f[0]) {
		return SystemService{}, false
	}
	return SystemService{Unit: f[0], Type: f[1], Active: f[2], Sub: f[3], UnitFile: f[4], Skipped: f[5] == "no", Result: f[6],
		Ended: f[7] == "yes", Unwanted: f[8] == "yes", Description: f[9]}, true
}

// parseServices keeps a machine's daemons and failed units, those that need
// attention first, then by name.
func parseServices(state string, lines []string) *SystemServices {
	s := &SystemServices{State: state, Units: []SystemService{}}
	for _, line := range lines {
		if u, ok := parseService(line); ok && u.kept() {
			s.Units = append(s.Units, u)
		}
	}
	slices.SortFunc(s.Units, func(a, b SystemService) int {
		if a.needsAttention() != b.needsAttention() {
			if a.needsAttention() {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Unit, b.Unit)
	})
	return s
}

// serviceFlag is the subject of a unit's flag on a machine.
func serviceFlag(machine int64, unit string) string {
	return fmt.Sprintf("service:%d:%s", machine, unit)
}

// flagServices flags a machine's daemons that failed or stopped though they
// start at boot, to act on now, and its jobs that failed, for attention;
// the flags of units that no longer need them clear. While the system
// starts or stops, its flags stay as they were.
func (s *Service) flagServices(ctx context.Context, m Machine, read *SystemServices) {
	if s.flags == nil || read == nil || read.starting() {
		return
	}
	current := map[string]bool{}
	for _, u := range read.Units {
		var level flags.Level
		var message string
		switch {
		case u.State() == ServiceFailed && u.Daemon():
			level, message = flags.ActNow, fmt.Sprintf("%s on %s failed (%s), so %s does not run. Restart it, or disable it if it is no longer needed.",
				u.Unit, m.HostName, u.Result, whatItDoes(u))
		case u.stoppedThoughEnabled():
			level, message = flags.ActNow, fmt.Sprintf("%s on %s is stopped, though it starts at boot, so %s does not run. Restart it, or disable it if it is no longer needed.",
				u.Unit, m.HostName, whatItDoes(u))
		case u.State() == ServiceFailed:
			level, message = flags.Attention, fmt.Sprintf("%s on %s, a job that runs once, failed (%s). Run it again, or reset it on the machine if it needs nothing done.",
				u.Unit, m.HostName, u.Result)
		default:
			continue
		}
		subject := serviceFlag(m.ID, u.Unit)
		current[subject] = true
		_ = s.flags.Raise(ctx, subject, level, message)
	}
	s.clearServiceFlags(ctx, m.ID, current)
}

// whatItDoes names what a unit does, by its description where it has one.
func whatItDoes(u SystemService) string {
	if u.Description == "" || u.Description == u.Unit {
		return "it"
	}
	return u.Description
}

// clearServiceFlags clears a machine's service flags but those kept, as
// when a machine is wiped or gone, with none kept.
func (s *Service) clearServiceFlags(ctx context.Context, machine int64, kept map[string]bool) {
	if s.flags == nil {
		return
	}
	rows, err := s.db.Query(ctx, "SELECT subject FROM live.flags WHERE subject LIKE $1", fmt.Sprintf("service:%d:%%", machine))
	if err != nil {
		return
	}
	subjects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return
	}
	for _, subject := range subjects {
		if !kept[subject] {
			_ = s.flags.Clear(ctx, subject)
		}
	}
}
