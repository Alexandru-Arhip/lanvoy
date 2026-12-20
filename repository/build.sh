#!/usr/bin/env bash
# Builds Lanvoy's package repository with aptly: the packages in
# repository/packages and their dependencies, from one dated snapshot of
# Debian, its updates and its security fixes, plus Lanvoy's own package,
# published as a static tree whose index is signed with Lanvoy's key. See
# CONTRIBUTING.md. It runs in image/Containerfile's container.
#
#   build.sh SNAPSHOT PACKAGE GNUPGHOME OUTPUT CACHE

set -euo pipefail

if [ $# -ne 5 ]; then
	printf 'usage: %s SNAPSHOT PACKAGE GNUPGHOME OUTPUT CACHE\n' "$0" >&2
	exit 2
fi
snapshot=$1 package=$2 output=$4 cache=$5
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# gpg wants its folder to belong to the user it runs as.
GNUPGHOME=$(mktemp -d)
export GNUPGHOME
trap 'rm -rf "$GNUPGHOME"' EXIT
cp -r "$3/." "$GNUPGHOME/"

key=$(gpg --batch --list-secret-keys --with-colons | awk -F: '/^fpr/ {print $10; exit}')
[ -n "$key" ] || {
	printf 'build.sh: %s holds no signing key\n' "$GNUPGHOME" >&2
	exit 1
}

mkdir -p "$cache" "$output"
config=$cache/aptly.conf
cat >"$config" <<CONFIG
{
	"rootDir": "$cache/aptly",
	"architectures": ["amd64"],
	"gpgProvider": "gpg2",
	"downloadConcurrency": 8,
	"FileSystemPublishEndpoints": {"lanvoy": {"rootDir": "$output", "linkMethod": "copy"}}
}
CONFIG
apt() { aptly -config="$config" "$@"; }

# aptly's filter: Debian's required packages, the list without its comments,
# and what Lanvoy's own package depends on, since aptly follows dependencies
# only within each Debian mirror.
depends=$(dpkg-deb --field "$package" Depends | sed -e 's/[,|]/\n/g' | sed -e 's/(.*//' -e 's/[[:space:]]//g' -e '/^$/d')
filter="Priority (required) | $({
	sed -e 's/#.*//' -e 's/[[:space:]]//g' -e '/^$/d' "$here/packages"
	printf '%s\n' "$depends"
} | sort -u | paste -sd'|' | sed 's/|/ | /g')"

# Debian, its updates and its security fixes, each checked against Debian's
# own signatures as it is copied. The security archive calls its component
# updates/main.
keyring=/usr/share/keyrings/debian-archive-keyring.gpg
mirrors=()
while read -r name archive suite component; do
	apt mirror drop -force "$name" >/dev/null 2>&1 || true
	apt mirror create -keyring="$keyring" -filter="$filter" -filter-with-deps \
		"$name" "https://snapshot.debian.org/archive/$archive/$snapshot/" "$suite" "$component" >/dev/null
	apt mirror update -keyring="$keyring" "$name" >/dev/null
	apt snapshot drop -force "$name" >/dev/null 2>&1 || true
	apt snapshot create "$name" from mirror "$name" >/dev/null
	mirrors+=("$name")
done <<MIRRORS
debian debian trixie main
debian-updates debian trixie-updates main
debian-security debian-security trixie-security updates/main
MIRRORS

apt repo drop -force lanvoy >/dev/null 2>&1 || true
apt repo create lanvoy >/dev/null
apt repo add lanvoy "$package" >/dev/null
apt snapshot drop -force lanvoy >/dev/null 2>&1 || true
apt snapshot create lanvoy from repo lanvoy >/dev/null

# The newest version of each package across all four.
apt publish drop -force-drop trixie filesystem:lanvoy: >/dev/null 2>&1 || true
apt snapshot drop -force merged >/dev/null 2>&1 || true
apt snapshot merge -latest merged "${mirrors[@]}" lanvoy >/dev/null
# The filter again, over the newest versions alone: a package that a fix
# renamed, such as the kernel of an older point release, which its
# replacement no longer depends on, stays out.
apt snapshot drop -force final >/dev/null 2>&1 || true
apt snapshot filter -with-deps merged final "$filter" >/dev/null
# Every package's dependencies are in the repository.
if missing=$(apt snapshot verify final | sed -n '/^Missing dependencies/,$p' | grep .); then
	printf 'build.sh: the repository lacks dependencies; add them to repository/packages:\n%s\n' "$missing" >&2
	exit 1
fi
apt publish snapshot -distribution=trixie -component=main -origin=Lanvoy -label=Lanvoy \
	-gpg-key="$key" final filesystem:lanvoy: >/dev/null

gpg --batch --export "$key" >"$output/lanvoy-archive-keyring.pgp"
printf 'Published %s packages to %s, signed with %s\n' \
	"$(apt snapshot show final | awk -F': ' '/^Number of packages/ {print $2}')" "$output" "$key"
