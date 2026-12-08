package machines

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/management"
	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// Facts is what Lanvoy reads from a machine's operating system.
type Facts struct {
	SystemUUID string
	// SerialNumber is the system's, as its firmware gives it; empty where
	// it gives none.
	SerialNumber string
	HostName     string
	Distribution string
	Version      string
	Kernel       string
	StartedAt    time.Time
	TimeZone     string
	// Products are what the machine runs beyond its distribution; nil
	// until read.
	Products []Product
	// Users are the machine's local users, UID 1000 and up; nil until read.
	Users []LocalUser
	// Settings are the time servers and the console; nil until read.
	Settings *Settings
	// Packages are those installed by choice; nil until read.
	Packages *Packages
	// updates are what the read found of updates; nil until read.
	updates *updatesRead
	// Network is what the read found of its network; nil until read.
	Network *Network
	// Services are its daemons and failed units; nil until read.
	Services *SystemServices
	// Docker is what the read found of Docker Engine; nil without it, or
	// until read.
	Docker *Docker

	// BootID changes at every start, so a new one means a restart.
	BootID string

	// Maker and Model are what its firmware gives; Virtualization, what its
	// system runs on, as systemd-detect-virt reports it: "none" on
	// hardware, empty where unknown.
	Maker, Model, Virtualization string
	// Hardware is what its system reads of its processors, memory, disks
	// and network cards; nil until read.
	Hardware *management.Hardware
}

// LocalUser is a local user on a machine: a person's account Lanvoy keeps,
// or one it only shows.
type LocalUser struct {
	Name    string   `json:"name"`
	Comment string   `json:"comment"`
	Lanvoy  bool     `json:"lanvoy"`  // Lanvoy keeps it: its comment ends with LanvoyMark.
	Expired bool     `json:"expired"` // No one signs in with it.
	Keys    []string `json:"keys"`    // Its SSH keys' fingerprints.
	// Local is whether Lanvoy created it as a local user, as the record
	// says; reading a machine does not tell.
	Local bool `json:"-"`
}

// LanvoyMark ends the comment of every account Lanvoy keeps for a person.
const LanvoyMark = "(Lanvoy)"

// usersText writes a user as the history shows it.
func (u LocalUser) text() string {
	state := "active"
	if u.Expired {
		state = "expired"
	}
	keys := "no keys"
	if len(u.Keys) > 0 {
		keys = "keys " + strings.Join(u.Keys, ", ")
	}
	return state + ", " + keys
}

// Settings are what Lanvoy reads of a machine's time servers and console.
type Settings struct {
	// TimeDaemon keeps the time: chrony, timesyncd, or none.
	TimeDaemon string `json:"time_daemon"`
	// TimeServers are the servers it is set to use.
	TimeServers []string `json:"time_servers"`
	// LanvoyTimeServers are the ones Lanvoy set; none means the
	// distribution's own.
	LanvoyTimeServers []string `json:"lanvoy_time_servers"`
	Console           Console  `json:"console"`
	// Resolvers are the DNS servers it uses; nil until read.
	// LanvoyResolvers are the ones Lanvoy set; none means the machine's own.
	Resolvers       []string `json:"resolvers"`
	LanvoyResolvers []string `json:"lanvoy_resolvers"`
}

// readResolversShell prints the DNS servers the machine uses, as
// systemd-resolved has them where it runs, or else /etc/resolv.conf, and
// those Lanvoy set.
const readResolversShell = `if systemctl is-active --quiet systemd-resolved 2>/dev/null && command -v resolvectl >/dev/null 2>&1; then
  printf 'resolvers=%s\n' "$(resolvectl dns 2>/dev/null | sed 's/^[^:]*://' | tr ' ' '\n' | grep -E '^[0-9]+([.][0-9]+){3}$' | sort -u | tr '\n' ' ')"
else
  printf 'resolvers=%s\n' "$(awk '$1 == "nameserver" {print $2}' /etc/resolv.conf 2>/dev/null | grep -E '^[0-9]+([.][0-9]+){3}$' | tr '\n' ' ')"
fi
if [ -r /var/lib/lanvoy/network/resolvers.json ]; then
  printf 'resolvers_lanvoy=%s\n' "$(tr -d '\n' </var/lib/lanvoy/network/resolvers.json)"
fi
`

