package boot

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// Method is how a disk is erased, as design/features/bare-metal.md
// describes: the disk's own erase where it has one, strongest first, and
// otherwise one overwrite.
type Method string

// The methods, strongest first.
const (
	SanitizeCrypto Method = "sanitize, crypto erase"
	SanitizeBlock  Method = "sanitize, block erase"
	FormatCrypto   Method = "NVMe format, cryptographic erase"
	FormatUserData Method = "NVMe format, user-data erase"
	Overwrite      Method = "one overwrite with zeros"
)

// jobNames are the methods as the wipe's job takes them.
var jobNames = map[Method]string{
	SanitizeCrypto: "sanitize-crypto", SanitizeBlock: "sanitize-block",
	FormatCrypto: "format-crypto", FormatUserData: "format-user", Overwrite: "overwrite",
}

func methodOf(job string) Method {
	for m, name := range jobNames {
		if name == job {
			return m
		}
	}
	return Method(job)
}

// Wiping is a disk with the method that erases it.
type Wiping struct {
	Disk   Disk
	Method Method
	// Controller is an NVMe disk's controller, which a sanitize addresses,
	// and LBAF the namespace's current format, which a format keeps.
	Controller string
	LBAF       int
}

// probeScript tells, for each disk named on its input, what it reports it
// supports: an NVMe disk's controller and namespace, a SATA disk's
// features, a SAS disk's commands.
const probeScript = `set -u
while read -r name; do
	dev=/dev/$name
	printf -- '--- disk %s %s\n' "$name" "$(lsblk -dnro TRAN "$dev" 2>/dev/null || true)"
	case $name in
	nvme*)
		ctrl=${name%n*}
		printf 'controller %s %s\n' "$ctrl" "$(ls /dev/ | grep -c -E "^${ctrl}n[0-9]+$")"
		echo '--- id-ctrl'
		nvme id-ctrl "/dev/$ctrl" -o json 2>/dev/null || true
		echo '--- id-ns'
		nvme id-ns "$dev" -o json 2>/dev/null || true
		;;
	*)
		case $(lsblk -dnro TRAN "$dev" 2>/dev/null) in
		sata)
			echo '--- hdparm'
			hdparm -I "$dev" 2>/dev/null || true
			;;
		sas)
			echo '--- sg_opcodes'
			sg_opcodes "$dev" 2>/dev/null || true
			;;
		esac
		;;
	esac
done
`

// probed is what one disk reported.
type probed struct {
	transport      string
	controller     string
	namespaces     int
	sections       map[string]string
	formatIndex    int
	sanitizeCrypto bool
	sanitizeBlock  bool
	formatCrypto   bool
	format         bool
}

// ProbeWipe asks each disk what it supports through the started image, and
// chooses the strongest method for it.
func ProbeWipe(ctx context.Context, m sshconn.Machine, disks []Disk) ([]Wiping, error) {
	names := make([]string, len(disks))
	for i, d := range disks {
		if !devicePattern.MatchString(d.Name) {
			return nil, fmt.Errorf("%q is no disk's name", d.Name)
		}
		names[i] = d.Name
	}
	out, err := m.Run(ctx, probeScript, []byte(strings.Join(names, "\n")+"\n"))
	if err != nil {
		return nil, fmt.Errorf("ask the disks what they support: %w", err)
	}
	found := parseProbe(string(out))
	wipings := make([]Wiping, len(disks))
	for i, d := range disks {
		p := found[d.Name]
		if p == nil {
			p = &probed{}
		}
		wipings[i] = Wiping{Disk: d, Method: p.choose(), Controller: p.controller, LBAF: p.formatIndex}
	}
	return wipings, nil
}

// parseProbe reads probeScript's output, by disk.
func parseProbe(out string) map[string]*probed {
	found := map[string]*probed{}
	var current *probed
	var section string
	var body strings.Builder
	flush := func() {
		if current != nil && section != "" {
			current.sections[section] = body.String()
		}
		body.Reset()
	}
	scanner := bufio.NewScanner(strings.NewReader(out))
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if rest, ok := strings.CutPrefix(line, "--- disk "); ok {
			flush()
			fields := strings.Fields(rest)
			current = &probed{sections: map[string]string{}}
			if len(fields) > 1 {
				current.transport = fields[1]
			}
			if len(fields) > 0 {
				found[fields[0]] = current
			}
			section = ""
			continue
		}
		if current == nil {
			continue
		}
		if name, ok := strings.CutPrefix(line, "--- "); ok {
			flush()
			section = name
			continue
		}
		if rest, ok := strings.CutPrefix(line, "controller "); ok && section == "" {
			fields := strings.Fields(rest)
			if len(fields) == 2 {
				current.controller = fields[0]
				current.namespaces, _ = strconv.Atoi(fields[1])
			}
			continue
		}
		body.WriteString(line + "\n")
	}
	flush()
	for _, p := range found {
		p.read()
	}
	return found
}

