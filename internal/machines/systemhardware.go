package machines

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/management"
)

// readHardwareShell reads what a machine's asset takes from its system:
// what it runs on, as systemd-detect-virt reports it, "none" on hardware;
// the maker and model its firmware gives; and its processors, memory, disks
// and network cards, which a physical machine without a management
// interface shows. Memory is what the system holds online, since modules
// need dmidecode.
const readHardwareShell = `printf 'virtualization=%s\n' "$(systemd-detect-virt 2>/dev/null || true)"
printf 'maker=%s\n' "$(tr -d '\n' </sys/class/dmi/id/sys_vendor 2>/dev/null || true)"
printf 'model=%s\n' "$(tr -d '\n' </sys/class/dmi/id/product_name 2>/dev/null || true)"
awk -F'\t*: *' '
  /^physical id/ { id = $2 }
  /^model name/ { name = $2 }
  /^cpu cores/ { cores = $2 }
  /^siblings/ { threads = $2 }
  /^$/ { if (name != "" && !(id in seen)) { seen[id] = 1; printf "processor=%s|%s|%s\n", name, cores, threads }; id = ""; name = "" }
' /proc/cpuinfo 2>/dev/null || true
memory=$(lsmem --bytes --summary=only 2>/dev/null | awk -F': *' '/^Total online memory/ {print $2}')
[ -n "$memory" ] || memory=$(awk '/^MemTotal:/ {printf "%.0f\n", $2 * 1024}' /proc/meminfo)
printf 'memory_bytes=%s\n' "$memory"
for block in /sys/block/*; do
  [ -e "$block/device" ] || continue
  printf 'disk=%s\n' "$(lsblk --nodeps --bytes --noheadings --pairs --output NAME,TYPE,SIZE,MODEL,SERIAL,ROTA,TRAN "/dev/${block##*/}" 2>/dev/null)"
done
for path in /sys/class/net/*; do
  [ -e "$path/device" ] || continue
  printf 'hardware_card=%s|%s|%s|%s\n' "${path##*/}" "$(cat "$path/address")" "$(cat "$path/speed" 2>/dev/null || echo 0)" "$(cat "$path/operstate" 2>/dev/null)"
done
printf 'hardware_read=yes\n'
`

// hardwareLines are the read's lines that come once per part.
var hardwareLines = map[string]bool{"processor": true, "disk": true, "hardware_card": true}

var pairPattern = regexp.MustCompile(`([A-Z]+)="([^"]*)"`)

// parseHardware reads the hardware readHardwareShell prints: lines holds each
// part's lines by key.
func parseHardware(lines map[string][]string, memoryBytes string) *management.Hardware {
	hw := &management.Hardware{
		Processors: []management.Processor{}, Memory: []management.Module{}, Disks: []management.Disk{},
		NetworkCards: []management.NetworkCard{}, Firmware: []management.Firmware{}, Sensors: []management.Sensor{},
	}
	for i, line := range lines["processor"] {
		fields := strings.Split(line, "|")
		if len(fields) != 3 {
			continue
		}
		cores, _ := strconv.Atoi(fields[1])
		threads, _ := strconv.Atoi(fields[2])
		hw.Processors = append(hw.Processors, management.Processor{
			Name: "CPU " + strconv.Itoa(i+1), Model: strings.TrimSpace(fields[0]), Cores: cores, Threads: threads})
	}
	if bytes, err := strconv.ParseFloat(memoryBytes, 64); err == nil {
		hw.MemoryGiB = float64(int(bytes/(1<<30)*10+0.5)) / 10
	}
	for _, line := range lines["disk"] {
		v := map[string]string{}
		for _, m := range pairPattern.FindAllStringSubmatch(line, -1) {
			v[m[1]] = strings.TrimSpace(m[2])
		}
		if v["TYPE"] != "disk" || v["NAME"] == "" {
			continue
		}
		size, _ := strconv.ParseInt(v["SIZE"], 10, 64)
		media := "SSD"
		if v["ROTA"] == "1" && v["TRAN"] != "nvme" {
			media = "HDD"
		}
		hw.Disks = append(hw.Disks, management.Disk{Name: v["NAME"], Model: v["MODEL"], SerialNumber: v["SERIAL"], CapacityBytes: size, Media: media})
	}
	for _, line := range lines["hardware_card"] {
		fields := strings.Split(line, "|")
		if len(fields) != 4 {
			continue
		}
		speed, _ := strconv.Atoi(fields[2])
		link := ""
		switch fields[3] {
		case "up":
			link = "LinkUp"
		case "down", "lowerlayerdown":
			link = "LinkDown"
		}
		hw.NetworkCards = append(hw.NetworkCards, management.NetworkCard{Name: fields[0], MAC: strings.ToLower(fields[1]), SpeedMbps: max(speed, 0), Link: link})
	}
	return hw
}