// resolversText writes the DNS servers as the history shows them; nothing
// until read.
func (s *Settings) resolversText() string {
	if s == nil || s.Resolvers == nil {
		return ""
	}
	if len(s.Resolvers) == 0 {
		return "none"
	}
	return strings.Join(s.Resolvers, ", ")
}

// Console is whether the console goes to the serial port.
type Console struct {
	// Boot is what writes the kernel's command line: grub, or
	// proxmox-boot-tool, whose systemd-boot reads /etc/kernel/cmdline.
	Boot   string `json:"boot"`
	Next   bool   `json:"next"`   // From the next start.
	Now    bool   `json:"now"`    // In this start.
	Getty  bool   `json:"getty"`  // A login prompt waits on the port.
	Lanvoy bool   `json:"lanvoy"` // Lanvoy's own setting sends it there.
}

// On is whether the console goes to serial from the next start, with a
// login prompt.
func (c Console) On() bool { return c.Next && c.Getty }

// text writes the console as the history shows it.
func (c Console) text() string {
	var state string
	switch {
	case c.Next && c.Now:
		state = "on"
	case c.Next:
		state = "on from the next restart"
	case c.Now:
		state = "on until the next restart"
	default:
		return "off"
	}
	if !c.Getty {
		state += ", without a login prompt"
	}
	if c.Lanvoy {
		state += ", by Lanvoy"
	}
	return state
}

// timeServersText writes the time servers as the history shows them.
func (s *Settings) timeServersText() string {
	if s == nil {
		return ""
	}
	if len(s.TimeServers) == 0 {
		return "none"
	}
	return strings.Join(s.TimeServers, ", ")
}

// ConsoleText writes the console as the history shows it.
func (s *Settings) ConsoleText() string {
	if s == nil {
		return ""
	}
	return s.Console.text()
}

// Product is software that makes a machine more than its distribution, such
// as Proxmox VE on Debian, with its version.
type Product struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// products are the products Lanvoy reads: each from the package whose
// version is the product's, as the product itself reports it.
var products = []struct{ key, name string }{
	{"proxmox_ve", "Proxmox VE"},                       // pve-manager, as pveversion shows.
	{"proxmox_backup_server", "Proxmox Backup Server"}, // proxmox-backup-server.
}

// productsText writes products on one line, "none" for none, and nothing
// for products not read yet.
func productsText(list []Product) string {
	if list == nil {
		return ""
	}
	if len(list) == 0 {
		return "none"
	}
	parts := make([]string, len(list))
	for i, p := range list {
		parts[i] = p.Name + " " + p.Version
	}
	return strings.Join(parts, ", ")
}

