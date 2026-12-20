#!/usr/bin/env bash
# Signs a release of Lanvoy with its release key: the index of a repository
# build.sh published, under another key, and a detached signature beside each
# file named after it. The key must be the one KEYRING holds, which release
# images trust, so a wrong key fails here rather than on every machine. See
# CONTRIBUTING.md. The release workflow runs it with the key alone, on a
# runner that builds nothing.
#
#   sign.sh REPOSITORY GNUPGHOME KEYRING [FILE...]
set -euo pipefail
if [ $# -lt 3 ]; then
	printf 'usage: %s REPOSITORY GNUPGHOME KEYRING [FILE...]\n' "$0" >&2
	exit 2
fi
repository=$1 keyring=$3
export GNUPGHOME=$2
shift 3
dists=$repository/dists/trixie

key=$(gpg --batch --list-secret-keys --with-colons | awk -F: '/^fpr/ {print $10; exit}')
trusted=$(gpg --batch --show-keys --with-colons "$keyring" | awk -F: '/^fpr/ {print $10; exit}')
if [ -z "$key" ] || [ "$key" != "$trusted" ]; then
	printf 'sign.sh: the key is %s, but release images trust %s, from %s\n' "${key:-missing}" "$trusted" "$keyring" >&2
	exit 1
fi

sign() { gpg --batch --yes --local-user "$key" --digest-algo SHA512 "$@"; }
sign --clearsign --output "$dists/InRelease" "$dists/Release"
sign --detach-sign --armor --output "$dists/Release.gpg" "$dists/Release"
cp "$keyring" "$repository/lanvoy-archive-keyring.pgp"
for file in "$@"; do
	sign --detach-sign --armor --output "$file.asc" "$file"
done

# What a machine checks, with the key it trusts and nothing else.
verify() {
	local out
	out=$(gpgv --keyring "$(realpath "$keyring")" "$@" 2>&1) || {
		printf 'sign.sh: the signature does not verify: %s\n%s\n' "$1" "$out" >&2
		return 1
	}
}
verify "$dists/InRelease"
verify "$dists/Release.gpg" "$dists/Release"
for file in "$@"; do
	verify "$file.asc" "$file"
done
printf 'Signed %s and %d other files with %s\n' "$repository" $# "$key"
