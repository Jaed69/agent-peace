#!/usr/bin/env bash
# Puts Docker containers in a slice with a memory ceiling.
#
#   sudo bash docker/instalar-docker.sh            install
#   sudo bash docker/instalar-docker.sh --quitar   undo
#
# The percentages are of the machine's RAM, so they follow a RAM upgrade. There
# is no MemoryMax: containers are slowed down, never killed.
set -euo pipefail

PREFIX=${AFORO_PREFIX:-} # for tests only; empty means the real system
CONFIG=$PREFIX/etc/docker/daemon.json
SLICE=$PREFIX/etc/systemd/system/aforo-docker.slice

fail() { echo "aforo: $*" >&2; exit 1; }

action=poner
case "${1:-}" in
"") ;;
--quitar) action=quitar ;;
*) fail "uso: instalar-docker.sh [--quitar]" ;;
esac
[ -n "$PREFIX" ] || [ "$(id -u)" = 0 ] || fail "ejecútalo con sudo"

# The aforo binary edits the JSON: built here, on the PATH, or installed by the user.
find_aforo() {
	local here user_home="" candidate
	here=$(cd "$(dirname "$0")/.." && pwd)
	[ -z "${SUDO_USER:-}" ] || user_home=$(getent passwd "$SUDO_USER" | cut -d: -f6)
	for candidate in "${AFORO_BIN:-}" "$here/aforo" "$(command -v aforo || true)" "$user_home/.local/bin/aforo"; do
		if [ -n "$candidate" ] && [ -f "$candidate" ] && [ -x "$candidate" ]; then
			echo "$candidate"
			return
		fi
	done
	fail "no encuentro aforo; instálalo primero (aforo instalar)"
}
AFORO=$(find_aforo)

# Docker reads daemon.json when it starts: is the file newer than the running daemon?
restart_pending() {
	local started
	[ -f "$CONFIG" ] || return 1
	started=$(systemctl show --timestamp=unix --property=ActiveEnterTimestamp --value docker 2>/dev/null) || return 1
	started=${started#@}
	[[ $started =~ ^[0-9]+$ ]] && [ "$(stat -c %Y "$CONFIG")" -gt "$started" ]
}

if [ "$action" = poner ]; then
	read -r driver version < <(docker info --format '{{.CgroupDriver}} {{.CgroupVersion}}') ||
		fail "no puedo preguntarle a Docker; ¿está corriendo?"
	[ "$driver" = systemd ] || fail "Docker usa el controlador de cgroups '$driver' y hace falta 'systemd'"
	[ "$version" = 2 ] || fail "hace falta cgroup v2 (este es cgroup v$version)"
fi

new=$(mktemp)
trap 'rm -f "$new"' EXIT
if [ -f "$CONFIG" ]; then
	"$AFORO" docker-json "$action" <"$CONFIG" >"$new" || exit 1
else
	"$AFORO" docker-json "$action" </dev/null >"$new" || exit 1
fi

changed=no
if ! { [ -f "$CONFIG" ] && cmp -s "$CONFIG" "$new"; } && { [ -f "$CONFIG" ] || [ "$action" = poner ]; }; then
	changed=yes
	# Removing only takes our own key out, so it does not depend on the validator.
	[ "$action" = quitar ] || dockerd --validate --config-file "$new" >/dev/null ||
		fail "dockerd no acepta la configuración nueva; no cambié nada"
	mkdir -p "$(dirname "$CONFIG")"
	if [ -f "$CONFIG" ]; then
		cp -p "$CONFIG" "$CONFIG.bak-aforo-$(date +%Y%m%d-%H%M%S)"
		cp -p "$CONFIG" "$CONFIG.aforo-new" # keeps owner and mode
		cat "$new" >"$CONFIG.aforo-new"
		mv "$CONFIG.aforo-new" "$CONFIG"
	else
		install -m 644 "$new" "$CONFIG"
	fi
fi

if [ "$action" = poner ]; then
	mkdir -p "$(dirname "$SLICE")"
	cat >"$SLICE" <<EOF
[Unit]
Description=Contenedores Docker (límite de aforo)

[Slice]
MemoryHigh=35%
CPUWeight=60
EOF
	chmod 644 "$SLICE"
else
	rm -f "$SLICE"
fi
systemctl daemon-reload
echo "Listo."

restart_failed() {
	local file backup=""
	for file in "$CONFIG".bak-aforo-*; do # the names sort by date
		[ ! -f "$file" ] || backup=$file
	done
	echo "aforo: Docker no se pudo reiniciar; mira: journalctl -u docker" >&2
	[ -z "$backup" ] || echo "La última copia de la configuración anterior es: $backup" >&2
	[ "$action" = quitar ] || echo "Para deshacer: sudo bash $0 --quitar" >&2
	exit 1
}

if [ "$changed" = yes ] || restart_pending; then
	[ "$changed" = yes ] || echo "Hay un reinicio de Docker pendiente: la configuración es más nueva que el Docker que está corriendo."
	echo "Para que Docker lo use hay que reiniciarlo: los contenedores encendidos se detienen."
	echo "¿Reiniciar Docker ahora? [s/N]"
	answer=n
	read -r answer || true
	case "$answer" in
	[sS]*) systemctl restart docker || restart_failed ;;
	*) echo "No lo reinicié. Cuando puedas: sudo systemctl restart docker" ;;
	esac
fi
