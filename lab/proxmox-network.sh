#!/bin/sh
# Gives lab-pve the network Proxmox's installer leaves: its card in the bridge
# vmbr0, which holds its address, all set up by ifupdown2 in
# /etc/network/interfaces, and a fixed resolver. cloud-init's netplan,
# systemd-networkd and systemd-resolved step aside, and the machine starts
# again on it. lab.sh runs it on lab-pve as root over SSH. See
# CONTRIBUTING.md.
#
#   proxmox-network.sh ADDRESS GATEWAY

set -eu
address=$1
gateway=$2

printf 'network: {config: disabled}\n' >/etc/cloud/cloud.cfg.d/99-disable-network-config.cfg
mkdir -p /etc/network/interfaces.d
cat >/etc/network/interfaces <<INTERFACES
auto lo
iface lo inet loopback

iface enp1s0 inet manual

auto vmbr0
iface vmbr0 inet static
	address $address/24
	gateway $gateway
	bridge-ports enp1s0
	bridge-stp off
	bridge-fd 0

source /etc/network/interfaces.d/*
INTERFACES
rm -f /etc/netplan/*.yaml /etc/network/interfaces.d/50-cloud-init
systemctl disable --quiet systemd-networkd.service systemd-networkd.socket systemd-networkd-wait-online.service systemd-resolved.service
rm -f /etc/resolv.conf
printf 'search lab\nnameserver %s\n' "$gateway" >/etc/resolv.conf
# The SSH session ends before the machine starts again.
systemd-run --quiet --on-active=2 systemctl reboot
