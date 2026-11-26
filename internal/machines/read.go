package machines

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// Facts is what Lanvoy reads from a machine's operating system.
type Facts struct {
	SystemUUID   string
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

	// BootID changes at every start, so a new one means a restart.
	BootID string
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

// readScript prints one fact per line. The system UUID needs root, so an
// account other than root reads it through sudo.
const readScript = `uuid_file=/sys/class/dmi/id/product_uuid
if [ "$(id -u)" -eq 0 ]; then uuid=$(cat "$uuid_file"); else uuid=$(sudo -n cat "$uuid_file"); fi
. /etc/os-release
printf 'system_uuid=%s\n' "$uuid"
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
`

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// read reads a machine's facts.
func read(ctx context.Context, m sshconn.Machine) (Facts, error) {
	out, err := m.Run(ctx, readScript, nil)
	if err != nil {
		return Facts{}, fmt.Errorf("read the machine: %w", err)
	}
	values := map[string]string{}
	var users []LocalUser
	lines := bufio.NewScanner(bytes.NewReader(out))
	for lines.Scan() {
		key, value, ok := strings.Cut(lines.Text(), "=")
		if !ok {
			continue
		}
		if key == "user" {
			users = append(users, parseUser(value, time.Now()))
			continue
		}
		values[key] = strings.TrimSpace(value)
	}

	f := Facts{
		SystemUUID:   strings.ToLower(values["system_uuid"]),
		HostName:     values["host_name"],
		Distribution: values["distribution"],
		Version:      values["version"],
		Kernel:       values["kernel"],
		TimeZone:     values["time_zone"],
		BootID:       values["boot_id"],
		Products:     []Product{},
	}
	if values["users_read"] == "yes" {
		f.Users = append([]LocalUser{}, users...)
	}
	for _, p := range products {
		if v := values[p.key]; v != "" {
			f.Products = append(f.Products, Product{Name: p.name, Version: v})
		}
	}
	if !uuidPattern.MatchString(f.SystemUUID) {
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
