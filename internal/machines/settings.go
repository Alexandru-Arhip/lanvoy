package machines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/changes"
)

// The settings of design/features/operating-systems.md beyond the time zone:
// each written, applied and read back.
const (
	// RenameKind gives a machine a new host name. Undoing it gives the old
	// one back.
	RenameKind = "rename-machine"
	// TimeServersKind sets the time servers of machines. Undoing it sets the
	// ones each had.
	TimeServersKind = "set-time-servers"
	// ConsoleKind sends the console of machines to serial, or removes what
	// Lanvoy added for it. Undoing one does the other.
	ConsoleKind = "set-console"

	// MaxTimeServers is the most time servers a machine takes.
	MaxTimeServers = 8
)

// hostNamePattern is one DNS label: the domain comes with DNS.
var hostNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// serverNamePattern is a host name of one or more labels.
var serverNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// RenameParameters name the machine, the host name it has and the one it
// gets. Undoing swaps the two.
type RenameParameters struct {
	Machine int64  `json:"machine"`
	From    string `json:"from"`
	To      string `json:"to"`
}

// MachineServers are the time servers Lanvoy sets on one machine; none
// means the distribution's own.
type MachineServers struct {
	Machine int64    `json:"machine"`
	Servers []string `json:"servers"`
}

// TimeServersParameters name the servers each machine gets and those Lanvoy
// had set there. Undoing swaps the two.
type TimeServersParameters struct {
	Servers []MachineServers `json:"servers"`
	Before  []MachineServers `json:"before"`
}

// ConsoleParameters name the machines, and whether their console goes to
// serial or loses what Lanvoy added for it.
type ConsoleParameters struct {
	Machines []int64 `json:"machines"`
	On       bool    `json:"on"`
}

// renameScript gives the machine a new name, as root, from the old and new
// names on its input, and keeps the name resolving in /etc/hosts, on the
// line holding the old name or else the 127.0.1.1 line. cloud-init leaves a
// name it did not set as it is. It holds no single quote.
const renameScript = `set -euf
IFS= read -r old
IFS= read -r new
found=no
while IFS= read -r line || [ -n "$line" ]; do
  case "$line" in
    "#"*|"") printf "%s\n" "$line"; continue ;;
  esac
  out=""
  changed=no
  for word in $line; do
    case "$word" in
      "$old") word=$new; changed=yes ;;
      "$old".*) word="$new.${word#"$old".}"; changed=yes ;;
    esac
    out="${out:+$out }$word"
  done
  if [ "$changed" = yes ]; then found=yes; printf "%s\n" "$out"; else printf "%s\n" "$line"; fi
done < /etc/hosts > /etc/hosts.lanvoy
if [ "$found" = no ]; then
  if grep -q "^127\.0\.1\.1[[:space:]]" /etc/hosts.lanvoy; then
    sed -i "s/^127\.0\.1\.1[[:space:]].*/127.0.1.1	$new/" /etc/hosts.lanvoy
  else
    printf "127.0.1.1\t%s\n" "$new" >> /etc/hosts.lanvoy
  fi
fi
chmod 644 /etc/hosts.lanvoy
mv /etc/hosts.lanvoy /etc/hosts
hostnamectl set-hostname "$new"
sync`

// nameStateScript prints the host name, and whether it resolves.
const nameStateScript = `hostname
if getent hosts "$(hostname)" >/dev/null; then echo yes; else echo no; fi`

// timesyncdScript sets systemd-timesyncd's servers from its input, as root,
// or gives back the distribution's when there are none. It holds no single
// quote.
const timesyncdScript = `set -eu
servers=$(cat)
file=/etc/systemd/timesyncd.conf.d/50-lanvoy.conf
if [ -n "$servers" ]; then
  install -d -m 755 /etc/systemd/timesyncd.conf.d
  printf "# The time servers Lanvoy sets.\n[Time]\nNTP=%s\n" "$servers" > "$file.new"
  chmod 644 "$file.new"
  mv "$file.new" "$file"
else
  rm -f "$file"
fi
systemctl restart systemd-timesyncd
sync`

