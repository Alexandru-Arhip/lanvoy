# shellcheck shell=sh
# netconf.sh changes a machine's network as design/features/network.md
# describes. Lanvoy runs it as root, the script on its input:
#
#   sudo -n sh -s -- MODE ARGUMENTS
#
# Lanvoy keeps the interfaces it sets up in interfaces.json, and the DNS
# servers it sets in resolvers.json; it writes them with netplan or
# ifupdown2, and applies new settings under a timer that restores the
# previous ones unless Lanvoy confirms them in time. Each argument shown in
# capitals after the mode is base64, or "-" for none.
#
#   state [CARD...]   the tool, Lanvoy's interfaces and DNS servers, whether a
#                     change waits for its timer, the bridges' ports, the
#                     guests on them, and how netplan sets up each CARD
#   apply SECONDS TOOL CONFIG JSON CREATED REMOVED TAKEN GIVEN RESOLVERS
#                     check and write the new settings, arm the timer, and
#                     apply them in the background: CONFIG is netplan's file
#                     of Lanvoy's, or ifupdown2's whole file; CREATED and
#                     REMOVED name the interfaces the change adds and takes
#                     away, TAKEN and GIVEN the cards it takes and gives back
#   confirm           keep the new settings
#   restore           restore the previous settings now
#   resolvconf SERVERS RESOLVERS
#                     write the nameserver lines of /etc/resolv.conf, as
#                     Proxmox's own screen does, keeping the machine's own
#                     the first time; none gives those back

set -u
dir=/var/lib/lanvoy/network
previous=$dir/previous
netplan_file=/etc/netplan/90-lanvoy.yaml
interfaces=/etc/network/interfaces
unit=lanvoy-network-restore

detect() {
	if systemctl is-active --quiet NetworkManager 2>/dev/null; then
		echo NetworkManager
	elif ls /etc/netplan/*.yaml >/dev/null 2>&1; then
		echo netplan
	elif [ -f "$interfaces" ] && [ "$(dpkg-query -W -f '${db:Status-Abbrev}' ifupdown2 2>/dev/null)" = "ii " ]; then
		echo ifupdown2
	elif [ -f "$interfaces" ]; then
		echo ifupdown
	else
		echo none
	fi
}

decode() {
	[ "$1" = - ] || printf '%s' "$1" | base64 -d
}

mode=${1:-}
[ $# -gt 0 ] && shift
case $mode in
state)
	tool=$(detect)
	printf 'tool=%s\n' "$tool"
	[ -d "$previous" ] && echo pending=yes
	[ -f "$dir/reverted" ] && printf 'reverted=%s\n' "$(cat "$dir/reverted")"
	[ -f "$dir/interfaces.json" ] && printf 'lanvoy=%s\n' "$(base64 -w0 "$dir/interfaces.json")"
	[ -f "$dir/resolvers.json" ] && printf 'resolvers=%s\n' "$(base64 -w0 "$dir/resolvers.json")"
	[ "$tool" = ifupdown2 ] && printf 'file=%s\n' "$(base64 -w0 "$interfaces")"
	if [ "$tool" = netplan ]; then
		for card in "$@"; do
			printf 'card=%s|%s|%s|%s|%s\n' "$card" \
				"$(netplan get "ethernets.$card.dhcp4" 2>/dev/null)" \
				"$(netplan get "ethernets.$card.dhcp6" 2>/dev/null)" \
				"$(netplan get "ethernets.$card.addresses" 2>/dev/null | tr -d '\n')" \
				"$(netplan get "ethernets.$card.nameservers.addresses" 2>/dev/null | tr -d '\n')"
		done
	fi
	for bridge in /sys/class/net/*/brif; do
		[ -d "$bridge" ] || continue
		name=${bridge%/brif}
		name=${name##*/}
		for port in "$bridge"/*; do
			[ -e "$port" ] && printf 'port=%s|%s\n' "$name" "${port##*/}"
		done
	done
	# Proxmox's guests, running or not, by the bridges their settings name.
	for conf in /etc/pve/qemu-server/*.conf /etc/pve/lxc/*.conf; do
		[ -f "$conf" ] || continue
		guest=${conf##*/}
		grep -o -E 'bridge=[^,[:space:]]+' "$conf" | cut -d= -f2 | sort -u | while IFS= read -r bridge; do
			printf 'guest=%s|%s\n' "${guest%.conf}" "$bridge"
		done
	done
	echo state_read=yes
	;;
