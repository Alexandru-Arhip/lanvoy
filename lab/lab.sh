#!/usr/bin/env bash
# Creates and destroys the lab in libvirt, the same way every time: two Debian
# machines and an Ubuntu one, made from the official cloud images; a Proxmox
# machine, made from a disk built once; four blank ones; and one that runs
# the Lanvoy machine image. sushy-tools, in containers on the lab's computer,
# plays the Redfish interfaces of the blank machines and of lab-1, and
# ipmi_sim lab-metal's IPMI interface. See CONTRIBUTING.md.
#
#   lab.sh up          create the Debian, Ubuntu and Proxmox machines, and wait
#                      until they answer; builds the Proxmox disk if missing;
#                      create the blank machines, powered off, and start the
#                      management interfaces
#   lab.sh interfaces  start the management interfaces again
#   lab.sh pve-base    build the Proxmox disk again, from today's packages
#   lab.sh image-up    create the image's machine from bin/image/lanvoy.qcow2,
#                      without starting it; its test starts it
#   lab.sh image-up installer
#                      create it with an empty disk instead, and
#                      bin/installer/lanvoy-installer.iso as a CD it starts
#                      from until the disk holds Lanvoy
#   lab.sh image-down  destroy the image's machine
#   lab.sh down        destroy every machine and the copies of virtual media
#                      left in the pool; the verified images and the Proxmox
#                      disk stay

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

# lab-metal starts blank: an empty disk, no operating system, powered off.
# BMC_MACHINES each get a management interface: sushy-tools, built from
# lab/sushy and tagged with its commit, at port 80 followed by the last
# number of the machine's address, on the lab network's own address, with one
# account, admin, whose password is kept in BMC_PASSWORD: 16 characters,
# which IPMI keeps whole.
METAL_MACHINE=lab-metal
# MEMBER_MACHINES start blank as lab-metal does, with a card on the data
# network besides, for the cluster Lanvoy forms of them.
MEMBER_MACHINES="lab-m1 lab-m2 lab-m3"
# EXTRA_LETTERS are the letters, after vd, of the empty disks machines may
# have besides their own; extra_disks says which.
EXTRA_LETTERS="b c d e"
BMC_MACHINES="lab-metal lab-1 $MEMBER_MACHINES"
BMC_IMAGE=lanvoy-lab-sushy:30fd6a9
BMC_USER="admin"
BMC_PASSWORD=$STATE/lab_bmc_password
BMC_TIMEOUT=60 # seconds
# IPMI_MACHINE also gets an IPMI interface: ipmi_sim, built from lab/ipmi and
# tagged with a digest of its build files, so a change builds it anew, at UDP
# port 62 followed by the last number of the machine's address, with the same
# account. It reads its sensors from files, which the lab test changes; see
# ipmi_up.
IPMI_MACHINE=lab-metal
IPMI_IMAGE=lanvoy-lab-ipmi:$(cat "$LAB/ipmi/Dockerfile" "$LAB/ipmi/chassis.sh" "$LAB/ipmi/start.sh" | sha256sum | cut -c1-12)

say() { printf 'lab: %s\n' "$*"; }
die() {
	printf 'lab: %s\n' "$*" >&2
	exit 1
}

# hosts prints "host-name MAC address" for each host in network.xml.
hosts() {
	sed -n "s/.*<host mac='\([^']*\)' name='\([^']*\)' ip='\([^']*\)'.*/\2 \1 \3/p" "$LAB/network.xml"
}

# machines prints the hosts lab.sh up creates from a disk image: all but the
# image's and the blank ones.
machines() {
	hosts | grep -v -E "^($IMAGE_MACHINE|$METAL_MACHINE|${MEMBER_MACHINES// /|}) "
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
	command -v docker >/dev/null || die "docker is missing; install it"
	command -v openssl >/dev/null || die "openssl is missing; install it"
	local name mac address
	while read -r name mac address; do
		if exists dominfo "lanvoy-$name"; then
			die "lanvoy-$name exists; run make lab-down first"
		fi
	done < <(hosts | grep -v -E "^$IMAGE_MACHINE ")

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
	create_metal
	while read -r name mac address; do
		wait_ready "$name" "$address"
	done < <(machines)
	without_subscription
	proxmox_network
	interfaces_up

	say "ready; sign in with:"
	while read -r name mac address; do
		say "  ssh -i $KEY -o UserKnownHostsFile=$KNOWN_HOSTS debian@$address   # $name"
	done < <(machines)
	interfaces_said
}