// chronyScript sets chrony's servers from its input, as root: in a sources
// file of Lanvoy's own, with the pool and server lines of chrony.conf
// commented out and marked. With none, it gives those lines back. It holds
// no single quote.
const chronyScript = `set -eu
servers=$(cat)
file=/etc/chrony/sources.d/lanvoy.sources
conf=/etc/chrony/chrony.conf
if [ -n "$servers" ]; then
  : > "$file.new"
  for server in $servers; do printf "server %s iburst\n" "$server" >> "$file.new"; done
  chmod 644 "$file.new"
  mv "$file.new" "$file"
  sed -i -E "s/^([[:space:]]*(pool|server)[[:space:]])/#lanvoy# \1/" "$conf"
else
  rm -f "$file"
  sed -i -E "s/^#lanvoy# //" "$conf"
fi
systemctl restart chrony
sync`

// consoleOnScript sends the console to serial from the next start, through
// a GRUB setting of Lanvoy's own, and, on a machine that boots through
// proxmox-boot-tool, whose systemd-boot reads /etc/kernel/cmdline instead,
// there too, noting what it added; then starts a login prompt there now, as
// root. It holds no single quote.
const consoleOnScript = `set -eu
file=/etc/default/grub.d/90-lanvoy-console.cfg
install -d -m 755 /etc/default/grub.d
printf "# Lanvoy sends the console to serial.\nGRUB_CMDLINE_LINUX=\"\$GRUB_CMDLINE_LINUX console=tty0 console=ttyS0,115200\"\n" > "$file.new"
mv "$file.new" "$file"
if command -v update-grub >/dev/null; then
	update-grub 2>&1
fi
if [ -s /etc/kernel/proxmox-boot-uuids ]; then
	if [ -f /etc/kernel/cmdline ] && ! grep -q "console=ttyS0" /etc/kernel/cmdline; then
		printf "%s console=tty0 console=ttyS0,115200\n" "$(cat /etc/kernel/cmdline)" > /etc/kernel/cmdline.new
		mv /etc/kernel/cmdline.new /etc/kernel/cmdline
		printf "console=tty0 console=ttyS0,115200\n" > /etc/kernel/lanvoy-console
	fi
	proxmox-boot-tool refresh 2>&1
fi
systemctl enable --now serial-getty@ttyS0.service 2>&1
sync`

// consoleOffScript removes what Lanvoy added to send the console to serial,
// as root: its GRUB setting, and what it noted adding to
// /etc/kernel/cmdline; the machine's own settings stay. It holds no single
// quote.
const consoleOffScript = `set -eu
file=/etc/default/grub.d/90-lanvoy-console.cfg
noted=/etc/kernel/lanvoy-console
[ -f "$file" ] || [ -f "$noted" ] || exit 0
rm -f "$file"
if command -v update-grub >/dev/null; then
	update-grub 2>&1
fi
if [ -f "$noted" ]; then
	sed -i "s| $(cat "$noted")||" /etc/kernel/cmdline
	rm -f "$noted"
	proxmox-boot-tool refresh 2>&1
fi
systemctl disable serial-getty@ttyS0.service 2>&1 || true
sync`

// isProxmox reports whether m runs Proxmox VE or Proxmox Backup Server,
// whose name is part of their configuration.
func isProxmox(m Machine) bool {
	return slices.ContainsFunc(m.Products, func(p Product) bool {
		return p.Name == "Proxmox VE" || p.Name == "Proxmox Backup Server"
	})
}

// RenameParametersFor returns the parameters that give a machine a host
// name, from the one it has now.
func (s *Service) RenameParametersFor(ctx context.Context, machineID int64, name string) (RenameParameters, error) {
	m, err := s.operable(ctx, machineID, true)
	if err != nil {
		return RenameParameters{}, err
	}
	facts, err := s.readNow(ctx, m)
	if err != nil {
		return RenameParameters{}, err
	}
	return RenameParameters{Machine: machineID, From: facts.HostName, To: strings.TrimSpace(name)}, nil
}

func (s *Service) renameAction(raw json.RawMessage) (changes.Action, error) {
	var p RenameParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	switch {
	case p.Machine == 0:
		return nil, errors.New("renaming needs a machine")
	case !hostNamePattern.MatchString(p.To):
		return nil, fmt.Errorf("%q is not a host name: lowercase letters, digits and hyphens, up to 63, without a domain", p.To)
	case p.From == "":
		return nil, errors.New("renaming needs the name the machine has")
	case p.From == p.To:
		return nil, fmt.Errorf("the machine is named %s already", p.To)
	}
	return &rename{s: s, p: p}, nil
}

type rename struct {
	s *Service
	p RenameParameters
}

func (a *rename) Targets() []string { return []string{machineTarget(a.p.Machine)} }

func (a *rename) Access() bool { return false }

func (a *rename) Undo() (string, any) {
	return RenameKind, RenameParameters{Machine: a.p.Machine, From: a.p.To, To: a.p.From}
}