// read works out what a disk supports from what it reported.
func (p *probed) read() {
	var ctrl struct {
		OACS    int `json:"oacs"`
		FNA     int `json:"fna"`
		SANICAP int `json:"sanicap"`
	}
	if err := json.Unmarshal([]byte(p.sections["id-ctrl"]), &ctrl); err == nil {
		p.sanitizeCrypto = ctrl.SANICAP&0x1 != 0
		p.sanitizeBlock = ctrl.SANICAP&0x2 != 0
		p.format = ctrl.OACS&0x2 != 0
		p.formatCrypto = p.format && ctrl.FNA&0x4 != 0
	}
	var ns struct {
		FLBAS int `json:"flbas"`
	}
	if err := json.Unmarshal([]byte(p.sections["id-ns"]), &ns); err == nil {
		p.formatIndex = ns.FLBAS&0xf | (ns.FLBAS>>5&0x3)<<4
	} else {
		// Without the namespace's format, a format could change it.
		p.format, p.formatCrypto = false, false
	}
	if h := p.sections["hdparm"]; h != "" {
		p.sanitizeCrypto = strings.Contains(h, "CRYPTO_SCRAMBLE_EXT")
		p.sanitizeBlock = strings.Contains(h, "BLOCK_ERASE_EXT")
	}
	if s := strings.ToLower(p.sections["sg_opcodes"]); s != "" {
		p.sanitizeCrypto = strings.Contains(s, "sanitize, cryptographic erase")
		p.sanitizeBlock = strings.Contains(s, "sanitize, block erase")
	}
}

// choose picks the strongest method a disk supports. An NVMe sanitize
// erases the whole controller, so it serves a controller with one
// namespace alone.
func (p *probed) choose() Method {
	switch p.transport {
	case "nvme":
		if p.namespaces == 1 && p.sanitizeCrypto {
			return SanitizeCrypto
		}
		if p.namespaces == 1 && p.sanitizeBlock {
			return SanitizeBlock
		}
		if p.formatCrypto {
			return FormatCrypto
		}
		if p.format {
			return FormatUserData
		}
	case "sata", "sas":
		if p.sanitizeCrypto {
			return SanitizeCrypto
		}
		if p.sanitizeBlock {
			return SanitizeBlock
		}
	}
	return Overwrite
}

// Sample is a stretch of a disk, and the SHA-256 of what it held.
type Sample struct {
	Offset, Length int64
	Sum            string
}

const (
	sampleEnds   = 16 << 20
	sampleLength = 1 << 20
	samplePoints = 1000
)

// samplesOf places the samples of a disk of size bytes: its first and last
// 16 MiB, and 1 MiB at 1,000 points spread between them, each on a MiB.
func samplesOf(size int64) []Sample {
	var samples []Sample
	seen := map[int64]bool{}
	add := func(offset, length int64) {
		if offset < 0 {
			offset = 0
		}
		if offset+length > size {
			length = size - offset
		}
		if length <= 0 || seen[offset] {
			return
		}
		seen[offset] = true
		samples = append(samples, Sample{Offset: offset, Length: length})
	}
	add(0, sampleEnds)
	if inner := size - 2*sampleEnds; inner > sampleLength {
		for i := int64(0); i < samplePoints; i++ {
			add((sampleEnds+inner*i/samplePoints)&^(sampleLength-1), sampleLength)
		}
	}
	add((size-sampleEnds)&^511, sampleEnds)
	return samples
}

// samplesScript prints the SHA-256 of each stretch of a disk its input
// names, as offset and length, reading the disk itself.
const samplesScript = `set -eu
dev=/dev/{name}
while read -r offset length; do
	printf '%s %s\n' "$offset" "$(dd if="$dev" bs=1M iflag=direct,skip_bytes,count_bytes skip="$offset" count="$length" status=none | sha256sum | cut -d' ' -f1)"
done
`