apply)
	seconds=$1 tool=$2
	config=$(decode "$3")
	json=$(decode "$4")
	created=$(decode "$5")
	removed=$(decode "$6")
	taken=$(decode "$7")
	given=$(decode "$8")
	resolvers=$(decode "$9")
	if [ -d "$previous" ]; then
		echo "an earlier network change waits for its timer" >&2
		exit 3
	fi
	set -e
	mkdir -p "$dir"
	rm -rf "$previous.new"
	mkdir "$previous.new"
	printf '%s\n' "$tool" >"$previous.new/tool"
	case $tool in
	netplan) [ ! -f "$netplan_file" ] || cp -p "$netplan_file" "$previous.new/90-lanvoy.yaml" ;;
	ifupdown2) cp -p "$interfaces" "$previous.new/interfaces" ;;
	*)
		echo "Lanvoy writes no network settings with $tool" >&2
		exit 4
		;;
	esac
	[ ! -f "$dir/interfaces.json" ] || cp -p "$dir/interfaces.json" "$previous.new/interfaces.json"
	[ ! -f "$dir/resolvers.json" ] || cp -p "$dir/resolvers.json" "$previous.new/resolvers.json"
	printf '%s\n' "$created" >"$previous.new/created"
	printf '%s\n' "$taken" >"$previous.new/taken"

	# The new settings, checked by the tool before anything changes.
	case $tool in
	netplan)
		if [ -n "$config" ]; then
			printf '%s\n' "$config" >"$netplan_file.new"
			chmod 600 "$netplan_file.new"
			mv "$netplan_file.new" "$netplan_file"
		else
			rm -f "$netplan_file"
		fi
		if ! out=$(netplan generate 2>&1); then
			if [ -f "$previous.new/90-lanvoy.yaml" ]; then cp -p "$previous.new/90-lanvoy.yaml" "$netplan_file"; else rm -f "$netplan_file"; fi
			netplan generate >/dev/null 2>&1 || true
			rm -rf "$previous.new"
			printf 'netplan refuses the new settings: %s\n' "$out" >&2
			exit 5
		fi
		;;
	ifupdown2)
		printf '%s\n' "$config" >"$interfaces.new"
		chmod 644 "$interfaces.new"
		# ifupdown2's check warns of what Proxmox itself writes, such as
		# bridge-fd 0, and exits 0 even on errors: only its errors count.
		out=$(ifup -a -s -i "$interfaces.new" 2>&1 | grep -i 'error' || true)
		if [ -n "$out" ]; then
			rm -f "$interfaces.new"
			rm -rf "$previous.new"
			printf 'ifupdown2 refuses the new settings: %s\n' "$out" >&2
			exit 5
		fi
		mv "$interfaces.new" "$interfaces"
		;;
	esac
	if [ -n "$json" ]; then
		printf '%s\n' "$json" >"$dir/interfaces.json.new"
		mv "$dir/interfaces.json.new" "$dir/interfaces.json"
	else
		rm -f "$dir/interfaces.json"
	fi
	if [ -n "$resolvers" ]; then
		printf '%s\n' "$resolvers" >"$dir/resolvers.json.new"
		mv "$dir/resolvers.json.new" "$dir/resolvers.json"
	else
		rm -f "$dir/resolvers.json"
	fi
	mv "$previous.new" "$previous"
	rm -f "$dir/reverted"

	# The timer restores the previous settings unless Lanvoy confirms the
	# new ones; enabled, it also does so 2 minutes after a restart.
	cat >"$dir/restore.sh" <<'RESTORE'
dir=/var/lib/lanvoy/network
previous=$dir/previous
[ -d "$previous" ] || exit 0
tool=$(cat "$previous/tool")
for name in $(cat "$previous/created"); do ip link delete "$name" 2>/dev/null || true; done
for card in $(cat "$previous/taken"); do
	ip link set "$card" nomaster 2>/dev/null || true
	ip addr flush dev "$card" 2>/dev/null || true
	ip link set "$card" down 2>/dev/null || true
