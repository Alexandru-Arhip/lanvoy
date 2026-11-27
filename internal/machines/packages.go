package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
	"github.com/Alexandru-Arhip/lanvoy/internal/flags"
)

// PackagesKind installs and removes packages on the machines the engineer
// chooses, from the distribution's official repositories only, as
// design/features/operating-systems.md describes. Undoing it does the
// inverse each machine's preview worked out.
const PackagesKind = "change-packages"

// packagePattern is a Debian package name.
var packagePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]+$`)

// lanvoyNeeds are the packages Lanvoy reaches a machine through.
var lanvoyNeeds = []string{"openssh-server", "sudo"}

// Package is a package installed by choice, and where it came from:
// official, other, or unknown while the machine has no package lists.
type Package struct {
	Name   string `json:"name"`
	Origin string `json:"origin"`
}

// Packages are what Lanvoy reads of a machine's packages.
type Packages struct {
	Chosen []Package `json:"chosen"`
	// Proxmox are the Proxmox repositories in use, such as
	// pve-no-subscription.
	Proxmox []string `json:"proxmox"`
}

// PackagePlan is what one change does to a machine's packages.
type PackagePlan struct {
	Install []string `json:"install"` // By choice.
	Auto    []string `json:"auto"`    // As dependencies.
	Remove  []string `json:"remove"`
}

func (p PackagePlan) empty() bool {
	return len(p.Install) == 0 && len(p.Auto) == 0 && len(p.Remove) == 0
}

// tokens writes the plan for packagesScript: +package to install by choice,
// ~package as a dependency, -package to remove.
func (p PackagePlan) tokens() string {
	var t []string
	for _, n := range p.Install {
		t = append(t, "+"+n)
	}
	for _, n := range p.Auto {
		t = append(t, "~"+n)
	}
	for _, n := range p.Remove {
		t = append(t, "-"+n)
	}
	return strings.Join(t, " ")
}

func (p PackagePlan) check() error {
	for _, list := range [][]string{p.Install, p.Auto, p.Remove} {
		for _, n := range list {
			if !packagePattern.MatchString(n) {
				return fmt.Errorf("%q is not a package name", n)
			}
		}
	}
	return nil
}

// MachinePackages are one machine's plan and the plan that undoes it.
type MachinePackages struct {
	Machine int64       `json:"machine"`
	Plan    PackagePlan `json:"plan"`
	Inverse PackagePlan `json:"inverse"`
}

// PackagesParameters are each machine's plan. Undoing swaps each plan with
// its inverse.
type PackagesParameters struct {
	Machines []MachinePackages `json:"machines"`
}

// officialShell defines official_sources, which prints the package sources
// that only the distribution's archive key, Debian's, Ubuntu's or Proxmox's,
// can sign, as apt-cache policy names them: the URI, then the suite and
// component. A source apt checks against an archive keyring is one; one
// configured without a keyring is one when its release file verifies
// against an archive key, with gpgv or sqv, whichever the machine has. It
// also defines origin_awk, which reads apt-cache policy and prints, for each
// package and version named in $want, whether it comes from those sources:
// a version none carries, superseded or installed by hand, counts as
// official when only those sources carry the package.
const officialShell = `archive_keys() {
  for key in /usr/share/keyrings/debian-archive-keyring.gpg /usr/share/keyrings/debian-archive-keyring.pgp \
    /usr/share/keyrings/ubuntu-archive-keyring.gpg /usr/share/keyrings/proxmox-archive-keyring.gpg; do
    [ ! -f "$key" ] || printf "%s\n" "$key"
  done
}
is_official() {
  for key in $(archive_keys); do
    if command -v gpgv >/dev/null 2>&1; then
      gpgv --keyring "$key" "$1" >/dev/null 2>&1 && return 0
    elif command -v sqv >/dev/null 2>&1; then
      dir=$(mktemp -d) || return 1
      sqv --keyring "$key" --message --output "$dir/out" "$1" >/dev/null 2>&1
      verified=$?
      rm -rf "$dir"
      [ "$verified" -ne 0 ] || return 0
    fi
  done
  return 1
}
official_sources() {
  keys=$(archive_keys)
  apt-get indextargets --format '$(REPO_URI) $(RELEASE)/$(COMPONENT) $(RELEASE) $(FILENAME) $(SIGNED_BY)' 'Created-By: Packages' 2>/dev/null | sort -u |
  while read -r uri rc rel file signed; do
    if [ -n "$signed" ] && printf "%s\n" "$keys" | grep -qxF -- "$signed"; then
      printf "%s %s\n" "${uri%/}" "$rc"
      continue
    fi
    case "$file" in *"_dists_${rel}_"*) ;; *) continue ;; esac
    inrelease="${file%%_dists_${rel}_*}_dists_${rel}_InRelease"
    if [ -f "$inrelease" ] && is_official "$inrelease"; then printf "%s %s\n" "${uri%/}" "$rc"; fi
  done
}
origin_awk='
function emit(   official) {
  if (pkg in ver && !(pkg in done)) {
    official = seen ? here : (anywhere && !elsewhere)
    print "origin=" pkg "|" (official ? "official" : "other"); done[pkg] = 1
  }
}
BEGIN {
  n = split(ENVIRON["list"], l, "\n"); for (i = 1; i <= n; i++) if (l[i] != "") ok[l[i]] = 1
  m = split(ENVIRON["want"], w, "\n"); for (i = 1; i <= m; i++) { split(w[i], p, " "); if (p[1] != "") ver[p[1]] = p[2] }
}
/^[^ ]/ { emit(); pkg = $0; sub(/:$/, "", pkg); cur = 0; seen = 0; here = 0; anywhere = 0; elsewhere = 0; next }
/^ (\*\*\*|   ) [^ ]/ { v = $0; sub(/^ (\*\*\*|   ) /, "", v); split(v, a, " "); cur = (a[1] == ver[pkg]); next }
/^        [0-9]+ / {
  if ($2 == "/var/lib/dpkg/status") next
  o = (($2 " " $3) in ok)
  if (o) anywhere = 1; else elsewhere = 1
  if (cur) { seen = 1; if (o) here = 1 }
  next
}
END { emit(); for (q in ver) if (!(q in done)) print "origin=" q "|other" }'
`

// readPackagesShell prints the packages installed by choice with their
// origin, and the Proxmox repositories in use, for the read script.
const readPackagesShell = officialShell + `if command -v apt-mark >/dev/null 2>&1; then
  manual=$(apt-mark showmanual 2>/dev/null)
  if ls /var/lib/apt/lists/*_Packages* >/dev/null 2>&1; then
    want=$(dpkg-query -W -f '${Package} ${Version}\n' $manual 2>/dev/null)
    list=$(official_sources)
    apt-cache policy $manual 2>/dev/null | list="$list" want="$want" awk "$origin_awk"
  else
    for p in $manual; do printf 'origin=%s|unknown\n' "$p"; done
  fi
  printf 'proxmox_repositories=%s\n' "$(apt-get indextargets --format '$(COMPONENT)' 'Created-By: Packages' 2>/dev/null | grep -E '^(pve|pbs)-' | sort -u | tr '\n' ' ')"
  printf 'packages_read=yes\n'
fi
`

// packagesScript plans, applies or checks a package plan, as root: sudo runs
// it from its input, with the mode and the plan's tokens as arguments.
//
//	plan   fetches the package lists, then prints what apt would do and
//	       where each package would come from
//	apply  does it, keeping configuration files a person changed
//
// apt waits up to ten minutes for the package lock, which the machine's own
// automatic updates may hold.
//
//	state  prints which of the plan's packages are installed, and by choice
const packagesScript = `set -u
export DEBIAN_FRONTEND=noninteractive LC_ALL=C
` + officialShell + `mode=$1
shift
install=""; auto=""; remove=""
for t in "$@"; do
  case "$t" in
    +*) install="$install ${t#+}" ;;
    "~"*) auto="$auto ${t#"~"}" ;;
    -*) remove="$remove ${t#-}" ;;
  esac
done
args="$install $auto"
for p in $remove; do args="$args $p-"; done
more=""
[ -z "$remove" ] || more="--auto-remove"
case "$mode" in
plan)
  if ! out=$(apt-get -q -o DPkg::Lock::Timeout=600 update --error-on=any 2>&1); then
    printf "%s\n" "$out" | grep "^E: " | sed "s/^E: /update_error=/"
    exit 0
  fi
  sim=$(apt-get -s -q $more install $args 2>&1)
  printf "%s\n" "$sim" | grep -E "^(Inst|Remv) |^E: " | sed "s/^/sim=/"
  want=$(printf "%s\n" "$sim" | awk '$1 == "Inst" { v = ($3 ~ /^\[/) ? $4 : $3; sub(/^\(/, "", v); print $2, v } $1 == "Remv" { v = $3; gsub(/\[/, "", v); gsub(/\]/, "", v); print $2, v }')
  for p in $remove; do
    printf "%s\n" "$want" | grep -q "^$p " || want="$want
$p $(dpkg-query -W -f '${Version}' "$p" 2>/dev/null)"
  done
  pkgs=$(printf "%s\n" "$want" | awk 'NF { print $1 }')
  if [ -n "$pkgs" ]; then
    list=$(official_sources)
    apt-cache policy $pkgs 2>/dev/null | list="$list" want="$want" awk "$origin_awk"
  fi
  printf "%s\n" "$sim" | awk '$1 == "Remv" { print "stops", $2 } $1 == "Inst" && $3 ~ /^\[/ { print "restarts", $2 }' |
  while read -r what p; do
    dpkg -L "$p" 2>/dev/null | grep -E '^/(usr/)?lib/systemd/system/[^/@]+\.service$' | sort -u | while read -r unit; do
      unit=${unit##*/}
      if systemctl is-active --quiet "$unit"; then printf "service=%s|%s\n" "$what" "$unit"; fi
    done
  done
  manual=$(apt-mark showmanual 2>/dev/null)
  for p in $(printf "%s\n" "$sim" | awk '$1 == "Remv" { print $2 }'); do
    [ "$(dpkg-query -W -f '${Essential}' "$p" 2>/dev/null)" != yes ] || printf "essential=%s\n" "$p"
    printf "%s\n" "$manual" | grep -qx "$p" && printf "manual=%s\n" "$p"
  done
  for p in $install $auto; do
    [ "$(dpkg-query -W -f '${db:Status-Abbrev}' "$p" 2>/dev/null)" != "ii " ] || printf "installed=%s\n" "$p"
  done
  ;;
