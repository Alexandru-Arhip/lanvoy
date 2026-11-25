#!/usr/bin/env bash
# Creates and destroys the lab: two Debian machines in libvirt, made from the
# official cloud image, the same way every time, and a third that runs the
# Lanvoy machine image. See CONTRIBUTING.md.
#
#   lab.sh up          create both Debian machines, and wait until they answer
#   lab.sh image-up    create the image's machine from bin/image/lanvoy.qcow2,
#                      without starting it; its test starts it
#   lab.sh image-down  destroy the image's machine
#   lab.sh down        destroy every machine; the verified image stays

set -euo pipefail

export LIBVIRT_DEFAULT_URI=qemu:///system

LAB=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
REPO=$(dirname "$LAB")
STATE=$REPO/.dev
KEY=$STATE/lab_ed25519
KNOWN_HOSTS=$STATE/lab_known_hosts

POOL=lanvoy-lab
POOL_DIR=/var/lib/libvirt/images/lanvoy-lab
NETWORK=lanvoy-lab
DISK_SIZE=20G
IMAGE_MACHINE=lab-image
IMAGE_DISK_SIZE=8G # Larger than the image, so its first boot grows into it.
READY_TIMEOUT=300  # seconds

# Debian 13, pinned to one build, checked against its published checksum.
IMAGE_BUILD=20261123-2671
IMAGE=debian-13-genericcloud-amd64-$IMAGE_BUILD.qcow2
IMAGE_URL=https://cloud.debian.org/images/cloud/trixie/$IMAGE_BUILD/$IMAGE
IMAGE_SHA512=76488ba3bea2349cc595fedad7748b8ba98d6b36da398eaf2bbbae3db896ba1017d4ff41cd277926784cef2c1c11145a0d600f9b4afde9b8f174d698db0cda03

say() { printf 'lab: %s\n' "$*"; }
die() {
	printf 'lab: %s\n' "$*" >&2
	exit 1
}

# hosts prints "host-name MAC address" for each host in network.xml.
hosts() {
	sed -n "s/.*<host mac='\([^']*\)' name='\([^']*\)' ip='\([^']*\)'.*/\2 \1 \3/p" "$LAB/network.xml"
}

# machines prints the hosts made from Debian's cloud image.
machines() {
	hosts | grep -E '^lab-[0-9]+ '
}

exists() { virsh "$1" "${@:2}" >/dev/null 2>&1; }

up() {
	command -v virsh >/dev/null || die "virsh is missing; install libvirt"
	command -v genisoimage >/dev/null || die "genisoimage is missing; install it"
	command -v swtpm >/dev/null || die "swtpm is missing; install swtpm and swtpm-tools"
	local name mac address
	while read -r name mac address; do
		if exists dominfo "lanvoy-$name"; then
			die "lanvoy-$name exists; run make lab-down first"
		fi
	done < <(machines)

	ensure_key
	WORK=$(mktemp -d "$STATE/lab.XXXXXX")
	trap 'rm -rf "$WORK"' EXIT
	ensure_pool
	ensure_image
	ensure_network
	while read -r name mac address; do
		create "$name" "$mac"
	done < <(machines)
	while read -r name mac address; do
		wait_ready "$name" "$address"
	done < <(machines)

	say "ready; sign in with:"
	while read -r name mac address; do
		say "  ssh -i $KEY -o UserKnownHostsFile=$KNOWN_HOSTS debian@$address   # $name"
	done < <(machines)
}

ensure_key() {
	mkdir -p "$STATE"
	if [[ ! -f $KEY ]]; then
		ssh-keygen -q -t ed25519 -N '' -C lanvoy-lab -f "$KEY"
		say "created the lab's SSH key, $KEY"
	fi
}

ensure_pool() {
	if ! exists pool-info "$POOL"; then
		virsh -q pool-define-as "$POOL" dir --target "$POOL_DIR" >/dev/null
		virsh -q pool-build "$POOL" >/dev/null
		say "created the storage pool $POOL in $POOL_DIR"
	fi
	if [[ $(virsh pool-info "$POOL" | awk '/^State:/ {print $2}') != running ]]; then
		virsh -q pool-start "$POOL" >/dev/null
	fi
}

ensure_image() {
	if exists vol-info --pool "$POOL" "$IMAGE"; then
		return
	fi
	say "downloading $IMAGE"
	curl -fL --progress-bar -o "$WORK/$IMAGE" "$IMAGE_URL"
	echo "$IMAGE_SHA512  $WORK/$IMAGE" | sha512sum --check --quiet ||
		die "$IMAGE does not match its published checksum"
	virsh -q vol-create-as "$POOL" "$IMAGE" "$(stat -c %s "$WORK/$IMAGE")" --format raw >/dev/null
	virsh -q vol-upload --pool "$POOL" "$IMAGE" "$WORK/$IMAGE"
	say "kept the verified image in the pool $POOL"
}

ensure_network() {
	if ! exists net-info "$NETWORK"; then
		virsh -q net-define "$LAB/network.xml" >/dev/null
	fi
	if [[ $(virsh net-info "$NETWORK" | awk '/^Active:/ {print $2}') != yes ]]; then
		virsh -q net-start "$NETWORK" >/dev/null
	fi
}

