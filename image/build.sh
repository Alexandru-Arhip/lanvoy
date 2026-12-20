#!/usr/bin/env bash
# Builds the Lanvoy machine image from Lanvoy's own repository: mkosi installs
# from it alone, and the image lists it alone and trusts only its key. See
# CONTRIBUTING.md. It runs in image/Containerfile's container, with the
# repository in /src/bin/repository. The image trusts the key KEYRING holds,
# by default the one that signed the repository; a release image trusts the
# release key, which signs the repository only once it is approved.
#
#   build.sh REPOSITORY_URL [KEYRING]

set -euo pipefail

if [ $# -lt 1 ] || [ $# -gt 2 ]; then
	printf 'usage: %s REPOSITORY_URL [KEYRING]\n' "$0" >&2
	exit 2
fi
url=$1
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
bin=$(dirname "$here")/bin
repository=$bin/repository output=$bin/image trees=$bin/image-trees cache=$bin/image-cache
keyring=${2:-$repository/lanvoy-archive-keyring.pgp}

rm -rf "$output" "$trees"
mkdir -p "$output" "$cache" "$trees/sandbox/etc/apt/sources.list.d" "$trees/extra/etc/apt/sources.list.d"

# What mkosi installs from: the repository, served on the container's own
# loopback, since mkosi's sandbox sees only configuration from outside it.
cat >"$trees/sandbox/etc/apt/sources.list.d/mkosi.sources" <<SOURCES
Types: deb
URIs: http://127.0.0.1:8000/
Suites: trixie
Components: main
Signed-By: /etc/apt/keyrings/lanvoy-archive-keyring.pgp
SOURCES
install -D -m 0644 "$repository/lanvoy-archive-keyring.pgp" "$trees/sandbox/etc/apt/keyrings/lanvoy-archive-keyring.pgp"
python3 -m http.server --bind 127.0.0.1 --directory "$repository" 8000 >/dev/null 2>&1 &
server=$!
trap 'kill "$server"' EXIT

# What the machine updates from: the repository at its address, and nothing
# else.
cat >"$trees/extra/etc/apt/sources.list.d/lanvoy.sources" <<SOURCES
# Lanvoy's own repository, which alone updates this machine; apt trusts only
# its key.
Types: deb
URIs: $url
Suites: trixie
Components: main
Signed-By: /usr/share/keyrings/lanvoy-archive-keyring.pgp
SOURCES
install -D -m 0644 "$keyring" "$trees/extra/usr/share/keyrings/lanvoy-archive-keyring.pgp"

cd "$here"
mkosi --sandbox-tree="$trees/sandbox" --extra-tree="$trees/extra" \
	--cache-directory="$cache" --output-directory="$output" --force build
qemu-img convert -O qcow2 "$output/lanvoy.raw" "$output/lanvoy.qcow2"
