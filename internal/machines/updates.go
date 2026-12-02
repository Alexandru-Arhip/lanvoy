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
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
	"github.com/Alexandru-Arhip/lanvoy/internal/proxmox"
)

// The updates of design/features/operating-systems.md: Lanvoy reads the
// pending ones, applies those an engineer chooses, and restarts machines.
const (
	// UpdatesKind installs the updates its preview showed, at their
	// versions, on each machine, and restarts each after them when asked.
	// It cannot be undone.
	UpdatesKind = "apply-updates"
	// RestartKind restarts machines, one at a time.
	RestartKind = "restart-machines"

	// retryPending is how soon Lanvoy tries again to work out the updates of
	// a machine where that failed.
	retryPending = time.Hour
	// restartTimeout is how long a restart may take before its step fails.
	restartTimeout = 10 * time.Minute
)

// Update is one pending update.
type Update struct {
	Name     string `json:"name"`
	From     string `json:"from"` // Empty for a package new to the machine.
	To       string `json:"to"`
	Security bool   `json:"security"`
	// Official is whether it comes from the distribution's official
	// repositories, the only ones Lanvoy installs from.
	Official bool `json:"official"`
}

// Updates are what the record holds of a machine's updates.
type Updates struct {
	// Pending are the updates waiting, as last worked out; nil until then.
	Pending []Update `json:"pending"`
	// ListsAt and DpkgAt are when the package lists were fetched and the
	// packages last changed, as of the last time the updates were worked
	// out, in seconds since 1970.
	ListsAt     int64     `json:"lists_at"`
	DpkgAt      int64     `json:"dpkg_at"`
	WorkedOutAt time.Time `json:"worked_out_at"`
	// Error says why the updates could not be worked out, if they could
	// not.
	Error string `json:"error"`
	// RestartNeeded is whether the machine needs a restart to finish
	// updates it has installed.
	RestartNeeded bool `json:"restart_needed"`
	// UpdatesItself is whether the machine installs updates on its own,
	// through unattended-upgrades.
	UpdatesItself bool `json:"updates_itself"`
	// DpkgSeen is the time of the newest upgrade in dpkg's log the record
	// has accounted for, as the log writes it.
	DpkgSeen string `json:"dpkg_seen"`
}

// SecurityCount is how many official security updates are waiting.
func (u *Updates) SecurityCount() int {
	if u == nil {
		return 0
	}
	n := 0
	for _, p := range u.Pending {
		if p.Security && p.Official {
			n++
		}
	}
	return n
}

// updatesRead is what each read finds of a machine's updates.
type updatesRead struct {
	ListsAt       int64
	DpkgAt        int64
	RestartNeeded bool
	UpdatesItself bool
	Upgrades      []dpkgUpgrade
}

// dpkgUpgrade is one upgrade in dpkg's log.
type dpkgUpgrade struct {
	At, Name, From, To string
}

// readUpdatesShell prints, for the read script, when the package lists were
// fetched and the packages last changed, whether a restart is needed,
// whether the machine updates itself, and the upgrades of the last day in
// dpkg's log.
const readUpdatesShell = `printf 'apt_lists_at=%s\n' "$(stat -c %Y /var/lib/apt/lists 2>/dev/null)"
printf 'dpkg_at=%s\n' "$(stat -c %Y /var/lib/dpkg/status 2>/dev/null)"
newest=$(ls /boot/vmlinuz-* 2>/dev/null | sed 's|^/boot/vmlinuz-||' | sort -V | tail -n 1)
restart=no
if [ -n "$newest" ] && [ "$newest" != "$(uname -r)" ]; then restart=yes; fi
[ ! -e /var/run/reboot-required ] || restart=yes
printf 'restart_needed=%s\n' "$restart"
itself=no
if [ "$(dpkg-query -W -f '${db:Status-Abbrev}' unattended-upgrades 2>/dev/null)" = "ii " ] && apt-config dump APT::Periodic::Unattended-Upgrade 2>/dev/null | grep -q '"1"'; then itself=yes; fi
printf 'updates_itself=%s\n' "$itself"
awk -v since="$(date -d '-1 day' '+%F %T' 2>/dev/null)" '$3 == "upgrade" && ($1 " " $2) >= since { printf "dpkg_upgrade=%s %s|%s|%s|%s\n", $1, $2, $4, $5, $6 }' /var/log/dpkg.log 2>/dev/null
printf 'updates_read=yes\n'
`

