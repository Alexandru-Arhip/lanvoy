#!/usr/bin/env bash
# Creates and destroys the lab in libvirt, the same way every time: two Debian
# machines and an Ubuntu one, made from the official cloud images; a Proxmox
# machine, made from a disk built once; and one that runs the Lanvoy machine
# image. See CONTRIBUTING.md.
#
#   lab.sh up          create the Debian, Ubuntu and Proxmox machines, and wait
#                      until they answer; builds the Proxmox disk if missing
#   lab.sh pve-base    build the Proxmox disk again, from today's packages
#   lab.sh image-up    create the image's machine from bin/image/lanvoy.qcow2,
#                      without starting it; its test starts it
#   lab.sh image-down  destroy the image's machine
#   lab.sh down        destroy every machine; the verified images and the
#                      Proxmox disk stay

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
GATEWAY=192.168.150.1 # The lab network's own address, in network.xml.
# DATA_NETWORK is isolated; DATA_MACHINES each have two cards on it.
DATA_NETWORK=lanvoy-lab-data
DATA_MACHINES="lab-1 lab-3 lab-pve"
DISK_SIZE=20G
IMAGE_MACHINE=lab-image
IMAGE_DISK_SIZE=8G # Larger than the image, so its first boot grows into it.
READY_TIMEOUT=300  # seconds

# Debian 13, pinned to one build, checked against its published checksum.
IMAGE_BUILD=20261123-2671
IMAGE=debian-13-genericcloud-amd64-$IMAGE_BUILD.qcow2
IMAGE_URL=https://cloud.debian.org/images/cloud/trixie/$IMAGE_BUILD/$IMAGE
IMAGE_SHA512=76488ba3bea2349cc595fedad7748b8ba98d6b36da398eaf2bbbae3db896ba1017d4ff41cd277926784cef2c1c11145a0d600f9b4afde9b8f174d698db0cda03

# Ubuntu 24.04 LTS, pinned to one build, checked against its published
# checksum.
UBUNTU_BUILD=20261017
UBUNTU_IMAGE=ubuntu-24.04-server-cloudimg-amd64-$UBUNTU_BUILD.img
UBUNTU_URL=https://cloud-images.ubuntu.com/releases/noble/release-$UBUNTU_BUILD/ubuntu-24.04-server-cloudimg-amd64.img
UBUNTU_SHA256=04e8f2461a16a44e78a370284471f29616cdd9baf1893df25807b71f985b6c94

# The Proxmox disk: Debian 13 with Proxmox VE and Proxmox Backup Server,
# built once by lab/proxmox.sh, since Proxmox's repositories keep no dated
# snapshots. Its versions are written beside it.
PVE_MACHINE=lab-pve
PVE_BASE=lanvoy-pve-base.qcow2
PVE_VERSIONS=$STATE/pve-base-versions

say() { printf 'lab: %s\n' "$*"; }
die() {
	printf 'lab: %s\n' "$*" >&2
	exit 1
}

# hosts prints "host-name MAC address" for each host in network.xml.
hosts() {
	sed -n "s/.*<host mac='\([^']*\)' name='\([^']*\)' ip='\([^']*\)'.*/\2 \1 \3/p" "$LAB/network.xml"
}

# machines prints the hosts lab.sh up creates: all but the image's.
machines() {
	hosts | grep -v -E "^$IMAGE_MACHINE "
}

# base names the volume a machine's disk starts from.
base() {
	case $1 in
	"$PVE_MACHINE") echo "$PVE_BASE" ;;
	lab-3) echo "$UBUNTU_IMAGE" ;;
	*) echo "$IMAGE" ;;
	esac
}