// ReadSamples reads a disk's samples through the started image.
func ReadSamples(ctx context.Context, m sshconn.Machine, d Disk) ([]Sample, error) {
	if !devicePattern.MatchString(d.Name) {
		return nil, fmt.Errorf("%q is no disk's name", d.Name)
	}
	samples := samplesOf(d.SizeBytes)
	var in strings.Builder
	for _, s := range samples {
		fmt.Fprintf(&in, "%d %d\n", s.Offset, s.Length)
	}
	out, err := m.Run(ctx, strings.ReplaceAll(samplesScript, "{name}", d.Name), []byte(in.String()))
	if err != nil {
		return nil, fmt.Errorf("read %s's samples: %w", d.Name, err)
	}
	sums := map[int64]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		offset, sum, ok := strings.Cut(line, " ")
		at, err := strconv.ParseInt(offset, 10, 64)
		if !ok || err != nil || len(sum) != 64 {
			return nil, fmt.Errorf("read %s's samples: %q is no sample", d.Name, line)
		}
		sums[at] = sum
	}
	for i := range samples {
		sum, ok := sums[samples[i].Offset]
		if !ok {
			return nil, fmt.Errorf("read %s's samples: none at %d", d.Name, samples[i].Offset)
		}
		samples[i].Sum = sum
	}
	return samples, nil
}