// parseUpdatesRead reads the updates lines of the read script.
func parseUpdatesRead(values map[string]string, upgrades []string) *updatesRead {
	u := &updatesRead{RestartNeeded: values["restart_needed"] == "yes", UpdatesItself: values["updates_itself"] == "yes"}
	u.ListsAt, _ = strconv.ParseInt(values["apt_lists_at"], 10, 64)
	u.DpkgAt, _ = strconv.ParseInt(values["dpkg_at"], 10, 64)
	for _, line := range upgrades {
		parts := strings.SplitN(line, "|", 4)
		if len(parts) == 4 {
			name, _, _ := strings.Cut(parts[1], ":")
			u.Upgrades = append(u.Upgrades, dpkgUpgrade{At: parts[0], Name: name, From: parts[2], To: parts[3]})
		}
	}
	return u
}

// selfUpdates turns the upgrades the record has not accounted for into one
// outside change, and returns the newest upgrade seen.
func selfUpdates(seen string, upgrades []dpkgUpgrade) (*difference, string) {
	var before, after []string
	newest := seen
	for _, u := range upgrades {
		if u.At <= seen {
			continue
		}
		newest = max(newest, u.At)
		if len(after) < 10 {
			before = append(before, u.Name+" "+u.From)
			after = append(after, u.Name+" "+u.To)
		}
	}
	if len(after) == 0 {
		return nil, newest
	}
	n := 0
	for _, u := range upgrades {
		if u.At > seen {
			n++
		}
	}
	more := ""
	if n > len(after) {
		more = fmt.Sprintf(", and %d more", n-len(after))
	}
	return &difference{"updates", strings.Join(before, ", ") + more, strings.Join(after, ", ") + more}, newest
}

// updatesScript works out, applies or checks updates, as root: sudo runs it
// from its input, with the mode and its arguments.
//
//	pending [fetch]   fetches the package lists when asked or a day old,
//	                  since machines fetch their own twice a day,
//	                  then prints apt's simulation of a full upgrade and
//	                  where each package would come from
//	plan PKG=VER...   prints apt's simulation of installing exactly those
//	                  versions, with the services that restart
//	apply PKG=VER...  repairs the package state, installs them, and keeps
//	                  dependencies marked as such
//	state PKG=VER...  prints each package installed at that version or a
//	                  newer one, and each PKG- still installed
//	restart           restarts the machine
const updatesScript = `set -u
export DEBIAN_FRONTEND=noninteractive LC_ALL=C
` + officialShell + `wait="-o DPkg::Lock::Timeout=600"
mode=$1
shift
sources() {
  want=$(printf "%s\n" "$1" | awk '$1 == "Inst" { v = ($3 ~ /^\[/) ? $4 : $3; sub(/^\(/, "", v); print $2, v }')
  pkgs=$(printf "%s\n" "$want" | awk 'NF { print $1 }')
  if [ -n "$pkgs" ]; then
    list=$(official_sources)
    apt-cache policy $pkgs 2>/dev/null | list="$list" want="$want" awk "$origin_awk"
  fi
}
case "$mode" in
pending)
  age=$(( $(date +%s) - $(stat -c %Y /var/lib/apt/lists 2>/dev/null || echo 0) ))
  if [ "${1:-}" = fetch ] || [ "$age" -gt 86400 ]; then
    if ! out=$(apt-get -q $wait update --error-on=any 2>&1); then
      printf "%s\n" "$out" | grep "^E: " | sed "s/^E: /update_error=/"
      exit 0
    fi
  fi
  sim=$(apt-get -s -q -o Debug::NoLocking=1 dist-upgrade 2>&1)
  printf "%s\n" "$sim" | grep -E "^(Inst|Remv) |^E: " | sed "s/^/sim=/"
  sources "$sim"
  printf "apt_lists_at=%s\ndpkg_at=%s\n" "$(stat -c %Y /var/lib/apt/lists)" "$(stat -c %Y /var/lib/dpkg/status)"
  ;;
plan)
  sim=$(apt-get -s -q -o Debug::NoLocking=1 install "$@" 2>&1)
  printf "%s\n" "$sim" | grep -E "^(Inst|Remv) |^E: " | sed "s/^/sim=/"
  sources "$sim"
  printf "%s\n" "$sim" | awk '$1 == "Inst" && $3 ~ /^\[/ { print $2 }' | while read -r p; do
    dpkg -L "$p" 2>/dev/null | grep -E '^/(usr/)?lib/systemd/system/[^/@]+\.service$' | sort -u | while read -r unit; do
      unit=${unit##*/}
      if systemctl is-active --quiet "$unit"; then printf "service=%s\n" "$unit"; fi
    done
  done
  ;;
apply)
  dpkg --configure -a >/dev/null 2>&1
  apt-get -q -y $wait -f install >/dev/null 2>&1
  manual=$(apt-mark showmanual 2>/dev/null)
  if ! out=$(apt-get -q -y $wait -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold install "$@" 2>&1); then
    printf "%s\n" "$out" | tail -n 8 >&2
    exit 1
  fi
  # Naming a package marks it installed by choice; those that were not,
  # dependencies and packages new to the machine, stay dependencies.
  for arg in "$@"; do
    p=${arg%%=*}
    case "$p" in *-) continue ;; esac
    printf "%s\n" "$manual" | grep -qx "$p" || apt-mark auto "$p" >/dev/null
  done
  sync
  ;;
state)
  for arg in "$@"; do
    case "$arg" in
      *-) p=${arg%-}; [ "$(dpkg-query -W -f '${db:Status-Abbrev}' "$p" 2>/dev/null)" != "ii " ] || printf "present=%s\n" "$p" ;;
      *=*)
        p=${arg%%=*}; v=$(dpkg-query -W -f '${db:Status-Abbrev} ${Version}' "${p}" 2>/dev/null)
        case "$v" in "ii "*) dpkg --compare-versions "${v#ii  }" ge "${arg#*=}" && printf "current=%s\n" "$p" ;; esac ;;
    esac
  done
  ;;
restart)
  systemctl reboot
  ;;
esac
exit 0`

