#!/bin/sh
# lab-chassis switches a lab machine's power for ipmi_sim, through libvirt:
# ipmi_sim runs "lab-chassis DOMAIN get power" and expects "power:1" or
# "power:0" back, and "lab-chassis DOMAIN set power 1", "set power 0" or
# "set shutdown 1", which presses the power button.
set -eu
domain=$1
shift
virsh() { command virsh --connect qemu:///system "$@"; }
running() { [ "$(virsh domstate "$domain")" = running ]; }

case "$*" in
"get power")
	if running; then
		echo "power:1"
	else
		echo "power:0"
	fi
	;;
"set power 1") running || virsh start "$domain" >/dev/null ;;
"set power 0") ! running || virsh destroy "$domain" >/dev/null ;;
"set shutdown 1") ! running || virsh shutdown "$domain" >/dev/null ;;
*)
	echo "lab-chassis: $* is not supported" >&2
	exit 1
	;;
esac