// readScript prints one fact per line. The system UUID and serial number
// need root, so an account other than root reads them through sudo. A
// container has no firmware of its own, and would read its host's, so it
// reads none: its cluster identifies it.
const readScript = `uuid_file=/sys/class/dmi/id/product_uuid
serial_file=/sys/class/dmi/id/product_serial
if [ "$(id -u)" -eq 0 ]; then as_root=; else as_root="sudo -n"; fi
if systemd-detect-virt --container --quiet 2>/dev/null; then
  uuid=
  serial=
else
  uuid=$($as_root cat "$uuid_file")
  serial=$($as_root cat "$serial_file" 2>/dev/null || true)
fi
. /etc/os-release
printf 'system_uuid=%s\n' "$uuid"
printf 'serial_number=%s\n' "$serial"
printf 'host_name=%s\n' "$(hostname)"
printf 'distribution=%s\n' "$ID"
printf 'version=%s\n' "${VERSION_ID:-}"
printf 'kernel=%s\n' "$(uname -r)"
printf 'started=%s\n' "$(awk '/^btime/ {print $2}' /proc/stat)"
printf 'time_zone=%s\n' "$(timedatectl show --property=Timezone --value 2>/dev/null || cat /etc/timezone)"
printf 'boot_id=%s\n' "$(cat /proc/sys/kernel/random/boot_id)"
installed() { dpkg-query -W -f='${db:Status-Abbrev} ${Version}' "$1" 2>/dev/null | awk '$1 == "ii" {print $2}'; }
printf 'proxmox_ve=%s\n' "$(installed pve-manager)"
printf 'proxmox_backup_server=%s\n' "$(installed proxmox-backup-server)"
users='getent passwd | while IFS=: read -r name pw uid gid comment home shell; do
  [ "$uid" -ge 1000 ] && [ "$uid" -lt 65534 ] || continue
  expires=$(getent shadow "$name" | cut -d: -f8)
  keys=$(ssh-keygen -lf "$home/.ssh/authorized_keys" 2>/dev/null | cut -d" " -f2 | tr "\n" ",")
  printf "user=%s|%s|%s|%s\n" "$name" "$comment" "$expires" "$keys"
done'
if [ "$(id -u)" -eq 0 ]; then sh -c "$users"; else sudo -n sh -c "$users"; fi
printf 'users_read=yes\n'
if systemctl is-active --quiet chrony 2>/dev/null; then
  printf 'time_daemon=chrony\n'
  printf 'time_servers=%s\n' "$(grep -hsE '^[[:space:]]*(server|pool)[[:space:]]' /etc/chrony/chrony.conf /etc/chrony/sources.d/*.sources /etc/chrony/conf.d/*.conf | awk '{print $2}' | tr '\n' ' ')"
  printf 'time_lanvoy=%s\n' "$(awk '$1 == "server" {print $2}' /etc/chrony/sources.d/lanvoy.sources 2>/dev/null | tr '\n' ' ')"
elif systemctl is-active --quiet systemd-timesyncd 2>/dev/null; then
  servers=$(timedatectl show-timesync --property=SystemNTPServers --value 2>/dev/null)
  [ -n "$servers" ] || servers=$(timedatectl show-timesync --property=FallbackNTPServers --value 2>/dev/null)
  printf 'time_daemon=timesyncd\n'
  printf 'time_servers=%s\n' "$servers"
  printf 'time_lanvoy=%s\n' "$(sed -n 's/^NTP=//p' /etc/systemd/timesyncd.conf.d/50-lanvoy.conf 2>/dev/null)"
else
  printf 'time_daemon=none\ntime_servers=\ntime_lanvoy=\n'
fi
if [ -s /etc/kernel/proxmox-boot-uuids ] && [ -e /sys/firmware/efi/efivars/LoaderInfo-4a67b082-0a4c-41cf-b6c7-440b29bb8c4f ]; then
  boot=proxmox-boot-tool
  next=$(cat /etc/kernel/cmdline 2>/dev/null)
else
  boot=grub
  next=$( (cat /boot/grub/grub.cfg 2>/dev/null || sudo -n cat /boot/grub/grub.cfg 2>/dev/null) | grep -m1 -E '^[[:space:]]*linux[[:space:]]')
fi
has_serial() { case "$1" in *console=ttyS0*) echo yes ;; *) echo no ;; esac; }
lanvoy=no
if [ -f /etc/default/grub.d/90-lanvoy-console.cfg ] || [ -f /etc/kernel/lanvoy-console ]; then lanvoy=yes; fi
printf 'console=%s %s %s %s %s\n' "$boot" "$(has_serial "$next")" "$(has_serial "$(cat /proc/cmdline)")" "$(systemctl is-active serial-getty@ttyS0 2>/dev/null)" "$lanvoy"
printf 'settings_read=yes\n'
` + readHardwareShell + readPackagesShell + readUpdatesShell + readNetworkShell + readResolversShell + readServicesShell + readDockerShell

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// read reads a machine's facts.
func read(ctx context.Context, m sshconn.Machine) (Facts, error) {
	out, err := m.Run(ctx, readScript, nil)
	if err != nil {
		return Facts{}, fmt.Errorf("read the machine: %w", err)
	}
	values := map[string]string{}
	var users []LocalUser
	var chosen []Package
	var upgrades, services, containers []string
	parts := map[string][]string{}
	lines := bufio.NewScanner(bytes.NewReader(out))
	for lines.Scan() {
		key, value, ok := strings.Cut(lines.Text(), "=")
		if !ok {
			continue
		}
		if hardwareLines[key] {
			parts[key] = append(parts[key], value)
			continue
		}
		if key == "user" {
			users = append(users, parseUser(value, time.Now()))
			continue
		}
		if key == "dpkg_upgrade" {
			upgrades = append(upgrades, value)
			continue
		}
		if key == "service" {
			services = append(services, value)
			continue
		}
		if key == "container" {
			containers = append(containers, value)
			continue
		}
		if key == "origin" {
			name, origin, _ := strings.Cut(value, "|")
			chosen = append(chosen, Package{Name: name, Origin: origin})
			continue
		}
		values[key] = strings.TrimSpace(value)
	}

	f := Facts{
		SystemUUID:   strings.ToLower(values["system_uuid"]),
		SerialNumber: values["serial_number"],
		HostName:     values["host_name"],
		Distribution: values["distribution"],
		Version:      values["version"],
		Kernel:       values["kernel"],
		TimeZone:     values["time_zone"],
		BootID:       values["boot_id"],
		Products:     []Product{},

		Maker: values["maker"], Model: values["model"], Virtualization: values["virtualization"],
	}
	if values["hardware_read"] == "yes" {
		f.Hardware = parseHardware(parts, values["memory_bytes"])
	}
	if values["users_read"] == "yes" {
		f.Users = append([]LocalUser{}, users...)
	}
	if values["settings_read"] == "yes" {
		f.Settings = parseSettings(values)
	}
	if values["network_read"] == "yes" {
		if f.Network, err = parseNetwork(values); err != nil {
			return Facts{}, err
		}
	}
	if values["updates_read"] == "yes" {
		f.updates = parseUpdatesRead(values, upgrades)
	}
	if values["services_read"] == "yes" {
		f.Services = parseServices(values["service_state"], services)
	}
	if values["docker_read"] == "yes" {
		f.Docker = parseDocker(values["docker_server"], containers)
	}
	if values["packages_read"] == "yes" {
		slices.SortFunc(chosen, func(a, b Package) int { return strings.Compare(a.Name, b.Name) })
		f.Packages = &Packages{Chosen: append([]Package{}, chosen...), Proxmox: append([]string{}, strings.Fields(values["proxmox_repositories"])...)}
	}
	for _, p := range products {
		if v := values[p.key]; v != "" {
			f.Products = append(f.Products, Product{Name: p.name, Version: v})
		}
	}
	if !uuidPattern.MatchString(f.SystemUUID) && (f.SystemUUID != "" || !Container(f.Virtualization)) {
		return Facts{}, fmt.Errorf("the machine reports no usable system UUID: %q", values["system_uuid"])
	}
	started, err := strconv.ParseInt(values["started"], 10, 64)
	if err != nil {
		return Facts{}, fmt.Errorf("read when the machine started: %q", values["started"])
	}
	f.StartedAt = time.Unix(started, 0).UTC()
	for name, value := range map[string]string{
		"host name": f.HostName, "distribution": f.Distribution, "kernel": f.Kernel, "time zone": f.TimeZone,
		"boot ID": f.BootID,
	} {
		if value == "" {
			return Facts{}, fmt.Errorf("the machine reports no %s", name)
		}
	}
	return f, nil
}