apply)
  if ! out=$(apt-get -q -y -o DPkg::Lock::Timeout=600 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold $more install $args 2>&1); then
    printf "%s\n" "$out" | tail -n 8 >&2
    exit 1
  fi
  [ -z "$auto" ] || apt-mark auto $auto >/dev/null
  [ -z "$install" ] || apt-mark manual $install >/dev/null
  sync
  ;;
state)
  manual=$(apt-mark showmanual 2>/dev/null)
  for p in $install $auto $remove; do
    [ "$(dpkg-query -W -f '${db:Status-Abbrev}' "$p" 2>/dev/null)" != "ii " ] || printf "installed=%s\n" "$p"
    printf "%s\n" "$manual" | grep -qx "$p" && printf "manual=%s\n" "$p"
  done
  ;;
esac
exit 0`

// runPackages runs packagesScript on m, as root.
func (s *Service) runPackages(ctx context.Context, m Machine, mode string, p PackagePlan) (map[string][]string, error) {
	out, err := s.runAsLanvoy(ctx, m, packagesCommand(mode, p), []byte(packagesScript))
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

// packagesCommand runs packagesScript from its input as root, with the
// plan's tokens, which package names keep free of anything a shell reads.
func packagesCommand(mode string, p PackagePlan) string {
	return strings.TrimSpace("sudo -n sh -s -- " + mode + " " + p.tokens())
}

// simulation is what apt would do to a machine for a plan.
type simulation struct {
	added    []string // Installed, new.
	upgraded []string
	removed  []string
	stops    []string // Services.
	restarts []string
	manual   []string // Removed packages installed by choice.
	present  []string // Packages of the plan installed already.
}

// sourcesFlag names the flag a machine raises while a package source
// fails.
func sourcesFlag(machine int64) string {
	return fmt.Sprintf("package sources:%d", machine)
}

// simulate fetches m's package lists and works out what apt would do for p.
// It refuses a plan apt cannot carry out, one that installs from or removes
// a package of another repository, and one that would take away what Lanvoy
// reaches the machine through. A failing source raises a flag.
func (s *Service) simulate(ctx context.Context, m Machine, p PackagePlan) (simulation, error) {
	values, err := s.runPackages(ctx, m, "plan", p)
	if err != nil {
		return simulation{}, fmt.Errorf("work out the packages of %s: %w", m.HostName, err)
	}
	if failed := values["update_error"]; len(failed) > 0 {
		if s.flags != nil {
			_ = s.flags.Raise(ctx, sourcesFlag(m.ID), flags.Attention, fmt.Sprintf(
				"%s cannot fetch its package lists: %s. Until every source answers, Lanvoy changes no packages there. "+
					"A Proxmox enterprise repository refusing it needs a subscription key, or Proxmox's no-subscription repository instead.",
				m.HostName, strings.Join(failed, "; ")))
		}
		return simulation{}, fmt.Errorf("%s cannot fetch its package lists, and Lanvoy changes no packages while a source fails: %s",
			m.HostName, strings.Join(failed, "; "))
	}
	if s.flags != nil {
		_ = s.flags.Clear(ctx, sourcesFlag(m.ID))
	}
	var sim simulation
	for _, line := range values["sim"] {
		fields := strings.Fields(line)
		switch {
		case strings.HasPrefix(line, "E: Unable to locate package "):
			return simulation{}, fmt.Errorf("no repository of %s has the package %s", m.HostName, strings.TrimPrefix(line, "E: Unable to locate package "))
		case strings.HasPrefix(line, "E: "):
			return simulation{}, fmt.Errorf("apt refuses the packages on %s: %s", m.HostName, strings.TrimPrefix(line, "E: "))
		case len(fields) >= 3 && fields[0] == "Inst" && strings.HasPrefix(fields[2], "["):
			sim.upgraded = append(sim.upgraded, fields[1])
		case len(fields) >= 2 && fields[0] == "Inst":
			sim.added = append(sim.added, fields[1])
		case len(fields) >= 2 && fields[0] == "Remv":
			sim.removed = append(sim.removed, fields[1])
		}
	}
	origin := map[string]string{}
	for _, v := range values["origin"] {
		name, o, _ := strings.Cut(v, "|")
		origin[name] = o
	}
	for _, name := range slices.Concat(sim.added, sim.upgraded) {
		if origin[name] != "official" {
			return simulation{}, fmt.Errorf("%s would come to %s from a repository that is not official; Lanvoy installs from Debian's, Ubuntu's and Proxmox's own repositories alone", name, m.HostName)
		}
	}
	for _, name := range p.Remove {
		if o, ok := origin[name]; ok && o != "official" {
			return simulation{}, fmt.Errorf("%s came to %s from another repository; Lanvoy leaves it as it is", name, m.HostName)
		}
	}
	for _, name := range sim.removed {
		if slices.Contains(lanvoyNeeds, name) {
			return simulation{}, fmt.Errorf("the change would remove %s from %s, which Lanvoy reaches the machine through", name, m.HostName)
		}
	}
	if essential := values["essential"]; len(essential) > 0 {
		return simulation{}, fmt.Errorf("the change would remove %s from %s, which the distribution marks essential", strings.Join(essential, ", "), m.HostName)
	}
	for _, v := range values["service"] {
		what, unit, _ := strings.Cut(v, "|")
		if what == "stops" {
			sim.stops = append(sim.stops, unit)
		} else {
			sim.restarts = append(sim.restarts, unit)
		}
	}
	sim.manual = values["manual"]
	sim.present = values["installed"]
	return sim, nil
}

// CheckPackageNames checks the package names an engineer gives.
func CheckPackageNames(names []string) ([]string, error) {
	var list []string
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if n == "" {
			continue
		}
		if !packagePattern.MatchString(n) {
			return nil, fmt.Errorf("%q is not a package name", n)
		}
		if !slices.Contains(list, n) {
			list = append(list, n)
		}
	}
	if len(list) == 0 {
		return nil, errors.New("name at least one package")
	}
	return list, nil
}

// InstallPackagesParametersFor returns the parameters that install
// packages on machines, each with the plan that undoes it: removing what it
// adds, and installing again what it replaces.
func (s *Service) InstallPackagesParametersFor(ctx context.Context, machines []int64, names []string) (PackagesParameters, error) {
	return s.packagesParametersFor(ctx, machines, names, func(sim simulation, list []string) (PackagePlan, PackagePlan) {
		plan := PackagePlan{Install: list}
		inverse := PackagePlan{}
		for _, n := range list {
			if !slices.Contains(sim.present, n) {
				inverse.Remove = append(inverse.Remove, n)
			}
		}
		for _, n := range sim.removed {
			if slices.Contains(sim.manual, n) {
				inverse.Install = append(inverse.Install, n)
			} else {
				inverse.Auto = append(inverse.Auto, n)
			}
		}
		return plan, inverse
	}, func(list []string) PackagePlan { return PackagePlan{Install: list} })
}

// RemovePackagesParametersFor returns the parameters that remove packages
// from machines, each with the plan that undoes it: installing again what
// it removes.
func (s *Service) RemovePackagesParametersFor(ctx context.Context, machines []int64, names []string) (PackagesParameters, error) {
	return s.packagesParametersFor(ctx, machines, names, func(sim simulation, list []string) (PackagePlan, PackagePlan) {
		inverse := PackagePlan{}
		for _, n := range sim.removed {
			if slices.Contains(sim.manual, n) {
				inverse.Install = append(inverse.Install, n)
			} else {
				inverse.Auto = append(inverse.Auto, n)
			}
		}
		return PackagePlan{Remove: list}, inverse
	}, func(list []string) PackagePlan { return PackagePlan{Remove: list} })
}

func (s *Service) packagesParametersFor(ctx context.Context, machines []int64, names []string,
	plans func(simulation, []string) (PackagePlan, PackagePlan), forward func([]string) PackagePlan,
) (PackagesParameters, error) {
	list, err := CheckPackageNames(names)
	if err != nil {
		return PackagesParameters{}, err
	}
	if err := checkMachines(machines); err != nil {
		return PackagesParameters{}, err
	}
	var p PackagesParameters
	for _, id := range machines {
		m, err := s.operable(ctx, id, true)
		if err != nil {
			return PackagesParameters{}, err
		}
		sim, err := s.simulate(ctx, m, forward(list))
		if err != nil {
			return PackagesParameters{}, err
		}
		plan, inverse := plans(sim, list)
		p.Machines = append(p.Machines, MachinePackages{Machine: id, Plan: plan, Inverse: inverse})
	}
	return p, nil
}

func (s *Service) packagesAction(raw json.RawMessage) (changes.Action, error) {
	var p PackagesParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	ids := make([]int64, len(p.Machines))
	for i, mp := range p.Machines {
		if err := mp.Plan.check(); err != nil {
			return nil, err
		}
		if err := mp.Inverse.check(); err != nil {
			return nil, err
		}
		ids[i] = mp.Machine
	}
	if err := checkMachines(ids); err != nil {
		return nil, err
	}
	return &changePackages{s: s, p: p}, nil
}

type changePackages struct {
	s *Service
	p PackagesParameters
}

func (a *changePackages) Targets() []string {
	ids := make([]int64, len(a.p.Machines))
	for i, mp := range a.p.Machines {
		ids[i] = mp.Machine
	}
	return machineTargets(ids)
}

func (a *changePackages) Access() bool { return false }

func (a *changePackages) Undo() (string, any) {
	undo := PackagesParameters{}
	for _, mp := range a.p.Machines {
		undo.Machines = append(undo.Machines, MachinePackages{Machine: mp.Machine, Plan: mp.Inverse, Inverse: mp.Plan})
	}
	return PackagesKind, undo
}

// Steps change each machine's packages as apt's simulation shows; a machine
// whose plan is empty gets no step.
func (a *changePackages) Steps(ctx context.Context) ([]changes.Step, error) {
	var steps []changes.Step
	for _, mp := range a.p.Machines {
		if mp.Plan.empty() {
			continue
		}
		m, err := a.s.operable(ctx, mp.Machine, true)
		if err != nil {
			return nil, err
		}
		sim, err := a.s.simulate(ctx, m, mp.Plan)
		if err != nil {
			return nil, err
		}
		steps = append(steps, &packagesStep{s: a.s, m: m, plan: mp.Plan, sim: sim})
	}
	if len(steps) == 0 {
		return nil, errors.New("the change leaves every machine's packages as they are")
	}
	return steps, nil
}

// packagesStep changes one machine's packages, then checks them.
type packagesStep struct {
	s    *Service
	m    Machine
	plan PackagePlan
	sim  simulation
}

func (st *packagesStep) Name() string {
	named := slices.Concat(st.plan.Install, st.plan.Auto)
	var parts []string
	if len(st.plan.Remove) > 0 {
		parts = append(parts, fmt.Sprintf("Remove %s from %s", strings.Join(st.plan.Remove, ", "), st.m.HostName))
	}
	if len(named) > 0 {
		verb := "Install"
		if len(parts) > 0 {
			verb = "install"
		}
		parts = append(parts, fmt.Sprintf("%s %s on %s", verb, strings.Join(named, ", "), st.m.HostName))
	}
	name := strings.Join(parts, " and ")
	others := func(list []string) []string {
		return slices.DeleteFunc(slices.Clone(list), func(n string) bool { return slices.Contains(named, n) || slices.Contains(st.plan.Remove, n) })
	}
	if more := others(st.sim.added); len(more) > 0 {
		name += ", with " + strings.Join(more, ", ")
	}
	if len(st.sim.upgraded) > 0 {
		name += ", upgrading " + strings.Join(st.sim.upgraded, ", ")
	}
	if more := others(st.sim.removed); len(more) > 0 {
		name += ", also removing " + strings.Join(more, ", ")
	}
	return name
}

// Effects: services of removed packages stop and those of upgraded ones
// restart, packages removed beyond those named go too; configuration files
// stay, so the inverse plan undoes it.
func (st *packagesStep) Effects() changes.Effects {
	e := changes.Effects{Undoable: true}
	for _, unit := range st.sim.stops {
		e.Stops = append(e.Stops, fmt.Sprintf("%s on %s", unit, st.m.HostName))
	}
	for _, unit := range st.sim.restarts {
		e.Stops = append(e.Stops, fmt.Sprintf("%s on %s, which restarts", unit, st.m.HostName))
	}
	for _, n := range st.sim.removed {
		if !slices.Contains(st.plan.Remove, n) {
			e.Stops = append(e.Stops, fmt.Sprintf("the package %s on %s", n, st.m.HostName))
		}
	}
	return e
}

// inLine reads the plan's packages and says how they differ from it.
func (st *packagesStep) inLine(ctx context.Context) error {
	values, err := st.s.runPackages(ctx, st.m, "state", st.plan)
	if err != nil {
		return err
	}
	installed, manual := values["installed"], values["manual"]
	for _, n := range slices.Concat(st.plan.Install, st.plan.Auto) {
		if !slices.Contains(installed, n) {
			return fmt.Errorf("%s is not installed on %s", n, st.m.HostName)
		}
	}
	for _, n := range st.plan.Install {
		if !slices.Contains(manual, n) {
			return fmt.Errorf("%s is not installed by choice on %s", n, st.m.HostName)
		}
	}
	for _, n := range st.plan.Remove {
		if slices.Contains(installed, n) {
			return fmt.Errorf("%s is still installed on %s", n, st.m.HostName)
		}
	}
	return nil
}

func (st *packagesStep) Done(ctx context.Context) (bool, error) {
	return st.inLine(ctx) == nil, nil
}

func (st *packagesStep) Do(ctx context.Context) error {
	if _, err := st.s.runAsLanvoy(ctx, st.m, packagesCommand("apply", st.plan), []byte(packagesScript)); err != nil {
		return fmt.Errorf("change the packages of %s: %w", st.m.HostName, err)
	}
	return nil
}

// Check reads the packages back and records the machine's, so the next
// observation finds what Lanvoy itself changed.
func (st *packagesStep) Check(ctx context.Context) error {
	if err := st.inLine(ctx); err != nil {
		return err
	}
	facts, err := st.s.readNow(ctx, st.m)
	if err != nil || facts.Packages == nil {
		return err
	}
	if _, err := st.s.db.Exec(ctx, "UPDATE live.machines SET packages = $2 WHERE id = $1", st.m.ID, facts.Packages); err != nil {
		return err
	}
	st.s.notify(st.m.ID)
	return nil
}
