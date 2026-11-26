package machines

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"regexp"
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

	// BootID changes at every start, so a new one means a restart.
	BootID string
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
`

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// read reads a machine's facts.
func read(ctx context.Context, m sshconn.Machine) (Facts, error) {
	out, err := m.Run(ctx, readScript, nil)
	if err != nil {
		return Facts{}, fmt.Errorf("read the machine: %w", err)
	}
	values := map[string]string{}
	lines := bufio.NewScanner(bytes.NewReader(out))
	for lines.Scan() {
		if key, value, ok := strings.Cut(lines.Text(), "="); ok {
			values[key] = strings.TrimSpace(value)
		}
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