// packageDifferences lists the packages installed or removed by choice since
// the record last held them. Their versions change with updates, which are
// no package's own change.
func packageDifferences(held, read *Packages) []difference {
	if held == nil || read == nil {
		return nil
	}
	names := func(p *Packages) map[string]bool {
		m := map[string]bool{}
		for _, c := range p.Chosen {
			m[c.Name] = true
		}
		return m
	}
	before, after := names(held), names(read)
	var found []difference
	for _, c := range read.Chosen {
		if !before[c.Name] {
			found = append(found, difference{"package " + c.Name, "none", "installed"})
		}
	}
	for _, c := range held.Chosen {
		if !after[c.Name] {
			found = append(found, difference{"package " + c.Name, "installed", "none"})
		}
	}
	return found
}

// parseSettings reads the settings lines of the read script.
func parseSettings(values map[string]string) *Settings {
	s := &Settings{
		TimeDaemon:        values["time_daemon"],
		TimeServers:       append([]string{}, strings.Fields(values["time_servers"])...),
		LanvoyTimeServers: append([]string{}, strings.Fields(values["time_lanvoy"])...),
	}
	console := strings.Fields(values["console"])
	for len(console) < 5 {
		console = append(console, "")
	}
	s.Console = Console{
		Boot: console[0], Next: console[1] == "yes", Now: console[2] == "yes",
		Getty: console[3] == "active", Lanvoy: console[4] == "yes",
	}
	if text, ok := values["resolvers"]; ok {
		s.Resolvers = append([]string{}, strings.Fields(text)...)
	}
	s.LanvoyResolvers = []string{}
	var lanvoy Resolvers
	if json.Unmarshal([]byte(values["resolvers_lanvoy"]), &lanvoy) == nil {
		s.LanvoyResolvers = append(s.LanvoyResolvers, lanvoy.Servers...)
	}
	return s
}