# interfaces_up starts the management interfaces, Redfish's and IPMI's.
interfaces_up() {
	bmc_up
	ipmi_up
}

# interfaces_said says where the management interfaces answer.
interfaces_said() {
	local name
	for name in $BMC_MACHINES; do
		say "  https://$(bmc_address "$name") as $BMC_USER, with the password in $BMC_PASSWORD   # $name's management interface"
	done
	say "  ipmitool -I lanplus -C 3 -H $GATEWAY -p $(ipmi_port "$IPMI_MACHINE") -U $BMC_USER -f $BMC_PASSWORD   # $IPMI_MACHINE's IPMI interface"
}

# create_metal creates the blank machines, lab-metal and the cluster's
# members.
create_metal() {
	local member
	create_blank "$METAL_MACHINE"
	for member in $MEMBER_MACHINES; do
		create_blank "$member"
	done
}

# extra_disks prints the empty disks a machine has besides its own, one per
# line: its letter, after vd, its size and its serial number. lab-m1's take
# the ZFS pool the cluster's test creates and the disk that replaces one of
# them; lab-m3's, the mirror of its system once it is installed anew and the
# disk that replaces one of those; lab-pve's, the pools the browser walk
# creates: one it destroys, and one its backup server keeps backups on.
extra_disks() {
	case $1 in
	lab-m1) printf '%s 2G zfs-%s\n' b b c c d d ;;
	lab-m3) printf '%s %s sys-%s\n' b "$DISK_SIZE" b c "$DISK_SIZE" c ;;
	lab-pve) printf '%s 2G walk-%s\n' b b c c d d e e ;;
	esac
}

# attach_extra_disks creates a machine's extra disks and attaches them to
# its definition.
attach_extra_disks() {
	local domain=lanvoy-$1 letter size serial
	while read -r letter size serial; do
		virsh -q vol-create-as "$POOL" "$domain-$letter.qcow2" "$size" --format qcow2 >/dev/null
		virsh -q attach-disk "$domain" "$POOL_DIR/$domain-$letter.qcow2" "vd$letter" \
			--subdriver qcow2 --targetbus virtio --serial "$serial" --config >/dev/null
	done < <(extra_disks "$1")
}

