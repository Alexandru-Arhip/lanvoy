package boot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/Alexandru-Arhip/lanvoy/internal/sshconn"
)

// devicePattern is what a disk's name may be, since the image's shell reads
// it.
var devicePattern = regexp.MustCompile(`^[a-z][a-z0-9]*$`)

// writeStickScript writes stdin over the stick, which must still be the one
// the image read, by its size, then reads back as many bytes and prints their
// SHA-256. The writes bypass the page cache, so the reading back reads the
// stick itself.
const writeStickScript = `set -eu
dev=/dev/{name}
if [ "$(lsblk -dbnro SIZE "$dev" 2>/dev/null)" != {size} ]; then
	echo "$dev is no longer the stick Lanvoy's boot image started from" >&2
	exit 1
fi
dd of="$dev" bs=4M iflag=fullblock oflag=direct conv=fsync status=none
dd if="$dev" bs=4M iflag=direct,count_bytes count={length} status=none | sha256sum | cut -d' ' -f1
`

// WriteStick writes an image of length bytes, read from r, over the stick
// the boot image started from, as the boot image runs from memory, and
// checks that the stick then holds it.
func WriteStick(ctx context.Context, m sshconn.Machine, stick Medium, r io.Reader, length int64) error {
	switch {
	case !stick.Stick || !devicePattern.MatchString(stick.Name):
		return errors.New("Lanvoy's boot image did not start from a USB stick") //nolint:staticcheck // Lanvoy is a name.
	case length > stick.SizeBytes:
		return fmt.Errorf("the stick holds %s, and the installer needs %s; use a stick of at least %s", Size(stick.SizeBytes), Size(length), Size(length))
	}
	sent := &counted{h: sha256.New()}
	script := strings.NewReplacer("{name}", stick.Name, "{size}", strconv.FormatInt(stick.SizeBytes, 10),
		"{length}", strconv.FormatInt(length, 10)).Replace(writeStickScript)
	out, err := m.Stream(ctx, script, io.TeeReader(io.LimitReader(r, length), sent))
	if err != nil {
		return fmt.Errorf("write the installer over the stick: %w", err)
	}
	if sent.n != length {
		return fmt.Errorf("the installer ended after %d of its %d bytes", sent.n, length)
	}
	if got, want := strings.TrimSpace(string(out)), hex.EncodeToString(sent.h.Sum(nil)); got != want {
		return fmt.Errorf("the stick reads back other bytes than the installer Lanvoy wrote: SHA-256 %s, not %s", got, want)
	}
	return nil
}

// counted hashes and counts what passes through it.
type counted struct {
	h hash.Hash
	n int64
}

func (c *counted) Write(b []byte) (int, error) {
	c.n += int64(len(b))
	return c.h.Write(b)
}

// startOnceScript has the firmware start the installer on the stick once:
// it renames the stick's \EFI\BOOT\BOOTX64.EFI, which firmware starts from
// any removable disk, adds a boot entry for it that only BootNext names, and
// restarts. Later starts find nothing to start on the stick, whatever the
// boot order. The entry names the file alone, which firmware looks for on
// every disk, as UEFI 2.6 has it: firmware sees the boot partition of an
// image with an MBR, as Debian's has, through its CD boot record, not as
// the partition Linux names.
const startOnceScript = `set -eu
dev=/dev/{name}
blockdev --rereadpt "$dev"
udevadm settle
part=$(lsblk -nro NAME,PARTTYPE "$dev" | awk 'tolower($2) == "0xef" || tolower($2) == "c12a7328-f81f-11d2-ba4b-00a0c93ec93b" {print $1; exit}')
if [ -z "$part" ]; then
	echo "the installer on the stick has no EFI system partition" >&2
	exit 1
fi
number=$(cat "/sys/class/block/$part/partition")
esp=/run/lanvoy-boot/esp
mkdir -p "$esp"
mount -t vfat "/dev/$part" "$esp"
loader=$(find "$esp" -maxdepth 3 -type f -ipath "$esp/efi/boot/bootx64.efi" | head -n 1)
if [ -z "$loader" ]; then
	umount "$esp"
	echo 'the installer on the stick has no \EFI\BOOT\BOOTX64.EFI' >&2
	exit 1
fi
dir=$(dirname "$loader")
mv "$loader" "$dir/lanvoy.efi"
umount "$esp"
sync
path=$(printf '%s/lanvoy.efi' "${dir#"$esp"}" | tr / '\\')
entries() { efibootmgr | sed -n 's/^Boot\([0-9A-Fa-f]\{4\}\)\*\{0,1\} Lanvoy installer.*/\1/p'; }
for old in $(entries); do
	efibootmgr --quiet --bootnum "$old" --delete-bootnum
done
efibootmgr --quiet --create-only --file-dev-path --disk "$dev" --part "$number" --loader "$path" --label "Lanvoy installer"
entry=$(entries | head -n 1)
if [ -z "$entry" ]; then
	echo "the firmware kept no boot entry for the stick" >&2
	exit 1
fi
efibootmgr --quiet --bootnext "$entry"
systemctl --no-block reboot
`

// StartOnceFromStick has the machine restart into the installer written over
// its stick, once.
func StartOnceFromStick(ctx context.Context, m sshconn.Machine, stick Medium) error {
	if !stick.Stick || !devicePattern.MatchString(stick.Name) {
		return errors.New("Lanvoy's boot image did not start from a USB stick") //nolint:staticcheck // Lanvoy is a name.
	}
	if _, err := m.Run(ctx, strings.ReplaceAll(startOnceScript, "{name}", stick.Name), nil); err != nil {
		return fmt.Errorf("start the installer on the stick once: %w", err)
	}
	return nil
}

// Size names a size as sticks are sold: in gigabytes, or in megabytes
// below one.
func Size(bytes int64) string {
	if bytes < 1e9 {
		return strconv.FormatFloat(float64(bytes)/1e6, 'f', 0, 64) + " MB"
	}
	return strconv.FormatFloat(float64(bytes)/1e9, 'f', 1, 64) + " GB"
}