# memory gives a machine's memory, in GiB: Proxmox needs more.
memory() {
	case $1 in
	"$PVE_MACHINE") echo 4 ;;
	lab-3) echo 1 ;;
	*) echo 2 ;;
	esac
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
	fetch "$IMAGE" "$IMAGE_URL" sha512sum "$IMAGE_SHA512"
	fetch "$UBUNTU_IMAGE" "$UBUNTU_URL" sha256sum "$UBUNTU_SHA256"
	ensure_network
	if ! exists vol-info --pool "$POOL" "$PVE_BASE"; then
		build_pve_base
	fi
	while read -r name mac address; do
		create "$name" "$mac" "$(memory "$name")" "$(base "$name")"
	done < <(machines)
	while read -r name mac address; do
		wait_ready "$name" "$address"
	done < <(machines)
	without_subscription
	proxmox_network

	say "ready; sign in with:"
	while read -r name mac address; do
		say "  ssh -i $KEY -o UserKnownHostsFile=$KNOWN_HOSTS debian@$address   # $name"
	done < <(machines)
}

# without_subscription disables lab-pve's enterprise repositories, as an
# administrator without a subscription would: they refuse it, and Lanvoy
# changes no packages while a source fails.
without_subscription() {
	local name mac address
	while read -r name mac address; do
		[[ $name == "$PVE_MACHINE" ]] || continue
		lab_ssh "$address" "sudo sh -c 'for f in /etc/apt/sources.list.d/*enterprise*.sources; do [ -f \"\$f\" ] || continue; grep -q \"^Enabled:\" \"\$f\" || printf \"Enabled: no\\n\" >>\"\$f\"; done'"
	done < <(machines)
}

