#!/usr/bin/env bash
# Builds Lanvoy's Debian package from a release build of Lanvoy, Lanvoy's boot
# image, the copyright file packaging/copyright writes and the files beside
# this script. See CONTRIBUTING.md.
#
#   build.sh VERSION BINARY BOOT_IMAGE COPYRIGHT OUTPUT.deb

set -euo pipefail

if [ $# -ne 5 ]; then
	printf 'usage: %s VERSION BINARY BOOT_IMAGE COPYRIGHT OUTPUT.deb\n' "$0" >&2
	exit 2
fi
version=$1
binary=$2
boot_image=$3
copyright=$4
output=$5
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
[ -x "$binary" ] || {
	printf 'build.sh: %s is missing\n' "$binary" >&2
	exit 1
}
[ -f "$boot_image" ] || {
	printf 'build.sh: %s is missing\n' "$boot_image" >&2
	exit 1
}
[ -s "$copyright" ] || {
	printf 'build.sh: %s is missing\n' "$copyright" >&2
	exit 1
}

# Modes are set here, whatever the builder's own.
umask 022
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
# mktemp makes the folder private; installed as the package's root, it
# stands for the machine's /.
chmod 0755 "$root"

install -D -m 0755 "$binary" "$root/usr/bin/lanvoy"
install -D -m 0644 "$here/lanvoy.env" "$root/etc/lanvoy/lanvoy.env"
install -D -m 0644 "$here/lanvoy.service" "$root/usr/lib/systemd/system/lanvoy.service"
install -D -m 0644 "$here/lanvoy.path" "$root/usr/lib/systemd/system/lanvoy.path"
install -D -m 0644 "$here/lanvoy-setup.socket" "$root/usr/lib/systemd/system/lanvoy-setup.socket"
install -D -m 0644 "$here/lanvoy-setup@.service" "$root/usr/lib/systemd/system/lanvoy-setup@.service"
install -D -m 0644 "$here/lanvoy-update.socket" "$root/usr/lib/systemd/system/lanvoy-update.socket"
install -D -m 0644 "$here/lanvoy-update@.service" "$root/usr/lib/systemd/system/lanvoy-update@.service"
install -D -m 0644 "$here/lanvoy-prepare.service" "$root/usr/lib/systemd/system/lanvoy-prepare.service"
install -D -m 0755 "$here/prepare" "$root/usr/lib/lanvoy/prepare"
install -D -m 0644 "$boot_image" "$root/usr/lib/lanvoy/boot.img"
for console in getty@tty1 serial-getty@ttyS0; do
	install -D -m 0644 "$here/lanvoy-console.conf" "$root/usr/lib/systemd/system/$console.service.d/lanvoy-console.conf"
done
install -D -m 0644 "$here/lanvoy.sysusers" "$root/usr/lib/sysusers.d/lanvoy.conf"
install -D -m 0644 "$copyright" "$root/usr/share/doc/lanvoy/copyright"

install -d -m 0755 "$root/DEBIAN"
sed "s/{{version}}/$version/" "$here/DEBIAN/control" >"$root/DEBIAN/control"
install -m 0644 "$here/DEBIAN/conffiles" "$root/DEBIAN/conffiles"
install -m 0755 "$here/DEBIAN/preinst" "$here/DEBIAN/postinst" "$here/DEBIAN/prerm" "$here/DEBIAN/postrm" "$root/DEBIAN/"

dpkg-deb --root-owner-group --build "$root" "$output" >/dev/null
printf 'Built %s\n' "$output"