// parseUser reads a user line of the read script: name, comment, the day the
// account expires, counted from 1970, and its keys' fingerprints.
func parseUser(line string, now time.Time) LocalUser {
	parts := strings.SplitN(line, "|", 4)
	for len(parts) < 4 {
		parts = append(parts, "")
	}
	u := LocalUser{Name: parts[0], Comment: parts[1], Keys: []string{}}
	u.Lanvoy = strings.HasSuffix(strings.TrimSpace(u.Comment), LanvoyMark)
	if day, err := strconv.ParseInt(strings.TrimSpace(parts[2]), 10, 64); err == nil {
		u.Expired = day <= now.Unix()/86400
	}
	for _, k := range strings.Split(parts[3], ",") {
		if k = strings.TrimSpace(k); k != "" {
			u.Keys = append(u.Keys, k)
		}
	}
	return u
}

// userDifferences lists the users that changed between two readings, one
// difference each. Users the record did not hold yet are no difference.
// Lanvoy's own account and the emergency account are Lanvoy's doing, and
// count as no difference.
func userDifferences(held, read []LocalUser) []difference {
	if held == nil {
		return nil
	}
	own := func(u LocalUser) bool { return u.Name == AccountName || u.Name == EmergencyAccount }
	held = slices.DeleteFunc(slices.Clone(held), own)
	read = slices.DeleteFunc(slices.Clone(read), own)
	before := map[string]LocalUser{}
	for _, u := range held {
		before[u.Name] = u
	}
	var found []difference
	seen := map[string]bool{}
	for _, u := range read {
		seen[u.Name] = true
		b, ok := before[u.Name]
		switch {
		case !ok:
			found = append(found, difference{"user " + u.Name, "none", u.text()})
		case b.text() != u.text():
			found = append(found, difference{"user " + u.Name, b.text(), u.text()})
		}
	}
	for _, u := range held {
		if !seen[u.Name] {
			found = append(found, difference{"user " + u.Name, u.text(), "none"})
		}
	}
	return found
}

// Container reports whether a system runs in a container, as
// systemd-detect-virt names them.
func Container(virtualization string) bool {
	switch virtualization {
	case "openvz", "lxc", "lxc-libvirt", "systemd-nspawn", "docker", "podman", "rkt", "wsl", "proot", "pouch":
		return true
	}
	return false
}
