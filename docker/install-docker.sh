#!/usr/bin/env bash
# Puts Docker containers in a slice with a memory ceiling.
#
#   sudo bash docker/install-docker.sh            install
#   sudo bash docker/install-docker.sh --remove   undo
#
# The percentages are of the machine's RAM, so they follow a RAM upgrade. There
# is no MemoryMax: containers are slowed down, never killed. The slice name has
# no dashes on purpose: systemd would nest it, and its CPU weight would not count.
set -euo pipefail

PREFIX=${AGENT_PEACE_PREFIX:-} # for tests only; empty means the real system
CONFIG=$PREFIX/etc/docker/daemon.json
SLICE=$PREFIX/etc/systemd/system/agent_peace_docker.slice

fail() { echo "agent-peace: $*" >&2; exit 1; }

action=add
case "${1:-}" in
"") ;;
--remove) action=remove ;;
*) fail "usage: install-docker.sh [--remove]" ;;
esac
[ -n "$PREFIX" ] || [ "$(id -u)" = 0 ] || fail "run it with sudo"

# The agent-peace program edits the JSON: built here, on the PATH, or installed by the user.
find_program() {
	local here user_home="" candidate
	here=$(cd "$(dirname "$0")/.." && pwd)
	[ -z "${SUDO_USER:-}" ] || user_home=$(getent passwd "$SUDO_USER" | cut -d: -f6)
	for candidate in "${AGENT_PEACE_BIN:-}" "$here/agent-peace" "$(command -v agent-peace || true)" "$user_home/.local/bin/agent-peace"; do
		if [ -n "$candidate" ] && [ -f "$candidate" ] && [ -x "$candidate" ]; then
			echo "$candidate"
			return
		fi
	done
	fail "agent-peace not found; install it first (agent-peace install)"
}
PROGRAM=$(find_program)

# Docker reads daemon.json when it starts: is the file newer than the running daemon?
restart_pending() {
	local started
	[ -f "$CONFIG" ] || return 1
	started=$(systemctl show --timestamp=unix --property=ActiveEnterTimestamp --value docker 2>/dev/null) || return 1
	started=${started#@}
	[[ $started =~ ^[0-9]+$ ]] && [ "$(stat -c %Y "$CONFIG")" -gt "$started" ]
}

if [ "$action" = add ]; then
	read -r driver version < <(docker info --format '{{.CgroupDriver}} {{.CgroupVersion}}') ||
		fail "cannot ask Docker; is it running?"
	[ "$driver" = systemd ] || fail "Docker uses the '$driver' cgroup driver and 'systemd' is needed"
	[ "$version" = 2 ] || fail "cgroup v2 is needed (this is cgroup v$version)"
fi

new=$(mktemp)
trap 'rm -f "$new"' EXIT
if [ -f "$CONFIG" ]; then
	"$PROGRAM" docker-json "$action" <"$CONFIG" >"$new" || exit 1
else
	"$PROGRAM" docker-json "$action" </dev/null >"$new" || exit 1
fi

changed=no
if ! { [ -f "$CONFIG" ] && cmp -s "$CONFIG" "$new"; } && { [ -f "$CONFIG" ] || [ "$action" = add ]; }; then
	changed=yes
	# Removing only takes our own key out, so it does not depend on the validator.
	[ "$action" = remove ] || dockerd --validate --config-file "$new" >/dev/null ||
		fail "dockerd does not accept the new settings; nothing was changed"
	mkdir -p "$(dirname "$CONFIG")"
	if [ -f "$CONFIG" ]; then
		cp -p "$CONFIG" "$CONFIG.bak-agent-peace-$(date +%Y%m%d-%H%M%S)"
		cp -p "$CONFIG" "$CONFIG.agent-peace-new" # keeps owner and mode
		cat "$new" >"$CONFIG.agent-peace-new"
		mv "$CONFIG.agent-peace-new" "$CONFIG"
	else
		install -m 644 "$new" "$CONFIG"
	fi
fi

if [ "$action" = add ]; then
	mkdir -p "$(dirname "$SLICE")"
	cat >"$SLICE" <<EOF
[Unit]
Description=Docker containers (limited by agent-peace)

[Slice]
MemoryHigh=35%
CPUWeight=60
EOF
	chmod 644 "$SLICE"
else
	rm -f "$SLICE"
fi
rm -f "$PREFIX/etc/systemd/system/aforo-docker.slice" # the first name of the tool
systemctl daemon-reload
echo "Done."

restart_failed() {
	local file backup=""
	for file in "$CONFIG".bak-agent-peace-*; do # the names sort by date
		[ ! -f "$file" ] || backup=$file
	done
	echo "agent-peace: Docker could not be restarted; see: journalctl -u docker" >&2
	[ -z "$backup" ] || echo "The last copy of the previous settings is: $backup" >&2
	[ "$action" = remove ] || echo "To undo: sudo bash $0 --remove" >&2
	exit 1
}

if [ "$changed" = yes ] || restart_pending; then
	[ "$changed" = yes ] || echo "A Docker restart is pending: the settings are newer than the running Docker."
	echo "Docker uses it after a restart, which stops the running containers."
	echo "Restart Docker now? [y/N]"
	answer=n
	read -r answer || true
	case "$answer" in
	[yY]*) systemctl restart docker || restart_failed ;;
	*) echo "Not restarted. When you can: sudo systemctl restart docker" ;;
	esac
fi
