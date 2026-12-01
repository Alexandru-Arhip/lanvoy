package boot

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// readScript tells, as root in the started image: the hardware identity,
// from the firmware's tables; the card that reached the gateway, or Lanvoy,
// which holds the image's address, by its name now, since udev may rename a
// card after it came up; each network card's port; the disks, as lsblk
// sees them once the image's medium is there and udev has settled; and the
// signatures wipefs lists on each, or a question mark where it cannot read
// the disk.
const readScript = `set -eu
dmi=/sys/class/dmi/id
for field in product_uuid product_serial sys_vendor product_name; do
	printf '%s=%s\n' "$field" "$(tr -d '\n' <"$dmi/$field" 2>/dev/null || true)"
done
address=$(sed -n 's/^address=//p' /etc/lanvoy-boot/settings | head -n 1)
printf 'reached=%s\n' "$(` + reachedScript + `)"
for path in /sys/class/net/*; do
	[ -e "$path/device" ] || continue
	printf 'card=%s %s\n' "${path##*/}" "$(cat "$path/address")"
done
` + mediumScript + `
udevadm settle --timeout=10 || true
echo '--- lsblk'
lsblk --json --bytes --output NAME,TYPE,SIZE,MODEL,SERIAL,TRAN,ROTA,LABEL,FSTYPE,PTTYPE
echo '--- signatures'
for disk in $(lsblk --nodeps --noheadings --output NAME,TYPE | awk '$2 == "disk" {print $1}'); do
	if found=$(wipefs --noheadings --output TYPE "/dev/$disk" 2>/dev/null); then
		printf '%s %s\n' "$disk" "$(printf '%s' "$found" | tr '\n' ' ')"
	else
		printf '%s ?\n' "$disk"
	fi
done
`

// reachedScript prints the card that holds $address, the image's.
const reachedScript = `ip -o address show | awk -v a="${address%/*}" '{ split($4, p, "/"); if (p[1] == a) { print $2; exit } }'`

// mediumScript waits for the image's own medium, labeled by udev, until 30
// seconds after the image started. The image may answer sooner than its
// medium appears: a USB stick comes a second after its port, as usb-storage
// waits that long before reading it. A medium taken out since is not
// waited for.
const mediumScript = `while ! lsblk --noheadings --list --output LABEL | grep -qxE 'LANVOY_BOOT|LANVOYBOOT' && [ "$(cut -d. -f1 /proc/uptime)" -lt 30 ]; do
	sleep 1
done`

// bootLabels are the image's own labels: the hybrid image's, on a USB
// stick's whole disk, and its boot partition's.
var bootLabels = map[string]bool{"LANVOY_BOOT": true, "LANVOYBOOT": true}

type device struct {
	Name     string          `json:"name"`
	Type     string          `json:"type"`
	Size     int64           `json:"size"`
	Model    *string         `json:"model"`
	Serial   *string         `json:"serial"`
	Tran     *string         `json:"tran"`
	Rota     json.RawMessage `json:"rota"`
	Label    *string         `json:"label"`
	FSType   *string         `json:"fstype"`
	PTType   *string         `json:"pttype"`
	Children []device        `json:"children"`
}

func text(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

// bootMedium reports whether a device is the image's own medium.
func (d device) bootMedium() bool {
	if bootLabels[text(d.Label)] {
		return true
	}
	for _, c := range d.Children {
		if c.bootMedium() {
			return true
		}
	}
	return false
}

// rotational reads lsblk's rota, a boolean or "0" and "1" by version.
func (d device) rotational() bool {
	v := strings.Trim(string(d.Rota), `"`)
	return v == "true" || v == "1"
}

// parse reads readScript's output.
func parse(out string) (Report, error) {
	var r Report
	var section string
	var listing strings.Builder
	signatures := map[string]string{}
	scanner := bufio.NewScanner(strings.NewReader(out))
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if name, ok := strings.CutPrefix(line, "--- "); ok {
			section = name
			continue
		}
		switch section {
		case "lsblk":
			listing.WriteString(line + "\n")
		case "signatures":
			name, found, _ := strings.Cut(line, " ")
			signatures[name] = strings.TrimSpace(found)
		default:
			key, value, _ := strings.Cut(line, "=")
			switch key {
			case "product_uuid":
				r.UUID = strings.ToLower(value)
			case "product_serial":
				r.SerialNumber = value
			case "sys_vendor":
				r.Manufacturer = value
			case "product_name":
				r.Model = value
			case "reached":
				r.Reached = value
			case "card":
				name, mac, _ := strings.Cut(value, " ")
				r.NetworkCards = append(r.NetworkCards, NetworkCard{Name: name, MAC: strings.ToLower(mac)})
			}
		}
	}
	var devices struct {
		Blockdevices []device `json:"blockdevices"`
	}
	if err := json.Unmarshal([]byte(listing.String()), &devices); err != nil {
		return Report{}, fmt.Errorf("read the disks Lanvoy's boot image lists: %w", err)
	}
	for _, d := range devices.Blockdevices {
		if d.bootMedium() {
			r.Medium = &Medium{Name: d.Name, SizeBytes: d.Size, Stick: d.Type == "disk"}
			continue
		}
		if d.Type != "disk" {
			continue
		}
		kind := "SSD"
		switch {
		case text(d.Tran) == "nvme":
			kind = "NVMe"
		case d.rotational():
			kind = "HDD"
		}
		r.Disks = append(r.Disks, Disk{
			Name: d.Name, Model: text(d.Model), SerialNumber: text(d.Serial), SizeBytes: d.Size, Kind: kind, Transport: text(d.Tran),
			Empty: len(d.Children) == 0 && text(d.PTType) == "" && text(d.FSType) == "" && signatures[d.Name] == "",
		})
	}
	if r.UUID == "" {
		return Report{}, errors.New("the boot image reads no system UUID")
	}
	return r, nil
}