# create_blank creates a blank machine, with an empty disk, and leaves it
# powered off, as a new server arrives. A member of the cluster gets a card
# on the data network besides, its address after 52:54:00:4c:42 as the
# other machines' data cards take theirs, and its extra disks.
create_blank() {
	local name mac address domain=lanvoy-$1 uuid disk
	read -r name mac address < <(hosts | grep -E "^$1 ")
	uuid=$(cat /proc/sys/kernel/random/uuid)
	virsh -q vol-create-as "$POOL" "$domain.qcow2" "$DISK_SIZE" --format qcow2 >/dev/null
	sed -e "s|{{name}}|$domain|g" -e "s|{{mac}}|$mac|g" -e "s|{{serial}}|$(serial_port "$1")|g" \
		-e "s|{{uuid}}|$uuid|g" -e "s|{{serial_number}}|$(tr '[:lower:]' '[:upper:]' <<<"${uuid//-/}")|g" \
		"$LAB/metal.xml" >"$WORK/$domain.xml"
	virsh -q define "$WORK/$domain.xml" >/dev/null
	if [[ " $MEMBER_MACHINES " == *" $1 "* ]]; then
		virsh -q attach-interface --domain "$domain" --type network --source "$DATA_NETWORK" \
			--model virtio --mac "52:54:00:4c:42:${mac##*:}" --config >/dev/null
	fi
	attach_extra_disks "$1"
	say "created $domain, blank and powered off"
}

# serial_port prints the TCP port, on this computer alone, where a machine's
# serial port listens: 90 followed by the last number of its address.
serial_port() {
	local name mac address
	read -r name mac address < <(hosts | grep -E "^$1 ")
	printf '90%s\n' "${address##*.}"
}

# bmc_address prints where a machine's management interface listens.
bmc_address() {
	local name mac address
	read -r name mac address < <(hosts | grep -E "^$1 ")
	printf '%s:80%s\n' "$GATEWAY" "${address##*.}"
}

# bmc_up starts the management interface of each of BMC_MACHINES: sushy-tools
# in a container, which reaches the one machine it shows through libvirt and
# serves Redfish over HTTPS with a certificate of its own. It runs as the lab's
# user, in libvirt's group, so it needs no more rights than virsh.
bmc_up() {
	if ! docker image inspect "$BMC_IMAGE" >/dev/null 2>&1; then
		say "building $BMC_IMAGE"
		docker build -q -t "$BMC_IMAGE" "$LAB/sushy" >/dev/null
	fi
	if [[ ! -f $BMC_PASSWORD || $(tr -d '\n' <"$BMC_PASSWORD" | wc -c) -ne 16 ]]; then
		(umask 077 && openssl rand -hex 8 >"$BMC_PASSWORD")
		say "created the management interfaces' password, $BMC_PASSWORD"
	fi
	local machine listen dir hash deadline
	for machine in $BMC_MACHINES; do
		bmc_down "$machine"
		listen=$(bmc_address "$machine")
		dir=$STATE/bmc/$machine
		mkdir -p "$dir"
		openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 30 \
			-subj "/CN=$machine management interface" -addext "subjectAltName=IP:$GATEWAY" \
			-keyout "$dir/key.pem" -out "$dir/cert.pem" 2>/dev/null
		hash=$(docker run --rm -i --entrypoint python3 "$BMC_IMAGE" \
			-c 'import bcrypt, sys; print(bcrypt.hashpw(sys.stdin.read().strip().encode(), bcrypt.gensalt()).decode())' <"$BMC_PASSWORD")
		printf '%s:%s\n' "$BMC_USER" "$hash" >"$dir/htpasswd"
		sed -e "s|{{address}}|$GATEWAY|" -e "s|{{port}}|${listen##*:}|" -e "s|{{uuid}}|$(virsh domuuid "lanvoy-$machine")|" \
			"$LAB/sushy/emulator.conf" >"$dir/emulator.conf"
		docker run -d --name "lanvoy-lab-bmc-$machine" --network host \
			--user "$(id -u):$(id -g)" --group-add "$(getent group libvirt | cut -d: -f3)" \
			-v /var/run/libvirt/libvirt-sock:/var/run/libvirt/libvirt-sock \
			-v /var/run/libvirt/libvirt-sock-ro:/var/run/libvirt/libvirt-sock-ro -v "$dir:/bmc" \
			"$BMC_IMAGE" sushy-emulator --config /bmc/emulator.conf >/dev/null
		deadline=$((SECONDS + BMC_TIMEOUT))
		until curl -fsk --max-time 3 -o /dev/null "https://$listen/redfish/v1/"; do
			((SECONDS < deadline)) || die "lanvoy-$machine's management interface did not answer at $listen within $BMC_TIMEOUT seconds; see docker logs lanvoy-lab-bmc-$machine"
			sleep 1
		done
		say "lanvoy-$machine's management interface answers at https://$listen"
	done
}

# bmc_down stops a machine's management interface and removes what it kept.
bmc_down() {
	if docker container inspect "lanvoy-lab-bmc-$1" >/dev/null 2>&1; then
		docker rm -f "lanvoy-lab-bmc-$1" >/dev/null
		say "stopped lanvoy-$1's management interface"
	fi
	rm -rf "$STATE/bmc/$1"
}

# ipmi_port prints where a machine's IPMI interface listens, on GATEWAY.
ipmi_port() {
	local name mac address
	read -r name mac address < <(hosts | grep -E "^$1 ")
	printf '62%s\n' "${address##*.}"
}

# guid prints a UUID's 16 bytes in IPMI's order, least significant first.
guid() {
	local hex=${1//-/} out="" i
	for ((i = 30; i >= 0; i -= 2)); do
		out+=${hex:i:2}
	done
	printf '%s\n' "$out"
}

# fru prints FRU data as ipmi_sim's mc_add_fru_data takes it, in bytes: the
# common header, then a product area with the maker, the product and the
# serial number.
fru() {
	local -a area=(1 0 0) header=(1 0 0 0 1 0 0)
	local field i sum
	for field in "$1" "$2" "" "" "$3" "" ""; do
		area+=($((0xc0 | ${#field})))
		for ((i = 0; i < ${#field}; i++)); do
			area+=("$(printf '%d' "'${field:i:1}")")
		done
	done
	area+=($((0xc1)))
	while (((${#area[@]} + 1) % 8)); do
		area+=(0)
	done
	area[1]=$(((${#area[@]} + 1) / 8))
	sum=0
	for i in "${area[@]}"; do sum=$((sum + i)); done
	area+=($(((256 - sum % 256) % 256)))
	sum=0
	for i in "${header[@]}"; do sum=$((sum + i)); done
	header+=($(((256 - sum % 256) % 256)))
	printf '0x%02x ' "${header[@]}" "${area[@]}"
}

# ipmi_up starts IPMI_MACHINE's IPMI interface: ipmi_sim in a container,
# which reports the machine's UUID and serial number as sushy-tools does, and
# switches its power through libvirt. It runs as the lab's user, in
# libvirt's group. Its sensors read from .dev/ipmi/<machine>/sensors: a
# processor at 45 °C, a fan at 6000 RPM, and a power supply that is present.
ipmi_up() {
	local machine=$IPMI_MACHINE dir uuid serial data port deadline
	if ! docker image inspect "$IPMI_IMAGE" >/dev/null 2>&1; then
		say "building $IPMI_IMAGE"
		docker build -q -t "$IPMI_IMAGE" "$LAB/ipmi" >/dev/null
	fi
	ipmi_down "$machine"
	dir=$STATE/ipmi/$machine
	mkdir -p "$dir/sensors"
	echo 45 >"$dir/sensors/cpu-temp"
	echo 60 >"$dir/sensors/fan1"
	echo 1 >"$dir/sensors/psu1"
	uuid=$(virsh domuuid "lanvoy-$machine")
	serial=$(tr '[:lower:]' '[:upper:]' <<<"${uuid//-/}")
	read -r -a data <<<"$(fru "OpenIPMI" "ipmi_sim" "$serial")"
	port=$(ipmi_port "$machine")
	sed -e "s|{{address}}|$GATEWAY|" -e "s|{{port}}|$port|" -e "s|{{serial}}|$(serial_port "$machine")|" \
		-e "s|{{domain}}|lanvoy-$machine|" -e "s|{{guid}}|$(guid "$uuid")|" \
		-e "s|{{password}}|$(tr -d '\n' <"$BMC_PASSWORD")|" "$LAB/ipmi/lan.conf" >"$dir/lan.conf"
	sed -e "s|{{fru_size}}|${#data[@]}|" -e "s|{{fru}}|${data[*]}|" "$LAB/ipmi/lab.emu" >"$dir/lab.emu"
	cp "$LAB/ipmi/sensors.sdrs" "$dir/sensors.sdrs"
	chmod 600 "$dir/lan.conf"
	docker run -d --name "lanvoy-lab-ipmi-$machine" --network host \
		--user "$(id -u):$(id -g)" --group-add "$(getent group libvirt | cut -d: -f3)" \
		-v /var/run/libvirt/libvirt-sock:/var/run/libvirt/libvirt-sock \
		-v /var/run/libvirt/libvirt-sock-ro:/var/run/libvirt/libvirt-sock-ro -v "$dir:/bmc" \
		"$IPMI_IMAGE" >/dev/null
	deadline=$((SECONDS + BMC_TIMEOUT))
	until docker logs "lanvoy-lab-ipmi-$machine" 2>&1 | grep -q "Opened UDP port $port"; do
		((SECONDS < deadline)) || die "lanvoy-$machine's IPMI interface did not start within $BMC_TIMEOUT seconds; see docker logs lanvoy-lab-ipmi-$machine"
		sleep 1
	done
	say "lanvoy-$machine's IPMI interface answers at $GATEWAY:$port"
}

# ipmi_down stops a machine's IPMI interface and removes what it kept.
ipmi_down() {
	if docker container inspect "lanvoy-lab-ipmi-$1" >/dev/null 2>&1; then
		docker rm -f "lanvoy-lab-ipmi-$1" >/dev/null
		say "stopped lanvoy-$1's IPMI interface"
	fi
	rm -rf "$STATE/ipmi/$1"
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
	if [[ $domain == "lanvoy-$name" ]]; then
		attach_extra_disks "$name"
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
	local mode=${1:-} image=$REPO/bin/image/lanvoy.qcow2 installer=$REPO/bin/installer/lanvoy-installer.iso
	local domain=lanvoy-$IMAGE_MACHINE name mac address cdrom='' boot="<boot dev='hd'/>"
	command -v swtpm >/dev/null || die "swtpm is missing; install swtpm and swtpm-tools"
	exists dominfo "$domain" && die "$domain exists; run lab.sh image-down first"
	read -r name mac address < <(hosts | grep -E "^$IMAGE_MACHINE ")

	WORK=$(mktemp -d "$STATE/lab.XXXXXX")
	trap 'rm -rf "$WORK"' EXIT
	ensure_pool
	ensure_network
	if [[ $mode == installer ]]; then
		# An empty disk, and the installer as a CD the machine starts from
		# while the disk holds nothing to start.
		[[ -f $installer ]] || die "$installer is missing; run make installer"
		virsh -q vol-create-as "$POOL" "$domain.qcow2" "$IMAGE_DISK_SIZE" --format qcow2 >/dev/null
		virsh -q vol-create-as "$POOL" "$domain-installer.iso" "$(stat -c %s "$installer")" --format raw >/dev/null
		virsh -q vol-upload --pool "$POOL" "$domain-installer.iso" "$installer"
		cdrom="<disk type='file' device='cdrom'><driver name='qemu' type='raw'/><source file='$POOL_DIR/$domain-installer.iso'/><target dev='sda' bus='sata'/><readonly/></disk>"
		boot="<boot dev='hd'/><boot dev='cdrom'/>"
		image=$installer
	else
		[[ -f $image ]] || die "$image is missing; run make image"
		virsh -q vol-create-as "$POOL" "$domain.qcow2" "$(stat -c %s "$image")" --format qcow2 >/dev/null
		virsh -q vol-upload --pool "$POOL" "$domain.qcow2" "$image"
		virsh -q vol-resize --pool "$POOL" "$domain.qcow2" "$IMAGE_DISK_SIZE" >/dev/null
	fi
	sed -e "s|{{name}}|$domain|g" -e "s|{{mac}}|$mac|g" -e "s|{{cdrom}}|$cdrom|" -e "s|<boot dev='hd'/>|$boot|" \
		"$LAB/image.xml" >"$WORK/image.xml"
	virsh -q define "$WORK/image.xml" >/dev/null
	say "created $domain at $address from $image; its serial port is 127.0.0.1:4555"
}

# destroy stops a machine and removes it, its firmware variables, its TPM and
# its disks.
destroy() {
	local domain=$1 volume disk volumes
	if exists dominfo "$domain"; then
		if [[ $(virsh domstate "$domain") == running ]]; then
			virsh -q destroy "$domain" >/dev/null
		fi
		virsh -q undefine --nvram --tpm "$domain" >/dev/null
		say "destroyed $domain"
	fi
	volumes=("$domain.qcow2" "$domain-seed.iso" "$domain-installer.iso")
	for disk in $EXTRA_LETTERS; do
		volumes+=("$domain-$disk.qcow2")
	done
	for volume in "${volumes[@]}"; do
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
	if command -v docker >/dev/null; then
		for name in $BMC_MACHINES; do
			bmc_down "$name"
		done
		ipmi_down "$IPMI_MACHINE"
	fi
	while read -r name mac address; do
		destroy "lanvoy-$name"
	done < <(hosts)

	# sushy-tools copies each CD inserted as virtual media into the pool, as
	# the image's name followed by a UUID, and keeps the copy after ejecting
	# it. With every machine gone, none is in use.
	local volume copies=0
	while read -r volume; do
		virsh -q vol-delete --pool "$POOL" "$volume" >/dev/null
		copies=$((copies + 1))
	done < <(virsh -q vol-list --pool "$POOL" 2>/dev/null | awk '{print $1}' |
		grep -E -- '-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.img$' || true)
	if ((copies > 0)); then
		say "removed $copies copies of virtual media from the pool $POOL"
	fi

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
interfaces)
	interfaces_up
	interfaces_said
	;;
pve-base) pve_base ;;
image-up) image_up "${2:-}" ;;
image-down) image_down ;;
down) down ;;
*) die "usage: lab.sh up|interfaces|pve-base|image-up|image-down|down" ;;
esac