// runUpdates runs updatesScript on m, as root, and returns its lines by key.
func (s *Service) runUpdates(ctx context.Context, m Machine, args ...string) (map[string][]string, error) {
	out, err := s.runAsLanvoy(ctx, m, "sudo -n sh -s -- "+strings.Join(args, " "), []byte(updatesScript))
	if err != nil {
		return nil, err
	}
	values := map[string][]string{}
	for line := range strings.Lines(string(out)) {
		if key, value, ok := strings.Cut(strings.TrimRight(line, "\n"), "="); ok {
			values[key] = append(values[key], value)
		}
	}
	return values, nil
}

// isKernel reports whether a package is a kernel, which needs a restart.
func isKernel(name string) bool {
	for _, prefix := range []string{"linux-image-", "proxmox-kernel-", "pve-kernel-"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// parseSimulation reads apt's simulation into the updates it installs, and
// the packages it removes.
func parseSimulation(lines, origins []string) ([]Update, []string, error) {
	official := map[string]bool{}
	for _, o := range origins {
		name, origin, _ := strings.Cut(o, "|")
		official[name] = origin == "official"
	}
	var updates []Update
	var removed []string
	for _, line := range lines {
		if strings.HasPrefix(line, "E: ") {
			return nil, nil, errors.New(strings.TrimPrefix(line, "E: "))
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if fields[0] == "Remv" {
			removed = append(removed, fields[1])
			continue
		}
		u := Update{Name: fields[1], Official: official[fields[1]]}
		rest := fields[2:]
		if len(rest) > 0 && strings.HasPrefix(rest[0], "[") {
			u.From = strings.Trim(rest[0], "[]")
			rest = rest[1:]
		}
		if len(rest) > 0 {
			u.To = strings.TrimPrefix(rest[0], "(")
		}
		u.Security = strings.Contains(strings.Join(rest, " "), "-security")
		updates = append(updates, u)
	}
	return updates, removed, nil
}

// workOutUpdates works out m's pending updates, fetching its package lists
// first when asked or when they are a day old.
func (s *Service) workOutUpdates(ctx context.Context, m Machine, fetch bool) (Updates, error) {
	args := []string{"pending"}
	if fetch {
		args = append(args, "fetch")
	}
	values, err := s.runUpdates(ctx, m, args...)
	if err != nil {
		return Updates{}, fmt.Errorf("work out the updates of %s: %w", m.HostName, err)
	}
	if failed := values["update_error"]; len(failed) > 0 {
		if s.flags != nil {
			_ = s.flags.Raise(ctx, sourcesFlag(m.ID), flags.Attention, fmt.Sprintf(
				"%s cannot fetch its package lists: %s. Until every source answers, Lanvoy changes no packages there. "+
					"A Proxmox enterprise repository refusing it needs a subscription key, or Proxmox's no-subscription repository instead.",
				m.HostName, strings.Join(failed, "; ")))
		}
		return Updates{}, fmt.Errorf("%s cannot fetch its package lists: %s", m.HostName, strings.Join(failed, "; "))
	}
	if s.flags != nil {
		_ = s.flags.Clear(ctx, sourcesFlag(m.ID))
	}
	pending, _, err := parseSimulation(values["sim"], values["origin"])
	if err != nil {
		return Updates{}, fmt.Errorf("apt cannot work out the updates of %s: %w", m.HostName, err)
	}
	u := Updates{Pending: append([]Update{}, pending...), WorkedOutAt: s.now()}
	if len(values["apt_lists_at"]) > 0 {
		u.ListsAt, _ = strconv.ParseInt(values["apt_lists_at"][0], 10, 64)
	}
	if len(values["dpkg_at"]) > 0 {
		u.DpkgAt, _ = strconv.ParseInt(values["dpkg_at"][0], 10, 64)
	}
	return u, nil
}

// securityFlag names the flag a machine raises while security updates wait.
func securityFlag(machine int64) string {
	return fmt.Sprintf("security updates:%d", machine)
}

// recordPending works out m's pending updates and records them, keeping
// what each read sets, and raises or clears the security flag. Its callers
// tell who follows the machine.
func (s *Service) recordPending(ctx context.Context, m Machine, fetch bool) error {
	worked, err := s.workOutUpdates(ctx, m, fetch)
	var held *Updates
	if qerr := s.db.QueryRow(ctx, "SELECT updates FROM live.machines WHERE id = $1", m.ID).Scan(&held); qerr != nil {
		return qerr
	}
	u := Updates{}
	if held != nil {
		u = *held
	}
	if err != nil {
		u.Error, u.WorkedOutAt = err.Error(), s.now()
	} else {
		u.Pending, u.ListsAt, u.DpkgAt, u.WorkedOutAt, u.Error = worked.Pending, worked.ListsAt, worked.DpkgAt, worked.WorkedOutAt, ""
	}
	if _, qerr := s.db.Exec(ctx, "UPDATE live.machines SET updates = $2 WHERE id = $1", m.ID, u); qerr != nil {
		return qerr
	}
	if s.flags != nil && err == nil {
		if n := u.SecurityCount(); n > 0 {
			word := "updates"
			if n == 1 {
				word = "update"
			}
			_ = s.flags.Raise(ctx, securityFlag(m.ID), flags.Attention, fmt.Sprintf("%s has %d security %s waiting.", m.HostName, n, word))
		} else {
			_ = s.flags.Clear(ctx, securityFlag(m.ID))
		}
	}
	return err
}

// pendingStale reports whether m's pending updates need working out again,
// after a read that found facts.
func (s *Service) pendingStale(held *Updates, read *updatesRead) bool {
	switch {
	case read == nil:
		return false
	case held == nil || held.Pending == nil && held.Error == "":
		return true
	case held.Error != "":
		return s.now().Sub(held.WorkedOutAt) > retryPending
	}
	return held.ListsAt != read.ListsAt || held.DpkgAt != read.DpkgAt
}

// versionPattern is a Debian version.
var versionPattern = regexp.MustCompile(`^[0-9A-Za-z.+~:-]+$`)

// PackageVersion is a package at a version.
type PackageVersion struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// MachineUpdates are the updates one machine gets: the packages at their
// versions, those removed, the services that restart, and whether a kernel
// comes, which needs a restart.
type MachineUpdates struct {
	Machine  int64            `json:"machine"`
	Install  []PackageVersion `json:"install"`
	Remove   []string         `json:"remove"`
	Services []string         `json:"services"`
	Kernel   bool             `json:"kernel"`
	Security int              `json:"security"` // How many of them are security updates.
}

// UpdatesParameters are each machine's updates, whether they are the
// security ones alone, and whether each machine restarts after them.
type UpdatesParameters struct {
	SecurityOnly bool             `json:"security_only"`
	Restart      bool             `json:"restart"`
	Machines     []MachineUpdates `json:"machines"`
}

// RestartParameters name the machines, restarted one at a time.
type RestartParameters struct {
	Machines []int64 `json:"machines"`
}

func (mu MachineUpdates) args() []string {
	var args []string
	for _, p := range mu.Install {
		args = append(args, p.Name+"="+p.Version)
	}
	for _, n := range mu.Remove {
		args = append(args, n+"-")
	}
	return args
}

func (mu MachineUpdates) check() error {
	for _, p := range mu.Install {
		if !packagePattern.MatchString(p.Name) || !versionPattern.MatchString(p.Version) {
			return fmt.Errorf("%q at %q is not a package version", p.Name, p.Version)
		}
	}
	for _, n := range mu.Remove {
		if !packagePattern.MatchString(n) {
			return fmt.Errorf("%q is not a package name", n)
		}
	}
	return nil
}

// UpdatesParametersFor works out, on each machine, the updates to apply:
// the official ones, the security ones alone when asked, at the versions
// the machine's freshly fetched lists offer.
func (s *Service) UpdatesParametersFor(ctx context.Context, machines []int64, securityOnly, restart bool) (UpdatesParameters, error) {
	if err := checkMachines(machines); err != nil {
		return UpdatesParameters{}, err
	}
	p := UpdatesParameters{SecurityOnly: securityOnly, Restart: restart}
	for _, id := range machines {
		m, err := s.operable(ctx, id, true)
		if err != nil {
			return UpdatesParameters{}, err
		}
		err = s.recordPending(ctx, m, true)
		s.notify(m.ID)
		if err != nil {
			return UpdatesParameters{}, err
		}
		worked, err := s.Machine(ctx, id)
		if err != nil || worked.Updates == nil {
			return UpdatesParameters{}, err
		}
		var chosen []string
		for _, u := range worked.Updates.Pending {
			if u.Official && (u.Security || !securityOnly) {
				chosen = append(chosen, u.Name+"="+u.To)
			}
		}
		mu := MachineUpdates{Machine: id}
		if len(chosen) > 0 {
			values, err := s.runUpdates(ctx, m, append([]string{"plan"}, chosen...)...)
			if err != nil {
				return UpdatesParameters{}, fmt.Errorf("work out the updates of %s: %w", m.HostName, err)
			}
			updates, removed, err := parseSimulation(values["sim"], values["origin"])
			if err != nil {
				return UpdatesParameters{}, fmt.Errorf("apt refuses the updates of %s: %w", m.HostName, err)
			}
			for _, u := range updates {
				if !u.Official {
					return UpdatesParameters{}, fmt.Errorf("%s would come to %s from a repository that is not official", u.Name, m.HostName)
				}
				mu.Install = append(mu.Install, PackageVersion{Name: u.Name, Version: u.To})
				mu.Kernel = mu.Kernel || isKernel(u.Name)
				if u.Security {
					mu.Security++
				}
			}
			for _, n := range removed {
				if slices.Contains(lanvoyNeeds, n) {
					return UpdatesParameters{}, fmt.Errorf("the updates would remove %s from %s, which Lanvoy reaches the machine through", n, m.HostName)
				}
			}
			mu.Remove, mu.Services = removed, values["service"]
		}
		p.Machines = append(p.Machines, mu)
	}
	return p, nil
}

func (s *Service) updatesAction(raw json.RawMessage) (changes.Action, error) {
	var p UpdatesParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	ids := make([]int64, len(p.Machines))
	for i, mu := range p.Machines {
		if err := mu.check(); err != nil {
			return nil, err
		}
		ids[i] = mu.Machine
	}
	if err := checkMachines(ids); err != nil {
		return nil, err
	}
	return &applyUpdates{s: s, p: p}, nil
}

type applyUpdates struct {
	s *Service
	p UpdatesParameters
}

func (a *applyUpdates) Targets() []string {
	ids := make([]int64, len(a.p.Machines))
	for i, mu := range a.p.Machines {
		ids[i] = mu.Machine
	}
	return machineTargets(ids)
}

func (a *applyUpdates) Access() bool { return false }

// Steps install each machine's updates, then restart it when asked, before
// the next machine. They come from the parameters alone, so a retry finds
// the same steps and those whose updates are in place done.
func (a *applyUpdates) Steps(ctx context.Context) ([]changes.Step, error) {
	var steps []changes.Step
	for _, mu := range a.p.Machines {
		m, err := a.s.operable(ctx, mu.Machine, true)
		if err != nil {
			return nil, err
		}
		if len(mu.Install) > 0 || len(mu.Remove) > 0 {
			steps = append(steps, &updatesStep{s: a.s, m: m, mu: mu, securityOnly: a.p.SecurityOnly, restarts: a.p.Restart})
		}
		if a.p.Restart {
			steps = append(steps, &restartStep{s: a.s, m: m})
		}
	}
	if len(steps) == 0 {
		return nil, errors.New("no machine chosen has updates waiting")
	}
	return steps, nil
}

// updatesStep installs one machine's updates and checks their versions.
type updatesStep struct {
	s            *Service
	m            Machine
	mu           MachineUpdates
	securityOnly bool
	restarts     bool
}

func (st *updatesStep) Name() string {
	what := "updates"
	if st.securityOnly {
		what = "security updates"
	}
	n := len(st.mu.Install)
	if n == 1 {
		what = strings.TrimSuffix(what, "s")
	}
	names := make([]string, 0, 5)
	for _, p := range st.mu.Install[:min(n, 5)] {
		names = append(names, p.Name)
	}
	list := strings.Join(names, ", ")
	if n > 5 {
		list += fmt.Sprintf(", and %d more", n-5)
	}
	name := fmt.Sprintf("Apply %d %s on %s: %s", n, what, st.m.HostName, list)
	if len(st.mu.Remove) > 0 {
		name += "; removing " + strings.Join(st.mu.Remove, ", ")
	}
	if st.mu.Kernel && !st.restarts {
		name += "; a new kernel needs a restart, left for later"
	}
	return name
}

// Effects: services of upgraded packages restart, and nothing installed
// can be taken back, since apt does not downgrade.
func (st *updatesStep) Effects() changes.Effects {
	e := changes.Effects{}
	for _, unit := range st.mu.Services {
		e.Stops = append(e.Stops, fmt.Sprintf("%s on %s, which restarts", unit, st.m.HostName))
	}
	for _, n := range st.mu.Remove {
		e.Stops = append(e.Stops, fmt.Sprintf("the package %s on %s", n, st.m.HostName))
	}
	return e
}

// inPlace reads the installed versions and says which update is missing.
// A version newer than the one previewed counts, as when the machine
// updated itself meanwhile.
func (st *updatesStep) inPlace(ctx context.Context) error {
	values, err := st.s.runUpdates(ctx, st.m, append([]string{"state"}, st.mu.args()...)...)
	if err != nil {
		return err
	}
	for _, p := range st.mu.Install {
		if !slices.Contains(values["current"], p.Name) {
			return fmt.Errorf("%s on %s is not at %s", p.Name, st.m.HostName, p.Version)
		}
	}
	for _, n := range st.mu.Remove {
		if slices.Contains(values["present"], n) {
			return fmt.Errorf("%s is still installed on %s", n, st.m.HostName)
		}
	}
	return nil
}

func (st *updatesStep) Done(ctx context.Context) (bool, error) {
	return st.inPlace(ctx) == nil, nil
}

func (st *updatesStep) Do(ctx context.Context) error {
	if _, err := st.s.runUpdates(ctx, st.m, append([]string{"apply"}, st.mu.args()...)...); err != nil {
		return fmt.Errorf("apply the updates of %s: %w", st.m.HostName, err)
	}
	return nil
}

// Check reads the versions back, then works out what is still pending and
// records it, with the newest upgrade dpkg logged, so the updates are no
// outside change.
func (st *updatesStep) Check(ctx context.Context) error {
	if err := st.inPlace(ctx); err != nil {
		return err
	}
	return st.s.settleUpdates(ctx, st.m)
}

// settleUpdates reads m again and records its updates as Lanvoy's own: the
// upgrades dpkg logged, a restart needed, and what is still pending.
func (s *Service) settleUpdates(ctx context.Context, m Machine) error {
	facts, err := s.readNow(ctx, m)
	if err != nil {
		return err
	}
	if facts.Packages != nil {
		if _, err := s.db.Exec(ctx, "UPDATE live.machines SET packages = $2 WHERE id = $1", m.ID, facts.Packages); err != nil {
			return err
		}
	}
	if facts.updates != nil {
		var held *Updates
		if err := s.db.QueryRow(ctx, "SELECT updates FROM live.machines WHERE id = $1", m.ID).Scan(&held); err != nil {
			return err
		}
		u := Updates{}
		if held != nil {
			u = *held
		}
		_, u.DpkgSeen = selfUpdates(u.DpkgSeen, facts.updates.Upgrades)
		u.RestartNeeded, u.UpdatesItself = facts.updates.RestartNeeded, facts.updates.UpdatesItself
		if _, err := s.db.Exec(ctx, "UPDATE live.machines SET updates = $2, boot_id = $3, started_at = $4, kernel = $5 WHERE id = $1",
			m.ID, u, facts.BootID, facts.StartedAt, facts.Kernel); err != nil {
			return err
		}
	}
	defer s.notify(m.ID)
	return s.recordPending(ctx, m, false)
}

// restartStep restarts one machine and waits until it answers again.
type restartStep struct {
	s *Service
	m Machine
}

func (st *restartStep) Name() string {
	return fmt.Sprintf("Restart %s and wait until it answers", st.m.HostName)
}

// Effects: everything on the machine stops briefly, a Proxmox host's guests
// too, and a restart cannot be taken back.
func (st *restartStep) Effects() changes.Effects {
	what := fmt.Sprintf("everything running on %s, briefly", st.m.HostName)
	if slices.ContainsFunc(st.m.Products, func(p Product) bool { return p.Name == "Proxmox VE" }) {
		what = fmt.Sprintf("everything running on %s, its guests among them, briefly", st.m.HostName)
	}
	return changes.Effects{Stops: []string{what}}
}

// Done: a restart is done only by restarting.
func (st *restartStep) Done(context.Context) (bool, error) { return false, nil }

func (st *restartStep) Do(ctx context.Context) error {
	before, err := st.s.readNow(ctx, st.m)
	if err != nil {
		return fmt.Errorf("read %s before restarting it: %w", st.m.HostName, err)
	}
	// The connection ends as the machine goes down; what tells is the boot.
	_, _ = st.s.runUpdates(ctx, st.m, "restart")
	ctx, cancel := context.WithTimeout(ctx, st.s.restartTimeout)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s did not answer within %s of its restart; reach it through its console", st.m.HostName, st.s.restartTimeout)
		case <-time.After(st.s.restartPoll):
		}
		if after, err := st.s.readNow(ctx, st.m); err == nil && after.BootID != before.BootID {
			return nil
		}
	}
}

// Check records the new start, so it is no outside change, and what a
// restart leaves needed.
func (st *restartStep) Check(ctx context.Context) error {
	return st.s.settleUpdates(ctx, st.m)
}

func (s *Service) restartAction(raw json.RawMessage) (changes.Action, error) {
	var p RestartParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if err := checkMachines(p.Machines); err != nil {
		return nil, err
	}
	return &restartMachines{s: s, p: p}, nil
}

type restartMachines struct {
	s *Service
	p RestartParameters
}

func (a *restartMachines) Targets() []string { return machineTargets(a.p.Machines) }

func (a *restartMachines) Access() bool { return false }

// Steps: each machine restarts through its operating system where Lanvoy
// acts on it, and through its management interface otherwise.
func (a *restartMachines) Steps(ctx context.Context) ([]changes.Step, error) {
	steps := make([]changes.Step, 0, len(a.p.Machines))
	for _, id := range a.p.Machines {
		// A guest restarts through its cluster.
		if step, guest, err := a.s.guestPowerStep(ctx, id, proxmox.Reboot); guest {
			if err != nil {
				return nil, err
			}
			steps = append(steps, step)
			continue
		}
		if m, err := a.s.Machine(ctx, id); err == nil && m.Management != nil && !throughOS(m) {
			if m, err = a.s.switchable(ctx, id); err != nil {
				return nil, err
			}
			steps = append(steps, &interfaceRestartStep{s: a.s, m: m})
			continue
		}
		m, err := a.s.operable(ctx, id, true)
		if err != nil {
			return nil, err
		}
		steps = append(steps, &restartStep{s: a.s, m: m})
	}
	return steps, nil
}