# create makes a machine's disk over the image, its cloud-init disc and the
# machine itself, then starts it.
create() {
	local name=$1 mac=$2 domain=lanvoy-$1
	local work=$WORK/$domain
	mkdir "$work"

	virsh -q vol-create-as "$POOL" "$domain.qcow2" "$DISK_SIZE" --format qcow2 \
		--backing-vol "$IMAGE" --backing-vol-format qcow2 >/dev/null

	printf 'instance-id: %s\nlocal-hostname: %s\n' "$domain" "$name" >"$work/meta-data"
	sed "s|{{key}}|$(cat "$KEY.pub")|" "$LAB/user-data.yaml" >"$work/user-data"
	genisoimage -quiet -output "$work/seed.iso" -volid cidata -joliet -rock "$work/user-data" "$work/meta-data"
	virsh -q vol-create-as "$POOL" "$domain-seed.iso" "$(stat -c %s "$work/seed.iso")" --format raw >/dev/null
	virsh -q vol-upload --pool "$POOL" "$domain-seed.iso" "$work/seed.iso"

	sed -e "s|{{name}}|$domain|g" -e "s|{{mac}}|$mac|g" "$LAB/machine.xml" >"$work/machine.xml"
	virsh -q define "$work/machine.xml" >/dev/null
	virsh -q start "$domain" >/dev/null
	say "started $domain"
}

# wait_ready waits until the machine answers over SSH with its host name and
# cloud-init has finished, then has it write what it holds in memory to its
# disk: the host keys cloud-init makes at first boot would otherwise be lost
# if the machine is stopped hard within the next half minute.
wait_ready() {
	local name=$1 address=$2 deadline=$((SECONDS + READY_TIMEOUT))
	# shellcheck disable=SC2016 # $(hostname) runs on the machine.
	until ssh -n -q -i "$KEY" -o BatchMode=yes -o ConnectTimeout=3 \
		-o StrictHostKeyChecking=accept-new -o UserKnownHostsFile="$KNOWN_HOSTS" \
		"debian@$address" 'cloud-init status --wait >/dev/null && sync && [ "$(hostname)" = '"$name"' ]' 2>/dev/null; do
		if ((SECONDS > deadline)); then
			die "lanvoy-$name did not answer at $address within $READY_TIMEOUT seconds"
		fi
		sleep 3
	done
	say "lanvoy-$name answers at $address"
}

image_up() {
	local image=$REPO/bin/image/lanvoy.qcow2 domain=lanvoy-$IMAGE_MACHINE name mac address
	command -v swtpm >/dev/null || die "swtpm is missing; install swtpm and swtpm-tools"
	[[ -f $image ]] || die "$image is missing; run make image"
	exists dominfo "$domain" && die "$domain exists; run lab.sh image-down first"
	read -r name mac address < <(hosts | grep -E "^$IMAGE_MACHINE ")

	WORK=$(mktemp -d "$STATE/lab.XXXXXX")
	trap 'rm -rf "$WORK"' EXIT
	ensure_pool
	ensure_network
	virsh -q vol-create-as "$POOL" "$domain.qcow2" "$(stat -c %s "$image")" --format qcow2 >/dev/null
	virsh -q vol-upload --pool "$POOL" "$domain.qcow2" "$image"
	virsh -q vol-resize --pool "$POOL" "$domain.qcow2" "$IMAGE_DISK_SIZE" >/dev/null
	sed -e "s|{{name}}|$domain|g" -e "s|{{mac}}|$mac|g" "$LAB/image.xml" >"$WORK/image.xml"
	virsh -q define "$WORK/image.xml" >/dev/null
	say "created $domain at $address from $image; its serial port is 127.0.0.1:4555"
}

# destroy stops a machine and removes it, its firmware variables, its TPM and
# its disks.
destroy() {
	local domain=$1 volume
	if exists dominfo "$domain"; then
		if [[ $(virsh domstate "$domain") == running ]]; then
			virsh -q destroy "$domain" >/dev/null
		fi
		virsh -q undefine --nvram --tpm "$domain" >/dev/null
		say "destroyed $domain"
	fi
	for volume in "$domain.qcow2" "$domain-seed.iso"; do
		if exists vol-info --pool "$POOL" "$volume"; then
			virsh -q vol-delete --pool "$POOL" "$volume" >/dev/null
		fi
	done
}

image_down() {
	destroy "lanvoy-$IMAGE_MACHINE"
}

down() {
	local name mac address
	while read -r name mac address; do
		destroy "lanvoy-$name"
	done < <(hosts)

	if exists net-info "$NETWORK"; then
		if [[ $(virsh net-info "$NETWORK" | awk '/^Active:/ {print $2}') == yes ]]; then
			virsh -q net-destroy "$NETWORK" >/dev/null
		fi
		virsh -q net-undefine "$NETWORK" >/dev/null
		say "removed the network $NETWORK"
	fi
	rm -f "$KNOWN_HOSTS"
}

case ${1:-} in
up) up ;;
image-up) image_up ;;
image-down) image_down ;;
down) down ;;
*) die "usage: lab.sh up|image-up|image-down|down" ;;
esac