func (a *rename) Steps(ctx context.Context) ([]changes.Step, error) {
	m, err := a.s.operable(ctx, a.p.Machine, true)
	if err != nil {
		return nil, err
	}
	if isProxmox(m) {
		return nil, fmt.Errorf("%s runs Proxmox, whose host name its guests' configuration, certificates and cluster rely on; Lanvoy does not rename it", m.HostName)
	}
	facts, err := a.s.readNow(ctx, m)
	if err != nil {
		return nil, err
	}
	if facts.HostName != a.p.From && facts.HostName != a.p.To {
		return nil, fmt.Errorf("%s is named %s now, not %s; preview the change again", m.HostName, facts.HostName, a.p.From)
	}
	steps := []changes.Step{&renameStep{s: a.s, m: m, p: a.p}}
	// The new name needs its records in the DNS of each subnet with a
	// domain.
	dns, err := a.s.dnsStepFor(ctx, m, a.p.To, nil)
	if err != nil {
		return nil, err
	}
	if dns != nil {
		steps = append(steps, dns)
	}
	return steps, nil
}

// renameStep writes the new name, applies it and reads it back.
type renameStep struct {
	s *Service
	m Machine
	p RenameParameters
}

func (st *renameStep) Name() string {
	return fmt.Sprintf("Rename %s to %s", st.p.From, st.p.To)
}

// Effects: the old name can be given back, and nothing stops.
func (st *renameStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

// named reads the machine's name, and why it is not the one asked for, if
// it is not.
func (st *renameStep) named(ctx context.Context) (string, error) {
	out, err := st.s.runAsLanvoy(ctx, st.m, nameStateScript, nil)
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for len(lines) < 2 {
		lines = append(lines, "")
	}
	switch {
	case lines[0] != st.p.To:
		return lines[0], fmt.Errorf("the machine is named %s, not %s", lines[0], st.p.To)
	case lines[1] != "yes":
		return lines[0], fmt.Errorf("the name %s does not resolve on the machine", st.p.To)
	}
	return lines[0], nil
}

func (st *renameStep) Done(ctx context.Context) (bool, error) {
	_, err := st.named(ctx)
	return err == nil, nil
}

func (st *renameStep) Do(ctx context.Context) error {
	if _, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, renameScript), []byte(st.p.From+"\n"+st.p.To+"\n")); err != nil {
		return fmt.Errorf("rename %s: %w", st.p.From, err)
	}
	return nil
}

// Check reads the name back and records it, so the next observation finds
// what Lanvoy itself changed.
func (st *renameStep) Check(ctx context.Context) error {
	name, err := st.named(ctx)
	if err != nil {
		return err
	}
	if _, err := st.s.db.Exec(ctx, "UPDATE live.machines SET host_name = $2 WHERE id = $1", st.m.ID, name); err != nil {
		return err
	}
	st.s.notify(st.m.ID)
	return nil
}

// CheckTimeServers checks the time servers an engineer asks for: host
// names or IP addresses, at most MaxTimeServers, each once.
func CheckTimeServers(servers []string) ([]string, error) {
	var list []string
	for _, server := range servers {
		server = strings.ToLower(strings.TrimSpace(server))
		if server == "" {
			continue
		}
		if net.ParseIP(server) == nil && !serverNamePattern.MatchString(server) {
			return nil, fmt.Errorf("%q is neither a host name nor an IP address", server)
		}
		if slices.Contains(list, server) {
			return nil, fmt.Errorf("%s is given twice", server)
		}
		list = append(list, server)
	}
	if len(list) > MaxTimeServers {
		return nil, fmt.Errorf("a machine takes at most %d time servers", MaxTimeServers)
	}
	if list == nil {
		list = []string{}
	}
	return list, nil
}

// TimeServersParametersFor returns the parameters that set servers on
// machines, from those Lanvoy set on each before.
func (s *Service) TimeServersParametersFor(ctx context.Context, machines []int64, servers []string) (TimeServersParameters, error) {
	list, err := CheckTimeServers(servers)
	if err != nil {
		return TimeServersParameters{}, err
	}
	if err := checkMachines(machines); err != nil {
		return TimeServersParameters{}, err
	}
	var p TimeServersParameters
	for _, id := range machines {
		m, err := s.operable(ctx, id, true)
		if err != nil {
			return TimeServersParameters{}, err
		}
		facts, err := s.readNow(ctx, m)
		if err != nil {
			return TimeServersParameters{}, err
		}
		if facts.Settings == nil {
			return TimeServersParameters{}, fmt.Errorf("the settings of %s cannot be read", m.HostName)
		}
		p.Servers = append(p.Servers, MachineServers{Machine: id, Servers: list})
		p.Before = append(p.Before, MachineServers{Machine: id, Servers: facts.Settings.LanvoyTimeServers})
	}
	return p, nil
}