done
case $tool in
netplan) if [ -f "$previous/90-lanvoy.yaml" ]; then cp -p "$previous/90-lanvoy.yaml" /etc/netplan/90-lanvoy.yaml; else rm -f /etc/netplan/90-lanvoy.yaml; fi ;;
ifupdown2) cp -p "$previous/interfaces" /etc/network/interfaces ;;
esac
if [ -f "$previous/interfaces.json" ]; then cp -p "$previous/interfaces.json" "$dir/interfaces.json"; else rm -f "$dir/interfaces.json"; fi
if [ -f "$previous/resolvers.json" ]; then cp -p "$previous/resolvers.json" "$dir/resolvers.json"; else rm -f "$dir/resolvers.json"; fi
case $tool in
netplan) netplan apply ;;
ifupdown2) ifreload -a ;;
esac
date +%s >"$dir/reverted"
rm -rf "$previous"
systemctl disable --now lanvoy-network-restore.timer 2>/dev/null || true
RESTORE
	cat >"/etc/systemd/system/$unit.service" <<SERVICE
[Unit]
Description=Restore the network settings Lanvoy changed and did not confirm
ConditionPathExists=$previous

[Service]
Type=oneshot
ExecStart=/bin/sh $dir/restore.sh
SERVICE
	cat >"/etc/systemd/system/$unit.timer" <<TIMER
[Unit]
Description=Restore unconfirmed network settings of Lanvoy's after $seconds seconds

[Timer]
OnActiveSec=$seconds
AccuracySec=1s

[Install]
WantedBy=timers.target
TIMER
	systemctl daemon-reload
	systemctl enable --quiet --now "$unit.timer"

	# Applied in the background, since the new settings may cut this session
	# off.
	printf '%s\n' "$tool" >"$dir/tool"
	printf '%s\n' "$removed" >"$dir/removed"
	printf '%s\n' "$taken" >"$dir/taken"
	printf '%s\n' "$given" >"$dir/given"
	cat >"$dir/apply.sh" <<'APPLY'
dir=/var/lib/lanvoy/network
for name in $(cat "$dir/removed"); do ip link delete "$name" 2>/dev/null || true; done
for card in $(cat "$dir/given"); do
	ip link set "$card" nomaster 2>/dev/null || true
	ip link set "$card" down 2>/dev/null || true
done
for card in $(cat "$dir/taken"); do ip addr flush dev "$card" 2>/dev/null || true; done
case $(cat "$dir/tool") in
netplan) netplan apply ;;
ifupdown2) ifreload -a ;;
esac
APPLY
	systemd-run --quiet --collect --unit="lanvoy-network-apply-$(date +%s%N)" /bin/sh "$dir/apply.sh"
	echo applied=yes
	;;
confirm)
	systemctl disable --quiet --now "$unit.timer" 2>/dev/null || true
	rm -rf "$previous"
	rm -f "$dir/removed" "$dir/taken" "$dir/given"
	echo confirmed=yes
	;;
restore)
	systemctl disable --quiet --now "$unit.timer" 2>/dev/null || true
	if [ -d "$previous" ]; then
		sh "$dir/restore.sh"
	fi
	echo restored=yes
	;;
resolvconf)
	servers=$(decode "$1")
	resolvers=$(decode "$2")
	resolv=/etc/resolv.conf
	before=$dir/resolv.conf.before
	if [ -L "$resolv" ]; then
		echo "/etc/resolv.conf is a link, which another tool keeps" >&2
		exit 4
	fi
	set -e
	mkdir -p "$dir"
	if [ -n "$servers" ]; then
		[ -f "$before" ] || grep '^nameserver' "$resolv" >"$before" || true
		lines=$(for server in $servers; do printf 'nameserver %s\n' "$server"; done)
	elif [ -f "$before" ]; then
		lines=$(cat "$before")
	else
		echo resolvconf=yes
		exit 0
	fi
	{
		grep -v '^nameserver' "$resolv" || true
		printf '%s\n' "$lines"
	} >"$resolv.lanvoy"
	chmod 644 "$resolv.lanvoy"
	mv "$resolv.lanvoy" "$resolv"
	if [ -n "$servers" ]; then
		printf '%s\n' "$resolvers" >"$dir/resolvers.json"
	else
		rm -f "$dir/resolvers.json" "$before"
	fi
	echo resolvconf=yes
	;;
*)
	echo "netconf.sh: no such mode: $mode" >&2
	exit 2
	;;
esac
