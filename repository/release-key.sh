#!/usr/bin/env bash
# Makes Lanvoy's release key in DIR, a new folder on a medium kept offline:
# a primary key, which only certifies, and a subkey, which signs releases.
# DIR keeps the GnuPG folder, with the revocation certificate GnuPG makes,
# and the signing subkey alone, armored, for the release environment's
# secret; KEYRING gets the public half, which release images trust. See
# CONTRIBUTING.md. It runs in image/Containerfile's container.
#
#   release-key.sh DIR KEYRING
set -euo pipefail
if [ $# -ne 2 ]; then
	printf 'usage: %s DIR KEYRING\n' "$0" >&2
	exit 2
fi
dir=$1 keyring=$2
export GNUPGHOME=$dir/gnupg
mkdir -m 0700 "$GNUPGHOME"

gpg --batch --passphrase '' --quick-generate-key 'Lanvoy release' ed25519 cert never 2>/dev/null
key=$(gpg --batch --list-keys --with-colons | awk -F: '/^fpr/ {print $10; exit}')
gpg --batch --passphrase '' --quick-add-key "$key" ed25519 sign never 2>/dev/null

(
	umask 077
	gpg --batch --armor --export-secret-subkeys "$key" >"$dir/lanvoy-release-signing-subkey.asc"
)
gpg --batch --export "$key" >"$keyring"
printf 'Made the release key %s in %s, and its public half in %s.\n' "$key" "$dir" "$keyring"
printf 'The release environment'\''s secret RELEASE_SIGNING_KEY takes %s.\n' "$dir/lanvoy-release-signing-subkey.asc"