func (s *Service) timeServersAction(raw json.RawMessage) (changes.Action, error) {
	var p TimeServersParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if len(p.Before) != len(p.Servers) {
		return nil, errors.New("the servers each machine had are missing")
	}
	var ids []int64
	for i, ms := range p.Servers {
		if p.Before[i].Machine != ms.Machine {
			return nil, errors.New("the servers each machine had are for other machines")
		}
		for _, list := range [][]string{ms.Servers, p.Before[i].Servers} {
			if checked, err := CheckTimeServers(list); err != nil || !slices.Equal(checked, nonNilKeys(list)) {
				return nil, fmt.Errorf("%q are not time servers Lanvoy takes", list)
			}
		}
		ids = append(ids, ms.Machine)
	}
	if err := checkMachines(ids); err != nil {
		return nil, err
	}
	return &setTimeServers{s: s, p: p}, nil
}

type setTimeServers struct {
	s *Service
	p TimeServersParameters
}

func (a *setTimeServers) Targets() []string {
	ids := make([]int64, len(a.p.Servers))
	for i, ms := range a.p.Servers {
		ids[i] = ms.Machine
	}
	return machineTargets(ids)
}

func (a *setTimeServers) Access() bool { return false }

func (a *setTimeServers) Undo() (string, any) {
	return TimeServersKind, TimeServersParameters{Servers: a.p.Before, Before: a.p.Servers}
}

func (a *setTimeServers) Steps(ctx context.Context) ([]changes.Step, error) {
	steps := make([]changes.Step, 0, len(a.p.Servers))
	for i, want := range a.p.Servers {
		m, err := a.s.operable(ctx, want.Machine, true)
		if err != nil {
			return nil, err
		}
		facts, err := a.s.readNow(ctx, m)
		if err != nil {
			return nil, err
		}
		settings := facts.Settings
		switch {
		case settings == nil:
			return nil, fmt.Errorf("the settings of %s cannot be read", m.HostName)
		case settings.TimeDaemon != "chrony" && settings.TimeDaemon != "timesyncd":
			return nil, fmt.Errorf("%s keeps its time with neither chrony nor systemd-timesyncd", m.HostName)
		case !slices.Equal(nonNilKeys(settings.LanvoyTimeServers), nonNilKeys(a.p.Before[i].Servers)) &&
			!slices.Equal(nonNilKeys(settings.LanvoyTimeServers), nonNilKeys(want.Servers)):
			return nil, fmt.Errorf("the time servers of %s changed since the preview; preview the change again", m.HostName)
		}
		steps = append(steps, &timeServersStep{s: a.s, m: m, daemon: settings.TimeDaemon, servers: nonNilKeys(want.Servers)})
	}
	return steps, nil
}

// timeServersStep sets one machine's time servers and reads them back.
type timeServersStep struct {
	s       *Service
	m       Machine
	daemon  string
	servers []string
}

func (st *timeServersStep) Name() string {
	if len(st.servers) == 0 {
		return fmt.Sprintf("Give %s back the distribution's time servers", st.m.HostName)
	}
	return fmt.Sprintf("Set the time servers of %s to %s", st.m.HostName, strings.Join(st.servers, ", "))
}

// Effects: the servers before can be set back, and nothing stops.
func (st *timeServersStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

// readBack reads the servers the machine is set to use, and says how they
// differ from those asked for.
func (st *timeServersStep) readBack(ctx context.Context) (*Settings, error) {
	facts, err := st.s.readNow(ctx, st.m)
	if err != nil {
		return nil, err
	}
	got := facts.Settings
	switch {
	case got == nil:
		return nil, errors.New("the settings cannot be read")
	case !slices.Equal(nonNilKeys(got.LanvoyTimeServers), st.servers):
		return got, fmt.Errorf("the time servers Lanvoy set read %q, not %q", got.LanvoyTimeServers, st.servers)
	case len(st.servers) > 0 && !slices.Equal(got.TimeServers, st.servers):
		return got, fmt.Errorf("%s uses the time servers %q, not %q", st.daemon, got.TimeServers, st.servers)
	case len(st.servers) == 0 && len(got.TimeServers) == 0:
		return got, fmt.Errorf("%s has no time servers left", st.daemon)
	}
	return got, nil
}

func (st *timeServersStep) Done(ctx context.Context) (bool, error) {
	_, err := st.readBack(ctx)
	return err == nil, nil
}

func (st *timeServersStep) Do(ctx context.Context) error {
	script := timesyncdScript
	if st.daemon == "chrony" {
		script = chronyScript
	}
	if _, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, script), []byte(strings.Join(st.servers, " "))); err != nil {
		return fmt.Errorf("set the time servers of %s: %w", st.m.HostName, err)
	}
	return nil
}

