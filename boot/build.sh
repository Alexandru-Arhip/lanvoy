#!/usr/bin/env bash
# Builds Lanvoy's boot image, as design/features/bare-metal.md describes:
# the system mkosi builds from one dated Debian snapshot, packed into an
# initramfs, which Debian's signed shim, systemd-boot and kernel start; an
# 8 KiB settings area, which Lanvoy fills in on each copy; all in one hybrid
# image that starts as a CD and from a USB stick. Every timestamp, order and
# identifier comes from the snapshot, so two builds give the same bytes. See
# CONTRIBUTING.md. It runs in image/Containerfile's container.
#
#   build.sh SNAPSHOT OUTPUT CACHE
set -euo pipefail
if [ $# -ne 3 ]; then
	printf 'usage: %s SNAPSHOT OUTPUT CACHE\n' "$0" >&2
	exit 2
fi
snapshot=$1 output=$2 cache=$3
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$output" "$cache"

# The snapshot's time, from its name, YYYYMMDDTHHMMSSZ.
epoch=$(date -u -d "${snapshot:0:4}-${snapshot:4:2}-${snapshot:6:2} ${snapshot:9:2}:${snapshot:11:2}:${snapshot:13:2}" +%s)
export SOURCE_DATE_EPOCH=$epoch TZ=UTC LC_ALL=C.UTF-8
stamp=$(date -u -d "@$epoch" +%Y%m%d%H%M%S00)

# Debian's packages, from the snapshot alone; a snapshot's index is past its
# validity on purpose.
sources=$work/sandbox/etc/apt/sources.list.d
mkdir -p "$sources"
cat >"$sources/debian.sources" <<SOURCES
Types: deb
URIs: https://snapshot.debian.org/archive/debian/$snapshot/
Suites: trixie trixie-updates
Components: main non-free-firmware
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg
Check-Valid-Until: no

Types: deb
URIs: https://snapshot.debian.org/archive/debian-security/$snapshot/
Suites: trixie-security
Components: main non-free-firmware
Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg
Check-Valid-Until: no
SOURCES

# The system.
cd "$here"
mkosi --sandbox-tree="$work/sandbox" --cache-directory="$cache/mkosi" --output-directory="$work/mkosi" \
	--source-date-epoch="$epoch" --force build
tree=${work:?}/mkosi/lanvoy-boot
[ -d "$tree/usr/lib/modules" ] || {
	printf 'build.sh: mkosi built no system in %s\n' "$tree" >&2
	exit 1
}
# The files the image adds take fixed modes, whatever the checkout gave
# them, so the builder's umask changes no byte.
(find mkosi.extra -mindepth 1 -type d -printf '%P\0') | (cd "$tree" && xargs -0 -r chmod 0755)
(find mkosi.extra -type f -perm -u=x -printf '%P\0') | (cd "$tree" && xargs -0 -r chmod 0755)
(find mkosi.extra -type f ! -perm -u=x -printf '%P\0') | (cd "$tree" && xargs -0 -r chmod 0644)
kernel=$(ls "$tree/usr/lib/modules")
cp "$tree/boot/vmlinuz-$kernel" "$work/vmlinuz"
# What a system that waits for Lanvoy needs no driver or firmware for.
modules=$tree/usr/lib/modules/$kernel/kernel
rm -rf "$modules/sound" "$modules/drivers/gpu" "$modules/drivers/media" "$modules/drivers/net/wireless" \
	"$modules/drivers/staging" "$modules/drivers/infiniband" "$modules/drivers/bluetooth" "$modules/drivers/iio" \
	"$modules/net/bluetooth" "$modules/net/wireless" "$modules/net/mac80211"
depmod -b "$tree" "$kernel"
firmware=$tree/usr/lib/firmware
rm -rf "$firmware/"{rtw88,rtw89,rtl_bt,rtlwifi,i915,amdgpu,radeon,nvidia,cnm,ti} "$firmware/intel/"{ipu,vpu,ish}
# What the build leaves that the image must not carry: host keys, which
# each use brings; NVMe's host identity, made at random when nvme-cli
# installs, which only NVMe over fabrics uses; a second copy of the kernel,
# which the boot partition holds; the sources of udev's hardware database,
# built already; character set converters, translations, logs and caches.
rm -rf "${tree:?}/boot" "$tree"/etc/ssh/ssh_host_* "$tree"/etc/nvme/hostid "$tree"/etc/nvme/hostnqn \
	"$tree"/var/log/* "$tree"/var/cache/* "$tree/initrd.img" "$tree/initrd.img.old" \
	"$tree/vmlinuz" "$tree/vmlinuz.old" "$tree/usr/lib/modules/$kernel/vmlinuz" "$tree/usr/lib/udev/hwdb.d" \
	"$tree/usr/lib/x86_64-linux-gnu/gconv" "$tree/usr/share/locale"
: >"$tree/etc/machine-id"
ln -sfn usr/lib/systemd/systemd "$tree/init"
# The screen and the serial console show where the image stands, with no
# login.
ln -sf /dev/null "$tree/etc/systemd/system/getty.target"
# SSH listens through its own service alone, not through sockets systemd
# would add for virtual machines.
mkdir -p "$tree/etc/systemd/system-generators"
ln -sf /dev/null "$tree/etc/systemd/system-generators/systemd-ssh-generator"
mkdir -p "$tree/etc/systemd/system/multi-user.target.wants"
for unit in lanvoy-boot-keys lanvoy-boot-network lanvoy-boot-announce; do
	ln -sf "/usr/lib/systemd/system/$unit.service" "$tree/etc/systemd/system/multi-user.target.wants/$unit.service"
done
cp "$work/mkosi/lanvoy-boot.manifest" "$output/lanvoy-boot.manifest.json"

# pack writes a directory as a cpio archive, in a fixed order with fixed
# times.
pack() {
	find "$1" -exec touch -h -d "@$epoch" {} +
	(cd "$1" && find . -mindepth 1 -print0 | LC_ALL=C sort -z | cpio --null --create --format=newc --reproducible --quiet)
}
pack "$tree" | zstd -q -19 -T1 >"$work/system.zst"

# The settings area: a marker, then padding, 8 KiB in all, in an initramfs
# of its own, which the kernel unpacks beside the system.
mkdir -p "$work/settings/etc/lanvoy-boot"
marker=LANVOY-BOOT-SETTINGS-1
{
	printf '%s\n' "$marker"
	head -c $((8192 - ${#marker} - 1)) /dev/zero | tr '\0' '#'
} >"$work/settings/etc/lanvoy-boot/settings"
pack "$work/settings" >"$work/settings.cpio"

# Debian's signed shim, which the firmware trusts through Microsoft's key,
# and signed systemd-boot, which shim loads by the name it looks for.
apt=(-o "Dir::Etc::SourceList=/dev/null" -o "Dir::Etc::SourceParts=$sources" -o "Dir::State::Lists=$work/apt/lists"
	-o "Dir::Cache=$work/apt/cache" -o "Debug::NoLocking=1")
mkdir -p "$work/apt/lists/partial" "$work/apt/cache/archives/partial" "$work/debs"
apt-get "${apt[@]}" -qq update
(cd "$work/debs" && apt-get "${apt[@]}" -qq download shim-signed shim-helpers-amd64-signed systemd-boot-efi-amd64-signed)
for deb in "$work/debs"/*.deb; do
	dpkg-deb -x "$deb" "$work/signed"
	dpkg-deb -f "$deb" Package Version | paste -sd ' ' >>"$output/lanvoy-boot.signed.txt.new"
done
sort "$output/lanvoy-boot.signed.txt.new" >"$output/lanvoy-boot.signed.txt"
rm "$output/lanvoy-boot.signed.txt.new"

# The boot partition, its files copied in a fixed order.
esp=$work/esp
mkdir -p "$esp/EFI/BOOT" "$esp/loader/entries" "$esp/lanvoy"
cp "$work/signed/usr/lib/shim/shimx64.efi.signed" "$esp/EFI/BOOT/BOOTX64.EFI"
cp "$work/signed/usr/lib/shim/mmx64.efi.signed" "$esp/EFI/BOOT/mmx64.efi"
cp "$work/signed/usr/lib/systemd/boot/efi/systemd-bootx64.efi.signed" "$esp/EFI/BOOT/grubx64.efi"
cp "$work/vmlinuz" "$work/system.zst" "$work/settings.cpio" "$esp/lanvoy/"
printf 'timeout 0\ndefault lanvoy.conf\n' >"$esp/loader/loader.conf"
cat >"$esp/loader/entries/lanvoy.conf" <<ENTRY
title Lanvoy's boot image
linux /lanvoy/vmlinuz
initrd /lanvoy/system.zst
initrd /lanvoy/settings.cpio
options console=tty0 console=ttyS0,115200 quiet
ENTRY
find "$esp" -exec touch -h -d "@$epoch" {} +
size=$(($(du -sk --apparent-size "$esp" | cut -f1) * 11 / 10 + 4096))
mkfs.vfat -C --invariant -i 4c564f59 -n LANVOYBOOT "$work/esp.img" "$size" >/dev/null
export MTOOLS_SKIP_CHECK=1
(cd "$esp" && find . -mindepth 1 -type d | LC_ALL=C sort) | while read -r dir; do
	mmd -i "$work/esp.img" "::${dir#.}"
done
(cd "$esp" && find . -type f | LC_ALL=C sort) | while read -r file; do
	mcopy -m -i "$work/esp.img" "$esp/${file#./}" "::${file#.}"
done

# The hybrid image: the boot partition as a CD's EFI boot image, and as the
# EFI system partition of a USB stick's GPT. It is the CD's last file: El
# Torito counts a boot image in 16 bits, which stops at 32 MiB, so the
# image says 0, which firmware reads as the rest of the CD.
mkdir -p "$work/iso"
cp "$work/esp.img" "$work/iso/efi.img"
touch -d "@$epoch" "$work/iso" "$work/iso/efi.img"
xorriso -as mkisofs -quiet -o "$output/lanvoy-boot.img" -iso-level 3 -V LANVOY_BOOT \
	-e efi.img -no-emul-boot -boot-load-size 0 -efi-boot-part --efi-boot-image --protective-msdos-label \
	--modification-date="$stamp" "$work/iso"
sha256sum "$output/lanvoy-boot.img" | cut -d' ' -f1 >"$output/lanvoy-boot.img.sha256"
printf 'Built %s, SHA-256 %s\n' "$output/lanvoy-boot.img" "$(cat "$output/lanvoy-boot.img.sha256")"
