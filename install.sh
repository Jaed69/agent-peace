#!/bin/sh
# Installs agent-peace for your user, without root:
#   curl -fsSL https://raw.githubusercontent.com/Jaed69/agent-peace/main/install.sh | sh
# It downloads the program of the latest release, checks it against the release's
# checksums and runs its own `install`. Options go to `install`:
#   curl -fsSL ... | sh -s -- --dry-run
# AGENT_PEACE_VERSION=v0.5.0 chooses a release.
set -eu

fail() {
	echo "agent-peace: $1" >&2
	exit 1
}

fetch() { # url file
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --retry 2 --connect-timeout 20 --speed-limit 1000 --speed-time 30 -o "$2" "$1"
	elif command -v wget >/dev/null 2>&1; then
		wget -q -T 30 -O "$2" "$1"
	else
		fail "curl or wget is needed"
	fi
}

# In a function, so that half a download runs nothing.
main() {
	[ "$(uname -s)" = Linux ] || fail "it works only on Linux"
	case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) fail "there is no program for $(uname -m); with Go: go install github.com/Jaed69/agent-peace@latest" ;;
	esac
	command -v sha256sum >/dev/null 2>&1 || fail "sha256sum is needed to check the download"

	releases=https://github.com/Jaed69/agent-peace/releases
	if [ -n "${AGENT_PEACE_VERSION:-}" ]; then
		from=$releases/download/$AGENT_PEACE_VERSION
	else
		from=$releases/latest/download
	fi
	from=${AGENT_PEACE_FROM:-$from} # for tests
	name=agent-peace-linux-$arch

	folder=$(mktemp -d)
	trap 'rm -f "$folder/$name" "$folder/checksums.txt"; rmdir "$folder"' EXIT
	trap 'exit 1' HUP INT TERM
	echo "Downloading $from/$name"
	fetch "$from/$name" "$folder/$name" || fail "the download failed; nothing was installed"
	fetch "$from/checksums.txt" "$folder/checksums.txt" || fail "the checksums could not be downloaded; nothing was installed"
	(cd "$folder" && grep " $name\$" checksums.txt | sha256sum -c - >/dev/null 2>&1) ||
		fail "the download does not match its checksum; nothing was installed"
	chmod 755 "$folder/$name"
	"$folder/$name" --version >/dev/null 2>&1 ||
		fail "programs cannot run from $folder; try again with another folder: TMPDIR=\$HOME sh"
	"$folder/$name" install "$@"
}

main "$@"