// zeros returns the SHA-256 of length zero bytes.
func zeros(length int64) string {
	h := sha256.New()
	block := make([]byte, 1<<20)
	for length > 0 {
		n := min(length, int64(len(block)))
		h.Write(block[:n])
		length -= n
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Unerased returns the offsets of the samples a wipe left as they were:
// each must read zeros after it, or other content than before.
func Unerased(before, after []Sample) []int64 {
	was := map[int64]string{}
	for _, s := range before {
		was[s.Offset] = s.Sum
	}
	var left []int64
	zero := map[int64]string{}
	for _, s := range after {
		if _, ok := zero[s.Length]; !ok {
			zero[s.Length] = zeros(s.Length)
		}
		if s.Sum == zero[s.Length] {
			continue
		}
		if prior, ok := was[s.Offset]; !ok || prior == s.Sum {
			left = append(left, s.Offset)
		}
	}
	return left
}

// refreshScript has the kernel and udev read each disk named on its input
// anew: a disk's own erase changes it without a write the kernel sees, which
// would leave the old partitions and signatures listed.
const refreshScript = `set -u
while read -r name; do
	blockdev --rereadpt "/dev/$name" 2>/dev/null || true
	udevadm trigger --action=change "/dev/$name" 2>/dev/null || true
done
udevadm settle --timeout=30 || true
`

// Refresh has the started image read each disk anew, after a wipe.
func Refresh(ctx context.Context, m sshconn.Machine, disks []string) error {
	for _, name := range disks {
		if !devicePattern.MatchString(name) {
			return fmt.Errorf("%q is no disk's name", name)
		}
	}
	if _, err := m.Run(ctx, refreshScript, []byte(strings.Join(disks, "\n")+"\n")); err != nil {
		return fmt.Errorf("read the disks anew: %w", err)
	}
	return nil
}

// wipeDir is where a wipe keeps its state in the running image.
const wipeDir = "/run/lanvoy-boot/wipe"

// jobScript erases one disk with one method, writing where it stands to the
// disk's status file: a sanitize, which the disk runs on its own, once
// started; a format or an overwrite, until done.
const jobScript = `#!/bin/sh
set -u
disk=$1 method=$2 ctrl=$3 lbaf=$4 note=$5
dir=` + wipeDir + `
dev=/dev/$disk
say() {
	printf '%s\n' "method=$method" "note=$note" "$@" >"$dir/$disk.status.new" && mv "$dir/$disk.status.new" "$dir/$disk.status"
}
fail() {
	say "state=failed" "error=$(printf '%s' "$1" | tr '\n' ' ')"
	exit 1
}
case $method in
sanitize-crypto | sanitize-block)
	case $disk in
	nvme*)
		action=4
		[ "$method" = sanitize-block ] && action=2
		out=$(nvme sanitize "/dev/$ctrl" --sanact="$action" 2>&1) || fail "$out"
		;;
	*)
		if [ "$(lsblk -dnro TRAN "$dev")" = sata ]; then
			flag=--sanitize-crypto-scramble
			[ "$method" = sanitize-block ] && flag=--sanitize-block-erase
			out=$(hdparm --yes-i-know-what-i-am-doing "$flag" "$dev" 2>&1) || fail "$out"
		else
			flag=--crypto
			[ "$method" = sanitize-block ] && flag=--block
			out=$(sg_sanitize --quick --early "$flag" "$dev" 2>&1) || fail "$out"
		fi
		;;
	esac
	say "state=started"
	;;
format-crypto | format-user)
	ses=2
	[ "$method" = format-user ] && ses=1
	say "state=running" "progress=0"
	out=$(nvme format "$dev" --ses="$ses" --lbaf="$lbaf" --force 2>&1) || fail "$out"
	say "state=done" "progress=100"
	;;
overwrite)
	size=$(blockdev --getsize64 "$dev") || fail "cannot read the size of $dev"
	chunk=1073741824
	written=0
	say "state=running" "progress=0"
	while [ "$written" -lt "$size" ]; do
		n=$((size - written))
		[ "$n" -gt "$chunk" ] && n=$chunk
		out=$(dd if=/dev/zero of="$dev" bs=4M iflag=count_bytes oflag=seek_bytes,direct conv=notrunc count="$n" seek="$written" status=none 2>&1) || fail "$out"
		written=$((written + n))
		say "state=running" "progress=$((written * 100 / size))"
	done
	sync
	say "state=done" "progress=100"
	;;
*)
	fail "no such method: $method"
	;;
esac
`

// keepScript keeps a disk's samples from before the wipe in the image.
const keepScript = `set -eu
mkdir -p ` + wipeDir + `
cat >` + wipeDir + `/{disk}.before
`

// startScript keeps the job in the image, and starts it as a unit of its
// own, which outlives the connection.
const startScript = `set -eu
dir=` + wipeDir + `
mkdir -p "$dir"
cat >"$dir/job.sh"
printf '%s\n' "method={method}" "note={note}" "state=running" "progress=0" >"$dir/{disk}.status"
systemctl reset-failed "lanvoy-wipe-{disk}" 2>/dev/null || true
systemd-run --quiet --no-block --collect --unit="lanvoy-wipe-{disk}" /bin/sh "$dir/job.sh" '{disk}' '{method}' '{controller}' '{lbaf}' '{note}'
`

// notePattern is what a note may hold, since the image's shell reads it.
var notePattern = regexp.MustCompile(`^[A-Za-z0-9 ,.:;()_/%-]*$`)

// StartWipe starts erasing a disk in the running image, keeping its samples
// from before beside the job; note says why the method is the one used, as
// when the disk refused a stronger one.
func StartWipe(ctx context.Context, m sshconn.Machine, w Wiping, before []Sample, note string) error {
	job, ok := jobNames[w.Method]
	switch {
	case !ok:
		return fmt.Errorf("no such method: %s", w.Method)
	case !devicePattern.MatchString(w.Disk.Name) || (w.Controller != "" && !devicePattern.MatchString(w.Controller)):
		return fmt.Errorf("%q is no disk's name", w.Disk.Name)
	}
	note = strings.Map(func(r rune) rune {
		if notePattern.MatchString(string(r)) {
			return r
		}
		return ' '
	}, note)
	var samples strings.Builder
	for _, s := range before {
		fmt.Fprintf(&samples, "%d %d %s\n", s.Offset, s.Length, s.Sum)
	}
	if _, err := m.Run(ctx, strings.ReplaceAll(keepScript, "{disk}", w.Disk.Name), []byte(samples.String())); err != nil {
		return fmt.Errorf("keep %s's samples in the image: %w", w.Disk.Name, err)
	}
	script := strings.NewReplacer("{disk}", w.Disk.Name, "{method}", job, "{controller}", w.Controller,
		"{lbaf}", strconv.Itoa(w.LBAF), "{note}", note).Replace(startScript)
	if _, err := m.Run(ctx, script, []byte(jobScript)); err != nil {
		return fmt.Errorf("start wiping %s: %w", w.Disk.Name, err)
	}
	return nil
}

// statusScript prints where each disk's wipe stands: its status file, its
// samples from before, and for a sanitize the disk's own account of it.
const statusScript = `set -u
dir=` + wipeDir + `
[ -d "$dir" ] || exit 0
for f in "$dir"/*.status; do
	[ -e "$f" ] || continue
	disk=$(basename "$f" .status)
	printf -- '--- disk %s\n' "$disk"
	cat "$f"
	echo '--- before'
	cat "$dir/$disk.before" 2>/dev/null || true
	if grep -q '^state=started$' "$f"; then
		echo '--- sanitize'
		case $disk in
		nvme*) nvme sanitize-log "/dev/${disk%n*}" -o json 2>&1 || true ;;
		*)
			if [ "$(lsblk -dnro TRAN "/dev/$disk")" = sata ]; then
				hdparm --sanitize-status "/dev/$disk" 2>&1 || true
			else
				sg_requests --progress "/dev/$disk" 2>&1 || true
			fi
			;;
		esac
	fi
done
`

// The states of a disk's wipe.
const (
	Running = "running"
	Done    = "done"
	Failed  = "failed"
)

// WipeStatus is where one disk's wipe stands.
type WipeStatus struct {
	Disk     string
	Method   Method
	Note     string
	State    string
	Progress int
	Error    string
	Before   []Sample
}

// WipeStatuses reads where each disk's wipe stands in the running image; it
// returns none where no wipe started.
func WipeStatuses(ctx context.Context, m sshconn.Machine) (map[string]WipeStatus, error) {
	out, err := m.Run(ctx, statusScript, nil)
	if err != nil {
		return nil, fmt.Errorf("read where the wipe stands: %w", err)
	}
	return parseStatuses(string(out)), nil
}

func parseStatuses(out string) map[string]WipeStatus {
	found := map[string]WipeStatus{}
	var current *WipeStatus
	var section string
	var sanitize strings.Builder
	finish := func() {
		if current == nil {
			return
		}
		if current.State == "started" {
			current.State, current.Progress, current.Error = sanitizeState(current.Disk, sanitize.String())
		}
		found[current.Disk] = *current
		sanitize.Reset()
	}
	for _, line := range strings.Split(out, "\n") {
		if name, ok := strings.CutPrefix(line, "--- disk "); ok {
			finish()
			current = &WipeStatus{Disk: strings.TrimSpace(name)}
			section = ""
			continue
		}
		if current == nil {
			continue
		}
		if name, ok := strings.CutPrefix(line, "--- "); ok {
			section = name
			continue
		}
		switch section {
		case "":
			key, value, _ := strings.Cut(line, "=")
			switch key {
			case "method":
				current.Method = methodOf(value)
			case "note":
				current.Note = value
			case "state":
				current.State = value
			case "progress":
				current.Progress, _ = strconv.Atoi(value)
			case "error":
				current.Error = value
			}
		case "before":
			fields := strings.Fields(line)
			if len(fields) == 3 {
				offset, err1 := strconv.ParseInt(fields[0], 10, 64)
				length, err2 := strconv.ParseInt(fields[1], 10, 64)
				if err1 == nil && err2 == nil {
					current.Before = append(current.Before, Sample{Offset: offset, Length: length, Sum: fields[2]})
				}
			}
		case "sanitize":
			sanitize.WriteString(line + "\n")
		}
	}
	finish()
	return found
}

var (
	nvmeStatus     = regexp.MustCompile(`"status"\s*:\s*"\((\d+)\)`)
	nvmeStatusCode = regexp.MustCompile(`"sstat"\s*:\s*(\d+)`)
	nvmeProgress   = regexp.MustCompile(`"sprog"\s*:\s*(\d+)`)
	percent        = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*%`)
)

// sanitizeState reads where a sanitize stands from the disk's own account:
// NVMe's sanitize log, hdparm's sanitize status, or a SAS disk's sense data.
func sanitizeState(disk, log string) (state string, progress int, problem string) {
	switch {
	case strings.HasPrefix(disk, "nvme"):
		code := -1
		if m := nvmeStatus.FindStringSubmatch(log); m != nil {
			code, _ = strconv.Atoi(m[1])
		} else if m := nvmeStatusCode.FindStringSubmatch(log); m != nil {
			code, _ = strconv.Atoi(m[1])
		}
		if m := nvmeProgress.FindStringSubmatch(log); m != nil {
			sprog, _ := strconv.Atoi(m[1])
			progress = sprog * 100 / 65536
		}
		switch code & 0x7 {
		case 1, 4:
			return Done, 100, ""
		case 2:
			return Running, progress, ""
		case 3:
			return Failed, progress, "the sanitize failed, as the disk's sanitize log says"
		}
		return Running, progress, ""
	default:
		lower := strings.ToLower(log)
		if m := percent.FindStringSubmatch(log); m != nil && (strings.Contains(lower, "in progress") || strings.Contains(lower, "progress indication")) {
			p, _ := strconv.ParseFloat(m[1], 64)
			return Running, int(p), ""
		}
		switch {
		case strings.Contains(lower, "with error"), strings.Contains(lower, "sanitize command failed"), strings.Contains(lower, "failed"):
			return Failed, 0, "the sanitize failed, as the disk says: " + strings.Join(strings.Fields(log), " ")
		case strings.Contains(lower, "in progress"):
			return Running, 0, ""
		}
		return Done, 100, ""
	}
}