# proxmox_network gives lab-pve the network Proxmox's installer leaves, as
# lab/proxmox-network.sh writes it, and waits until lab-pve starts again on
# it.
proxmox_network() {
	local name mac address boot now deadline
	read -r name mac address < <(hosts | grep -E "^$PVE_MACHINE ")
	boot=$(lab_ssh "$address" cat /proc/sys/kernel/random/boot_id </dev/null)
	lab_ssh "$address" sudo sh -s -- "$address" "$GATEWAY" <"$LAB/proxmox-network.sh"
	deadline=$((SECONDS + READY_TIMEOUT))
	while :; do
		now=$(lab_ssh "$address" cat /proc/sys/kernel/random/boot_id </dev/null 2>/dev/null) || now=""
		[[ -n $now && $now != "$boot" ]] && break
		((SECONDS < deadline)) || die "lanvoy-$name did not start again on Proxmox's network within $READY_TIMEOUT seconds"
		sleep 3
	done
	wait_ready "$name" "$address"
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

# fetch downloads a cloud image into the pool once, checked against its
# published checksum.
fetch() {
	local volume=$1 url=$2 check=$3 sum=$4
	if exists vol-info --pool "$POOL" "$volume"; then
		return
	fi
	say "downloading $volume"
	curl -fL --progress-bar -o "$WORK/$volume" "$url"
	echo "$sum  $WORK/$volume" | "$check" --check --quiet ||
		die "$volume does not match its published checksum"
	virsh -q vol-create-as "$POOL" "$volume" "$(stat -c %s "$WORK/$volume")" --format raw >/dev/null
	virsh -q vol-upload --pool "$POOL" "$volume" "$WORK/$volume"
	rm -f "$WORK/$volume"
	say "kept the verified image $volume in the pool $POOL"
}

ensure_network() {
	local network file
	for network in "$NETWORK:network.xml" "$DATA_NETWORK:network-data.xml"; do
		file=${network#*:}
		network=${network%%:*}
		if ! exists net-info "$network"; then
			virsh -q net-define "$LAB/$file" >/dev/null
		fi
		if [[ $(virsh net-info "$network" | awk '/^Active:/ {print $2}') != yes ]]; then
			virsh -q net-start "$network" >/dev/null
		fi
	done
}

# create makes a machine's disk over the volume it starts from, its
# cloud-init disc and the machine itself, then starts it. The domain may be
# named apart from the host, as the Proxmox disk's build is.
create() {
	local name=$1 mac=$2 memory=$3 base=$4 domain=${5:-lanvoy-$1}
	local work=$WORK/$domain
	mkdir "$work"

	virsh -q vol-create-as "$POOL" "$domain.qcow2" "$DISK_SIZE" --format qcow2 \
		--backing-vol "$base" --backing-vol-format qcow2 >/dev/null

	printf 'instance-id: %s\nlocal-hostname: %s\n' "$domain" "$name" >"$work/meta-data"
	sed "s|{{key}}|$(cat "$KEY.pub")|" "$LAB/user-data.yaml" >"$work/user-data"
	genisoimage -quiet -output "$work/seed.iso" -volid cidata -joliet -rock "$work/user-data" "$work/meta-data"
	virsh -q vol-create-as "$POOL" "$domain-seed.iso" "$(stat -c %s "$work/seed.iso")" --format raw >/dev/null
	virsh -q vol-upload --pool "$POOL" "$domain-seed.iso" "$work/seed.iso"

	sed -e "s|{{name}}|$domain|g" -e "s|{{mac}}|$mac|g" -e "s|{{memory}}|$memory|g" "$LAB/machine.xml" >"$work/machine.xml"
	virsh -q define "$work/machine.xml" >/dev/null
	# The data cards take their addresses from the machine's own: the last
	# byte, after 52:54:00:4c:42 and 52:54:00:4c:43.
	if [[ $domain == "lanvoy-$name" && " $DATA_MACHINES " == *" $name "* ]]; then
		local card
		for card in 42 43; do
			virsh -q attach-interface --domain "$domain" --type network --source "$DATA_NETWORK" \
				--model virtio --mac "52:54:00:4c:$card:${mac##*:}" --config >/dev/null
		done
	fi
	virsh -q start "$domain" >/dev/null
	say "started $domain"
}

# wait_ready waits until the machine answers over SSH with its host name and
# cloud-init has finished, then has it write what it holds in memory to its
# disk: the host keys cloud-init makes at first boot would otherwise be lost
# if the machine is stopped hard within the next half minute. cloud-init's
# "degraded done" counts as finished: on Proxmox, root's authorized_keys lives
# in Proxmox's cluster file system, which is not mounted yet when cloud-init
# would write it, and the lab signs in as debian.
wait_ready() {
	local name=$1 address=$2 deadline=$((SECONDS + READY_TIMEOUT))
	# shellcheck disable=SC2016 # $(hostname) runs on the machine.
	until ssh -n -q -i "$KEY" -o BatchMode=yes -o ConnectTimeout=3 \
		-o StrictHostKeyChecking=accept-new -o UserKnownHostsFile="$KNOWN_HOSTS" \
		"debian@$address" 'cloud-init status --wait >/dev/null; s=$?; { [ $s -eq 0 ] || [ $s -eq 2 ]; } && sync && [ "$(hostname)" = '"$name"' ]' 2>/dev/null; do
		if ((SECONDS > deadline)); then
			die "lanvoy-$name did not answer at $address within $READY_TIMEOUT seconds"
		fi
		sleep 3
	done
	say "lanvoy-$name answers at $address"
}

# lab_ssh runs a command on a lab machine as the lab's user.
lab_ssh() {
	local address=$1
	ssh -q -i "$KEY" -o BatchMode=yes -o ConnectTimeout=5 \
		-o StrictHostKeyChecking=accept-new -o UserKnownHostsFile="$KNOWN_HOSTS" "debian@$address" "${@:2}"
}

# build_pve_base installs Proxmox VE and Proxmox Backup Server on a Debian 13
# machine with lab-pve's name and address, as lab/proxmox.sh does, and keeps
# a copy of its disk as the one lab-pve is made from. Only a build that
# finishes replaces that disk.
build_pve_base() {
	local name mac address domain=lanvoy-pve-build
	read -r name mac address < <(hosts | grep -E "^$PVE_MACHINE ")
	exists dominfo "lanvoy-$PVE_MACHINE" && die "lanvoy-$PVE_MACHINE exists; run make lab-down first"
	destroy "$domain"
	say "building $PVE_BASE: Proxmox VE and Proxmox Backup Server on Debian 13; this takes a while"
	# The build's host keys are not lab-pve's.
	local KNOWN_HOSTS=$WORK/pve-base-known-hosts
	create "$name" "$mac" "$(memory "$name")" "$IMAGE" "$domain"
	wait_ready "$name" "$address"
	lab_ssh "$address" sudo bash -s -- kernel "$address" <"$LAB/proxmox.sh" >"$STATE/pve-base-kernel.log" 2>&1 ||
		die "installing Proxmox's kernel failed; see $STATE/pve-base-kernel.log, and the machine $domain"
	lab_ssh "$address" sudo systemctl reboot || true
	local deadline=$((SECONDS + READY_TIMEOUT))
	until lab_ssh "$address" 'uname -r | grep -q pve' 2>/dev/null; do
		((SECONDS > deadline)) && die "$domain did not come back with Proxmox's kernel within $READY_TIMEOUT seconds"
		sleep 5
	done
	lab_ssh "$address" sudo bash -s -- packages <"$LAB/proxmox.sh" >"$STATE/pve-base-packages.log" 2>&1 ||
		die "installing Proxmox VE and Proxmox Backup Server failed; see $STATE/pve-base-packages.log, and the machine $domain"
	grep -E '^(proxmox-ve|proxmox-backup-server|pve-manager) ' "$STATE/pve-base-packages.log" >"$PVE_VERSIONS"
	lab_ssh "$address" sudo systemctl poweroff || true
	deadline=$((SECONDS + READY_TIMEOUT))
	until [[ $(virsh domstate "$domain") == "shut off" ]]; do
		((SECONDS > deadline)) && die "$domain did not stop within $READY_TIMEOUT seconds"
		sleep 2
	done
	virsh -q undefine --nvram --tpm "$domain" >/dev/null
	virsh -q vol-delete --pool "$POOL" "$domain-seed.iso" >/dev/null
	if exists vol-info --pool "$POOL" "$PVE_BASE"; then
		virsh -q vol-delete --pool "$POOL" "$PVE_BASE" >/dev/null
	fi
	# A whole copy, which no longer depends on Debian's image.
	virsh -q vol-clone --pool "$POOL" "$domain.qcow2" "$PVE_BASE" >/dev/null
	virsh -q vol-delete --pool "$POOL" "$domain.qcow2" >/dev/null
	say "kept $PVE_BASE in the pool $POOL, with:"
	sed 's/^/lab:   /' "$PVE_VERSIONS"
}

# pve_base builds the Proxmox disk again, on purpose.
pve_base() {
	command -v virsh >/dev/null || die "virsh is missing; install libvirt"
	exists dominfo "lanvoy-$PVE_MACHINE" && die "lanvoy-$PVE_MACHINE is made from the Proxmox disk; run make lab-down first"
	ensure_key
	WORK=$(mktemp -d "$STATE/lab.XXXXXX")
	trap 'rm -rf "$WORK"' EXIT
	ensure_pool
	fetch "$IMAGE" "$IMAGE_URL" sha512sum "$IMAGE_SHA512"
	ensure_network
	build_pve_base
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

	local network
	for network in "$NETWORK" "$DATA_NETWORK"; do
		if exists net-info "$network"; then
			if [[ $(virsh net-info "$network" | awk '/^Active:/ {print $2}') == yes ]]; then
				virsh -q net-destroy "$network" >/dev/null
			fi
			virsh -q net-undefine "$network" >/dev/null
			say "removed the network $network"
		fi
	done
	rm -f "$KNOWN_HOSTS"
}

case ${1:-} in
up) up ;;
pve-base) pve_base ;;
image-up) image_up ;;
image-down) image_down ;;
down) down ;;
*) die "usage: lab.sh up|pve-base|image-up|image-down|down" ;;
esac
