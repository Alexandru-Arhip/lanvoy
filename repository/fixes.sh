#!/usr/bin/env bash
# Lists what Debian changed between two dated snapshots in the packages
# Lanvoy builds in: Debian's required packages and those repository/packages
# lists, Lanvoy's package depends on and boot/mkosi.conf installs, with what
# apt installs with them, which is what the machine image and the boot image
# hold; the repository also carries the alternatives apt passes over, such as
# locales-all, which no machine installs. One line per source package and
# change, SOURCE FROM TO PACKAGES: its packages' version in each snapshot, -
# where one lacks them, and the packages, separated by commas; nothing when
# the snapshots agree. See CONTRIBUTING.md. It runs in a Debian container,
# from the checkout.
#
#   fixes.sh FROM TO

set -euo pipefail
export LC_ALL=C

if [ $# -ne 2 ]; then
	printf 'usage: %s FROM TO\n' "$0" >&2
	exit 2
fi
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# A key's value, with the indented lines that continue it, as in Debian's
# control files and mkosi's settings.
value() { awk -v key="$1" 'index($0, key) == 1 {print substr($0, length(key) + 1); on = 1; next} on && /^[ \t]/ {print; next} {on = 0}' "$2"; }

# The names, without comments, versions, alternatives' bars or Lanvoy's own.
names=$(
	{
		sed -e 's/#.*//' "$here/packages"
		value Depends: "$here/../packaging/DEBIAN/control" | sed -e 's/([^)]*)//g' -e 's/[,|]/ /g'
		value Packages= "$here/../boot/mkosi.conf" | sed -e 's/#.*//'
	} | tr -s '[:blank:]' '\n' | sed -e '/^$/d' -e '/^lanvoy$/d' | sort -u
)

# Runs an apt command over one snapshot's index alone, for a system that holds
# nothing. apt checks the index against Debian's signatures, so plain HTTP
# will do.
in_snapshot() {
	local dir=$work/$1
	shift
	"$@" -o Dir::Etc::SourceList=/dev/null -o Dir::Etc::SourceParts="$dir/sources" -o Dir::Etc::Parts="$dir/parts" \
		-o Dir::State::Lists="$dir/lists" -o Dir::State::status="$dir/status" -o Dir::Cache="$dir/cache" \
		-o APT::Architecture=amd64 -o APT::Architectures::=amd64 -o Acquire::Languages=none \
		-o APT::Sandbox::User=root -o APT::Install-Recommends=false
}

# What apt installs of the names, and of Debian's required packages, from one
# snapshot: NAME VERSION, a line each.
installed() {
	local dir=$work/$1
	mkdir -p "$dir/sources" "$dir/parts" "$dir/lists/partial" "$dir/cache/archives/partial"
	: >"$dir/status"
	cat >"$dir/sources/debian.sources" <<SOURCES
Types: deb
URIs: http://snapshot.debian.org/archive/debian/$1/
Suites: trixie trixie-updates
Components: main non-free-firmware
Signed-By: /usr/share/keyrings/debian-archive-keyring.pgp
Check-Valid-Until: no

Types: deb
URIs: http://snapshot.debian.org/archive/debian-security/$1/
Suites: trixie-security
Components: main non-free-firmware
Signed-By: /usr/share/keyrings/debian-archive-keyring.pgp
Check-Valid-Until: no
SOURCES
	in_snapshot "$1" apt-get -q update >"$dir/update.log" 2>&1 || {
		cat "$dir/update.log" >&2
		return 1
	}
	local required
	required=$(in_snapshot "$1" apt-cache dumpavail | awk '/^Package:/ {name = $2} /^Priority: required$/ {print name}' | sort -u)
	# shellcheck disable=SC2086 # a word each
	in_snapshot "$1" apt-get -q install --simulate $names $required |
		awk '$1 == "Inst" {sub(/^\(/, "", $3); print $2, $3}' | sort -u
}

installed "$1" >"$work/from"
installed "$2" >"$work/to"
[ -s "$work/from" ] && [ -s "$work/to" ] || {
	printf 'fixes.sh: apt installed nothing from %s or %s\n' "$1" "$2" >&2
	exit 1
}

# Each changed package with its source package, from the snapshot that has
# it, the newer one first, then grouped by source and change.
join -a 1 -a 2 -e - -o 0,1.2,2.2 "$work/from" "$work/to" | awk '$2 != $3' |
	while read -r name from to; do
		if [ "$to" != - ]; then snapshot=$2 version=$to; else snapshot=$1 version=$from; fi
		source=$(in_snapshot "$snapshot" apt-cache show "$name=$version" | awk '/^Source:/ {print $2; exit}')
		printf '%s %s %s %s\n' "${source:-$name}" "$from" "$to" "$name"
	done |
	sort |
	awk '{key = $1 " " $2 " " $3} key == last {names = names "," $4; next} {if (last != "") print last, names; last = key; names = $4} END {if (last != "") print last, names}'
