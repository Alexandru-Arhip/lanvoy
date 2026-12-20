#!/usr/bin/env bash
# Builds Lanvoy's boot image, as design/features/bare-metal.md describes:
# the system mkosi builds from one dated Debian snapshot, packed into an
# initramfs, which Debian's signed shim, systemd-boot and kernel start; an
# 8 KiB settings area, which Lanvoy fills in on each copy; all in one hybrid
# image that starts as a CD and from a USB stick. Every timestamp, order and
# identifier comes from the snapshot, so two builds give the same bytes. See
# CONTRIBUTING.md. It runs in image/Containerfile's container.
#
# Given the installer's program, the Lanvoy machine image and its version, it
# builds Lanvoy's installer instead, as design/architecture.md describes
# under "Installing": the same system and boot partition, the program in
# place of the login prompts, and the image, compressed, as a file beside
# the boot partition.
#
#   build.sh SNAPSHOT OUTPUT CACHE [INSTALLER IMAGE VERSION]
set -euo pipefail
if [ $# -ne 3 ] && [ $# -ne 6 ]; then
	printf 'usage: %s SNAPSHOT OUTPUT CACHE [INSTALLER IMAGE VERSION]\n' "$0" >&2
	exit 2
fi
snapshot=$1 output=$2 cache=$3 installer=${4:-} lanvoy_image=${5:-} version=${6:-}
# What the build is: the boot image, or the installer.
name=lanvoy-boot title="Lanvoy's boot image" volume=LANVOY_BOOT fat=LANVOYBOOT
if [ -n "$installer" ]; then
	name=lanvoy-installer title="Lanvoy's installer" volume=LANVOY_INSTALL fat=LANVOYINST
fi
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$output" "$cache"

# The snapshot's time, from its name, YYYYMMDDTHHMMSSZ.
epoch=$(date -u -d "${snapshot:0:4}-${snapshot:4:2}-${snapshot:6:2} ${snapshot:9:2}:${snapshot:11:2}:${snapshot:13:2}" +%s)
export SOURCE_DATE_EPOCH=$epoch TZ=UTC LC_ALL=C.UTF-8
stamp=$(date -u -d "@$epoch" +%Y%m%d%H%M%S00)

# Debian's packages, from the snapshot alone; a snapshot's index is past its
# validity on purpose. mkosi adds Debian's own mirror, whose packages are
# newer, unless the sandbox holds sources by this name.
sources=$work/sandbox/etc/apt/sources.list.d
mkdir -p "$sources"
cat >"$sources/mkosi.sources" <<SOURCES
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
mkdir -p "$tree/etc/systemd/system-generators"
if [ -n "$installer" ]; then
	# The installer's program on the screen and the first serial port, in
	# place of their login prompts; no network, no SSH.
	install -D -m 0755 "$installer" "$tree/usr/bin/lanvoy-installer"
	mkdir -p "$tree/etc/systemd/system/getty.target.wants"
	ln -sf /usr/lib/systemd/system/getty@.service "$tree/etc/systemd/system/getty.target.wants/getty@tty1.service"
	ln -sf /usr/lib/systemd/system/serial-getty@.service "$tree/etc/systemd/system/getty.target.wants/serial-getty@ttyS0.service"
	for console in getty@tty1 serial-getty@ttyS0; do
		install -D -m 0644 "$here/lanvoy-installer.conf" "$tree/etc/systemd/system/$console.service.d/lanvoy-installer.conf"
	done
	ln -sf /dev/null "$tree/etc/systemd/system-generators/systemd-ssh-generator"
	for unit in ssh.service ssh.socket systemd-networkd.service; do
		ln -sf /dev/null "$tree/etc/systemd/system/$unit"
	done
else
	# The screen and the serial console show where the image stands, with
	# no login.
	ln -sf /dev/null "$tree/etc/systemd/system/getty.target"
	# SSH listens through its own service alone, not through sockets
	# systemd would add for virtual machines.
	ln -sf /dev/null "$tree/etc/systemd/system-generators/systemd-ssh-generator"
	mkdir -p "$tree/etc/systemd/system/multi-user.target.wants"
	for unit in lanvoy-boot-keys lanvoy-boot-network lanvoy-boot-announce; do
		ln -sf "/usr/lib/systemd/system/$unit.service" "$tree/etc/systemd/system/multi-user.target.wants/$unit.service"
	done
fi
cp "$work/mkosi/lanvoy-boot.manifest" "$output/$name.manifest.json"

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

# The snapshot's index, as mkosi read it.
apt=(-o "Dir::Etc::SourceList=/dev/null" -o "Dir::Etc::SourceParts=$sources" -o "Dir::State::Lists=$work/apt/lists"
	-o "Dir::Cache=$work/apt/cache" -o "Debug::NoLocking=1")
mkdir -p "$work/apt/lists/partial" "$work/apt/cache/archives/partial" "$work/debs"
apt-get "${apt[@]}" -qq update

# Every package in the system, at its version, is one the snapshot holds.
python3 -c 'import json, sys
for package in json.load(open(sys.argv[1]))["packages"]:
    print(package["name"] + "=" + package["version"])' "$work/mkosi/lanvoy-boot.manifest" >"$work/packages"
if ! missing=$(xargs apt-get "${apt[@]}" -qq --print-uris download <"$work/packages" 2>&1 >/dev/null); then
	printf 'build.sh: the system holds packages the snapshot lacks:\n%s\n' "$missing" >&2
	exit 1
fi

# Debian's signed shim, which the firmware trusts through Microsoft's key,
# and signed systemd-boot, which shim loads by the name it looks for.
(cd "$work/debs" && apt-get "${apt[@]}" -qq download shim-signed shim-helpers-amd64-signed systemd-boot-efi-amd64-signed)
for deb in "$work/debs"/*.deb; do
	dpkg-deb -x "$deb" "$work/signed"
	dpkg-deb -f "$deb" Package Version | paste -sd ' ' >>"$output/$name.signed.txt.new"
done
sort "$output/$name.signed.txt.new" >"$output/$name.signed.txt"
rm "$output/$name.signed.txt.new"

# The boot partition, its files copied in a fixed order.
esp=$work/esp
mkdir -p "$esp/EFI/BOOT" "$esp/loader/entries" "$esp/lanvoy"
cp "$work/signed/usr/lib/shim/shimx64.efi.signed" "$esp/EFI/BOOT/BOOTX64.EFI"
cp "$work/signed/usr/lib/shim/mmx64.efi.signed" "$esp/EFI/BOOT/mmx64.efi"
cp "$work/signed/usr/lib/systemd/boot/efi/systemd-bootx64.efi.signed" "$esp/EFI/BOOT/grubx64.efi"
cp "$work/vmlinuz" "$work/system.zst" "$work/settings.cpio" "$esp/lanvoy/"
printf 'timeout 0\ndefault lanvoy.conf\n' >"$esp/loader/loader.conf"
cat >"$esp/loader/entries/lanvoy.conf" <<ENTRY
title $title
linux /lanvoy/vmlinuz
initrd /lanvoy/system.zst
initrd /lanvoy/settings.cpio
options console=tty0 console=ttyS0,115200 quiet
ENTRY
find "$esp" -exec touch -h -d "@$epoch" {} +
size=$(($(du -sk --apparent-size "$esp" | cut -f1) * 11 / 10 + 4096))
mkfs.vfat -C --invariant -i 4c564f59 -n "$fat" "$work/esp.img" "$size" >/dev/null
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
file=$name.img
if [ -n "$installer" ]; then
	# The Lanvoy machine image, compressed, and what the installer checks
	# it by. xorriso lays them out after the boot partition, which a
	# firmware reads as a FAT file system of its own size, so the rest of
	# the CD, which the boot entry's 0 gives it, does no harm.
	file=$name.iso
	zstd -q -T0 -10 -o "$work/iso/lanvoy.raw.zst" "$lanvoy_image"
	printf '{"version": "%s", "size": %d, "sha256": "%s"}\n' "$version" "$(stat -c %s "$lanvoy_image")" \
		"$(sha256sum "$lanvoy_image" | cut -d' ' -f1)" >"$work/iso/lanvoy-image.json"
fi
touch -d "@$epoch" "$work/iso" "$work/iso/"*
xorriso -as mkisofs -quiet -o "$output/$file" -iso-level 3 -V "$volume" \
	-e efi.img -no-emul-boot -boot-load-size 0 -efi-boot-part --efi-boot-image --protective-msdos-label \
	--modification-date="$stamp" "$work/iso"
sha256sum "$output/$file" | cut -d' ' -f1 >"$output/$file.sha256"
printf 'Built %s, SHA-256 %s\n' "$output/$file" "$(cat "$output/$file.sha256")"