// Check reads the servers back and records them, so the next observation
// finds what Lanvoy itself changed.
func (st *timeServersStep) Check(ctx context.Context) error {
	got, err := st.readBack(ctx)
	if err != nil {
		return err
	}
	return st.s.recordSettings(ctx, st.m, got)
}

// recordSettings records settings read back from m.
func (s *Service) recordSettings(ctx context.Context, m Machine, settings *Settings) error {
	if _, err := s.db.Exec(ctx, "UPDATE live.machines SET settings = $2 WHERE id = $1", m.ID, settings); err != nil {
		return err
	}
	s.notify(m.ID)
	return nil
}

func (s *Service) consoleAction(raw json.RawMessage) (changes.Action, error) {
	var p ConsoleParameters
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if err := checkMachines(p.Machines); err != nil {
		return nil, err
	}
	return &setConsole{s: s, p: p}, nil
}

type setConsole struct {
	s *Service
	p ConsoleParameters
}

func (a *setConsole) Targets() []string { return machineTargets(a.p.Machines) }

func (a *setConsole) Access() bool { return false }

func (a *setConsole) Undo() (string, any) {
	return ConsoleKind, ConsoleParameters{Machines: a.p.Machines, On: !a.p.On}
}

func (a *setConsole) Steps(ctx context.Context) ([]changes.Step, error) {
	steps := make([]changes.Step, 0, len(a.p.Machines))
	for _, id := range a.p.Machines {
		m, err := a.s.operable(ctx, id, true)
		if err != nil {
			return nil, err
		}
		facts, err := a.s.readNow(ctx, m)
		if err != nil {
			return nil, err
		}
		if facts.Settings == nil {
			return nil, fmt.Errorf("the settings of %s cannot be read", m.HostName)
		}
		steps = append(steps, &consoleStep{s: a.s, m: m, on: a.p.On})
	}
	return steps, nil
}

// consoleStep sends one machine's console to serial, or removes what Lanvoy
// added for it, and reads it back.
type consoleStep struct {
	s  *Service
	m  Machine
	on bool
}

func (st *consoleStep) Name() string {
	if st.on {
		return fmt.Sprintf("Send the console of %s to serial, with a login prompt there now and kernel messages from the next restart", st.m.HostName)
	}
	return fmt.Sprintf("Remove what Lanvoy added to send the console of %s to serial; the machine's own settings stay", st.m.HostName)
}

// Effects: one is undone by the other, and nothing stops.
func (st *consoleStep) Effects() changes.Effects { return changes.Effects{Undoable: true} }

func (st *consoleStep) readBack(ctx context.Context) (*Settings, error) {
	facts, err := st.s.readNow(ctx, st.m)
	if err != nil {
		return nil, err
	}
	got := facts.Settings
	switch {
	case got == nil:
		return nil, errors.New("the settings cannot be read")
	case st.on && !got.Console.On():
		return got, fmt.Errorf("the console reads %s", got.Console.text())
	case !st.on && got.Console.Lanvoy:
		return got, errors.New("the console setting Lanvoy added is still there")
	}
	return got, nil
}

func (st *consoleStep) Done(ctx context.Context) (bool, error) {
	_, err := st.readBack(ctx)
	return err == nil, nil
}

func (st *consoleStep) Do(ctx context.Context) error {
	script := consoleOffScript
	if st.on {
		script = consoleOnScript
	}
	if _, err := st.s.runAsLanvoy(ctx, st.m, asRoot(AccountName, script), nil); err != nil {
		return fmt.Errorf("set the console of %s: %w", st.m.HostName, err)
	}
	return nil
}

func (st *consoleStep) Check(ctx context.Context) error {
	got, err := st.readBack(ctx)
	if err != nil {
		return err
	}
	return st.s.recordSettings(ctx, st.m, got)
}
