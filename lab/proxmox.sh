#!/usr/bin/env bash
# Installs Proxmox VE and Proxmox Backup Server on a Debian 13 lab machine, as
# Proxmox's guide for installing Proxmox VE on Debian 13 describes. lab.sh
# runs it as root over SSH, in two stages around the reboot into Proxmox's
# kernel, to make the disk lab-pve is made from. See CONTRIBUTING.md.
#
#   proxmox.sh kernel ADDRESS  the host name's address, Proxmox's repositories
#                              and its kernel
#   proxmox.sh packages        Proxmox VE and Proxmox Backup Server, without
#                              Debian's kernels; prints the versions installed
#                              and readies the disk for its copies

set -euo pipefail
export DEBIAN_FRONTEND=noninteractive

# Proxmox's key for Debian 13, checked against the checksum its guide
# publishes. The no-subscription repositories are the ones open without a
# subscription; Lanvoy accepts them as it does the enterprise ones.
KEY_URL=https://enterprise.proxmox.com/debian/proxmox-archive-keyring-trixie.gpg
KEY_SHA256=136673be77aba35dcce385b28737689ad64fd785a797e57897589aed08db6e45
KEYRING=/usr/share/keyrings/proxmox-archive-keyring.gpg

apt_get() {
	apt-get -q -y -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold "$@"
}

kernel() {
	local address=$1 name
	name=$(hostname)
	# Proxmox needs the host name to resolve to the machine's own address;
	# cloud-init would point it back at 127.0.1.1 at every boot.
	printf 'manage_etc_hosts: false\n' >/etc/cloud/cloud.cfg.d/99-lanvoy-lab.cfg
	sed -i "/[[:space:]]${name}\$/d; /[[:space:]]${name}[[:space:]]/d" /etc/hosts
	printf '%s %s.lab %s\n' "$address" "$name" "$name" >>/etc/hosts

	curl -fsSL -o "$KEYRING" "$KEY_URL"
	echo "$KEY_SHA256  $KEYRING" | sha256sum --check --quiet
	local product
	for product in pve pbs; do
		cat >"/etc/apt/sources.list.d/$product-no-subscription.sources" <<SOURCES
Types: deb
URIs: http://download.proxmox.com/debian/$product
Suites: trixie
Components: $product-no-subscription
Signed-By: $KEYRING
SOURCES
	done
	# Proxmox's own GRUB replaces Debian's. The cloud image boots by BIOS as
	# well as UEFI, and the disk it names for BIOS was its build's.
	echo "grub-pc grub-pc/install_devices multiselect /dev/vda" | debconf-set-selections
	apt_get update
	apt_get full-upgrade
	apt_get install proxmox-default-kernel
}

packages() {
	echo "postfix postfix/main_mailer_type select Local only" | debconf-set-selections
	echo "postfix postfix/mailname string $(hostname).lab" | debconf-set-selections
	apt_get install proxmox-ve postfix open-iscsi chrony proxmox-backup-server

	# Proxmox's kernel replaces Debian's, the cloud image's among them.
	local debian_kernels
	debian_kernels=$(dpkg-query -W -f='${db:Status-Abbrev} ${Package}\n' 'linux-image-*' | awk '$1 == "ii" {print $2}')
	if [[ -n $debian_kernels ]]; then
		# shellcheck disable=SC2086 # One package a word.
		apt_get remove $debian_kernels
	fi
	apt_get remove os-prober
	update-grub
	apt_get clean

	dpkg-query -W -f='${Package} ${Version}\n' proxmox-ve proxmox-backup-server pve-manager

	# Each machine made from this disk is a new machine: cloud-init runs
	# again, with new host keys and a new machine ID.
	cloud-init clean --logs --machine-id
}

case ${1:-} in
kernel) kernel "${2:?the address of the machine}" ;;
packages) packages ;;
*)
	echo "usage: proxmox.sh kernel ADDRESS|packages" >&2
	exit 2
	;;
esac
