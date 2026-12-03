#!/bin/sh
# Slide MCP server installer for macOS and Linux.
#
#   curl -fsSL https://raw.githubusercontent.com/amcchord/slideMCP/main/install.sh | sh
#
# Downloads the release binary for this machine from GitHub Releases,
# verifies it against the release's checksums.sha256, installs it as
# ~/.local/bin/slide-mcp-server (no sudo), then starts the built-in
# `slide-mcp-server setup` wizard, which asks for your Slide API token and
# registers the server with the MCP apps it finds (Claude Code, Codex,
# Cursor, VS Code, Windsurf). Re-run the same command to upgrade.
#
# Claude Desktop users: install the drag-and-drop bundle instead:
#   https://github.com/amcchord/slideMCP/releases/latest/download/slide-mcp-server.mcpb
#
# Windows: run this in PowerShell instead:
#   irm https://raw.githubusercontent.com/amcchord/slideMCP/main/install.ps1 | iex
#
# Arguments after `sh -s --` are passed to `slide-mcp-server setup`, e.g.
#   curl -fsSL .../install.sh | sh -s -- --tools read-only
#
# Uninstall (runs `slide-mcp-server setup --remove`, then deletes the binary):
#   curl -fsSL .../install.sh | sh -s -- --uninstall
#
# Environment:
#   SLIDE_VERSION=v5.2.0     install this release instead of the latest one
#   SLIDE_INSTALL_DIR=DIR    install directory (default: ~/.local/bin)
#   SLIDE_NO_SETUP=1         install the binary only; skip the setup wizard
#   SLIDE_UNINSTALL=1        same as --uninstall
#   SLIDE_API_KEY=tk_...     handed to the setup wizard; never printed
#   SLIDE_DOWNLOADER=wget    use wget even when curl is available
#   SLIDE_RELEASE_BASE_URL   release mirror; default
#                            https://github.com/amcchord/slideMCP/releases
#   NO_COLOR=1               plain output
#
# The script installs only the binary (its temp dir is deleted), never edits
# shell startup files, never uses sudo and sends no telemetry.
#
# Everything runs from main(), called on the last line, so a truncated
# download cannot execute half a script.

set -eu

BIN_NAME=slide-mcp-server
DEFAULT_RELEASE_BASE_URL=https://github.com/amcchord/slideMCP/releases
PS_ONE_LINER='irm https://raw.githubusercontent.com/amcchord/slideMCP/main/install.ps1 | iex'
TOKEN_HELP='https://console.slide.tech -> My Settings -> API Tokens'

TMP_WORK=
STAGED=

# ----------------------------------------------------------------- output

init_colors() {
	if [ -t 1 ] && [ -z "${NO_COLOR:-}" ] && [ "${TERM:-}" != dumb ]; then
		C_BOLD=$(printf '\033[1m')
		C_RED=$(printf '\033[31m')
		C_GREEN=$(printf '\033[32m')
		C_YELLOW=$(printf '\033[33m')
		C_CYAN=$(printf '\033[36m')
		C_RESET=$(printf '\033[0m')
	else
		C_BOLD='' C_RED='' C_GREEN='' C_YELLOW='' C_CYAN='' C_RESET=''
	fi
}

say() { printf '%s\n' "$*"; }
step() { printf '%s==>%s %s%s%s\n' "$C_CYAN" "$C_RESET" "$C_BOLD" "$*" "$C_RESET"; }
ok() { printf '%s ok%s %s\n' "$C_GREEN" "$C_RESET" "$*"; }
cmd() { printf '    %s%s%s\n' "$C_BOLD" "$*" "$C_RESET"; }
warn() { printf '%swarning:%s %s\n' "$C_YELLOW" "$C_RESET" "$*" >&2; }
die() {
	printf '%serror:%s %s\n' "$C_RED" "$C_RESET" "$*" >&2
	exit 1
}

is_true() {
	case ${1:-} in
	'' | 0 | false | False | FALSE | no | No | NO | off | Off | OFF) return 1 ;;
	*) return 0 ;;
	esac
}

cleanup() {
	if [ -n "$STAGED" ]; then rm -f "$STAGED"; fi
	if [ -n "$TMP_WORK" ]; then rm -rf "$TMP_WORK"; fi
}

# ------------------------------------------------------------ environment

detect_platform() {
	os=$(uname -s 2>/dev/null || printf unknown)
	arch=$(uname -m 2>/dev/null || printf unknown)
	case $os in
	Darwin)
		case $arch in
		x86_64 | arm64) PLATFORM=darwin-universal ;;
		*) die "unsupported Mac architecture: $arch (release builds cover Apple Silicon and Intel Macs)" ;;
		esac
		PLATFORM_LABEL="macOS $arch"
		;;
	Linux)
		case $arch in
		x86_64 | amd64) PLATFORM=linux-amd64 ;;
		aarch64 | arm64) PLATFORM=linux-arm64 ;;
		*) die "unsupported Linux architecture: $arch (release builds exist for x86_64/amd64 and aarch64/arm64)" ;;
		esac
		PLATFORM_LABEL="Linux $arch"
		;;
	MINGW* | MSYS* | CYGWIN* | Windows_NT)
		die "this installer is for macOS and Linux. On Windows, open PowerShell and run:
    $PS_ONE_LINER"
		;;
	*)
		die "unsupported operating system: $os (release builds exist for macOS, Linux and Windows)"
		;;
	esac
	OS_NAME=$os
}

pick_downloader() {
	case ${SLIDE_DOWNLOADER:-} in
	'' | curl | wget) ;;
	*) die "SLIDE_DOWNLOADER must be curl or wget" ;;
	esac
	if [ "${SLIDE_DOWNLOADER:-}" != wget ] && command -v curl >/dev/null 2>&1; then
		DOWNLOADER=curl
	elif [ "${SLIDE_DOWNLOADER:-}" != curl ] && command -v wget >/dev/null 2>&1; then
		DOWNLOADER=wget
	else
		die "curl or wget is required to download slide-mcp-server"
	fi
}

have_sha256_tool() {
	command -v sha256sum >/dev/null 2>&1 ||
		command -v shasum >/dev/null 2>&1 ||
		command -v openssl >/dev/null 2>&1
}

sha256_file() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{ print tolower($1) }'
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | awk '{ print tolower($1) }'
	else
		openssl dgst -sha256 "$1" | awk '{ print tolower($NF) }'
	fi
}

resolve_install_dir() {
	INSTALL_DIR=${SLIDE_INSTALL_DIR:-}
	if [ -z "$INSTALL_DIR" ]; then
		[ -n "${HOME:-}" ] || die "HOME is not set; set SLIDE_INSTALL_DIR to choose an install directory"
		INSTALL_DIR=$HOME/.local/bin
	fi
	# A literal "~" can arrive when SLIDE_INSTALL_DIR was quoted.
	# shellcheck disable=SC2088
	case $INSTALL_DIR in
	"~") INSTALL_DIR=$HOME ;;
	"~/"*) INSTALL_DIR=$HOME/${INSTALL_DIR#"~/"} ;;
	esac
	case $INSTALL_DIR in
	/*) ;;
	*) INSTALL_DIR=$(pwd)/$INSTALL_DIR ;;
	esac
	while :; do
		case $INSTALL_DIR in
		/) break ;;
		*/) INSTALL_DIR=${INSTALL_DIR%/} ;;
		*) break ;;
		esac
	done
	BIN_PATH=$INSTALL_DIR/$BIN_NAME
}

# ------------------------------------------------------------- networking

# curl's exit status alone is not enough: Apple's /usr/bin/curl 8.14.1
# exits 0 on an HTTP 404 when --fail is combined with --retry. Both helpers
# therefore also check the final HTTP status code.

# http_get URL OUTFILE
http_get() {
	rm -f "$2"
	if [ "$DOWNLOADER" = curl ]; then
		if [ "$HTTPS_ONLY" = 1 ]; then
			http_code=$(curl --proto '=https' --tlsv1.2 -fsSL --retry 3 --retry-delay 1 \
				-o "$2" -w '%{http_code}' "$1") || return 1
		else
			http_code=$(curl -fsSL --retry 3 --retry-delay 1 \
				-o "$2" -w '%{http_code}' "$1") || return 1
		fi
		case $http_code in
		2??) ;;
		*) return 1 ;;
		esac
	else
		wget -q -O "$2" "$1" || return 1
	fi
	[ -s "$2" ]
}

# Follows <base>/latest (a redirect to <base>/tag/<tag>) instead of calling
# the GitHub API, so there is no API rate limit to hit.
resolve_latest_tag() {
	latest_url=$BASE_URL/latest
	if [ "$DOWNLOADER" = curl ]; then
		if [ "$HTTPS_ONLY" = 1 ]; then
			head_result=$(curl --proto '=https' --tlsv1.2 -fsSLI --retry 3 --retry-delay 1 \
				-o /dev/null -w '%{http_code} %{url_effective}' "$latest_url") || return 1
		else
			head_result=$(curl -fsSLI --retry 3 --retry-delay 1 \
				-o /dev/null -w '%{http_code} %{url_effective}' "$latest_url") || return 1
		fi
		case $head_result in
		2??' '*) final_url=${head_result#* } ;;
		*) return 1 ;;
		esac
	else
		final_url=$(wget -q -S --spider "$latest_url" 2>&1 |
			sed -n 's/^ *[Ll]ocation: *\([^ ]*\).*$/\1/p' | tail -n 1 | tr -d '\r')
	fi
	case $final_url in
	*/tag/*)
		latest_tag=${final_url##*/tag/}
		latest_tag=${latest_tag%%[/?#]*}
		;;
	*) return 1 ;;
	esac
	printf '%s\n' "$latest_tag"
}

valid_tag() {
	case $1 in
	'' | *[!0-9A-Za-z.-]*) return 1 ;;
	esac
	printf '%s\n' "$1" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$'
}

# ---------------------------------------------------------- setup wizard

has_tty() {
	(exec </dev/tty) 2>/dev/null
}

# version_at_least VERSION MAJOR MINOR: true when VERSION (e.g. 5.2.0,
# v5.2.0-rc1) is MAJOR.MINOR or newer. Unparseable versions count as newer
# so the `setup --help` probe below still decides.
version_at_least() {
	ver_rest=${1#v}
	ver_major=${ver_rest%%.*}
	ver_rest=${ver_rest#*.}
	ver_minor=${ver_rest%%[.-]*}
	case $ver_major$ver_minor in
	'' | *[!0-9]*) return 0 ;;
	esac
	[ "$ver_major" -gt "$2" ] || { [ "$ver_major" -eq "$2" ] && [ "$ver_minor" -ge "$3" ]; }
}

# True when the binary ships the `setup` wizard (v5.2.0+). Releases before
# 5.2.0 are never asked: they treat `setup` as a stray argument and would try
# to start the MCP server. For newer ones `setup --help` must exit 0; the
# token is unset and stdin is /dev/null so the probe cannot block.
supports_setup() {
	probe_version=$("$1" --version </dev/null 2>/dev/null) || return 1
	version_at_least "${probe_version##* }" 5 2 || return 1
	probe_out=$( (
		unset SLIDE_API_KEY
		exec "$1" setup --help
	) </dev/null 2>&1) || return 1
	case $probe_out in
	*[Ss]etup*) return 0 ;;
	esac
	return 1
}

# run_wizard BIN ARGS... - stdin comes from the terminal even under
# `curl | sh`; without a terminal (CI, RMM) it gets /dev/null.
run_wizard() {
	wizard_bin=$1
	shift
	wizard_status=0
	if has_tty; then
		"$wizard_bin" setup "$@" </dev/tty || wizard_status=$?
	else
		"$wizard_bin" setup "$@" </dev/null || wizard_status=$?
	fi
	return "$wizard_status"
}

mcpb_url() {
	if [ "$PINNED" = 1 ]; then
		printf '%s/download/%s/%s.mcpb\n' "$BASE_URL" "$TAG" "$BIN_NAME"
	else
		printf '%s/latest/download/%s.mcpb\n' "$BASE_URL" "$BIN_NAME"
	fi
}

print_manual_steps() {
	say ""
	say "${C_BOLD}Next steps${C_RESET}"
	say "  1. Create a Slide API token: $TOKEN_HELP"
	say "  2. Connect your MCP app (replace <your-token> with that token):"
	say ""
	say "  Claude Desktop - use the drag-and-drop bundle instead of this binary:"
	cmd "$(mcpb_url)"
	say "  Claude Code:"
	cmd "claude mcp add slide --env SLIDE_API_KEY=<your-token> -- $BIN_PATH"
	say "  Codex:"
	cmd "codex mcp add slide --env SLIDE_API_KEY=<your-token> -- $BIN_PATH"
	say "  Cursor, Windsurf and other MCP apps (JSON config):"
	say "    {"
	say "      \"mcpServers\": {"
	say "        \"slide\": {"
	say "          \"command\": \"$BIN_PATH\","
	say "          \"env\": { \"SLIDE_API_KEY\": \"<your-token>\" }"
	say "        }"
	say "      }"
	say "    }"
}

print_wizard_hint() {
	say ""
	say "${C_BOLD}Next step${C_RESET}: connect your Slide account and MCP apps with"
	cmd "$BIN_PATH setup"
	say "Claude Desktop users: install the drag-and-drop bundle instead:"
	cmd "$(mcpb_url)"
}

# ---------------------------------------------------------------- install

path_hint() {
	case ":${PATH:-}:" in
	*":$INSTALL_DIR:"*)
		found_bin=$(command -v "$BIN_NAME" 2>/dev/null || true)
		if [ -n "$found_bin" ] && [ "$found_bin" != "$BIN_PATH" ]; then
			warn "another $BIN_NAME at $found_bin comes first on your PATH"
		fi
		return 0
		;;
	esac
	path_expr=$INSTALL_DIR
	if [ -n "${HOME:-}" ]; then
		case $INSTALL_DIR in
		"$HOME"/*) path_expr="\$HOME/${INSTALL_DIR#"$HOME"/}" ;;
		esac
	fi
	say ""
	say "Note: $INSTALL_DIR is not on your PATH."
	say "MCP apps are registered with the full path, so this is optional. To run"
	say "$BIN_NAME by name, add the directory to your PATH:"
	case $(basename "${SHELL:-sh}") in
	zsh) cmd "echo 'export PATH=\"$path_expr:\$PATH\"' >> ~/.zshrc" ;;
	bash)
		if [ "$OS_NAME" = Darwin ]; then
			cmd "echo 'export PATH=\"$path_expr:\$PATH\"' >> ~/.bash_profile"
		else
			cmd "echo 'export PATH=\"$path_expr:\$PATH\"' >> ~/.bashrc"
		fi
		;;
	fish) cmd "fish_add_path $path_expr" ;;
	*) cmd "echo 'export PATH=\"$path_expr:\$PATH\"' >> ~/.profile" ;;
	esac
	say "then open a new terminal."
}

do_install() {
	detect_platform
	pick_downloader
	have_sha256_tool || die "sha256sum, shasum or openssl is required to verify the download"

	if [ "$(id -u 2>/dev/null || echo 1)" = 0 ] && [ -z "${SLIDE_INSTALL_DIR:-}" ]; then
		warn "running as root: installing for the root user only. Run as your normal user to set up your own MCP apps."
	fi

	PINNED=0
	if [ -n "${SLIDE_VERSION:-}" ]; then
		PINNED=1
		TAG=$SLIDE_VERSION
		case $TAG in
		v*) ;;
		*) TAG=v$TAG ;;
		esac
		valid_tag "$TAG" || die "SLIDE_VERSION=$SLIDE_VERSION is not a release version (expected something like v5.2.0)"
	else
		step "Finding the latest release"
		TAG=$(resolve_latest_tag) ||
			die "could not determine the latest release from $BASE_URL/latest (set SLIDE_VERSION=vX.Y.Z to pin one)"
		valid_tag "$TAG" || die "unexpected latest release tag: $TAG"
	fi

	ASSET=$BIN_NAME-$TAG-$PLATFORM.tar.gz
	TMP_PARENT=${TMPDIR:-/tmp}
	TMP_WORK=$(mktemp -d "${TMP_PARENT%/}/$BIN_NAME.XXXXXX") || die "could not create a temporary directory"

	step "Downloading $BIN_NAME $TAG for $PLATFORM_LABEL"
	http_get "$BASE_URL/download/$TAG/$ASSET" "$TMP_WORK/$ASSET" ||
		die "download failed: $BASE_URL/download/$TAG/$ASSET (does release $TAG exist?)"
	http_get "$BASE_URL/download/$TAG/checksums.sha256" "$TMP_WORK/checksums.sha256" ||
		die "could not download checksums.sha256 for $TAG; refusing to install an unverified binary"

	expected=$(awk -v f="$ASSET" '{ sub(/\r$/, "") } $2 == f || $2 == ("*" f) { print tolower($1); exit }' \
		"$TMP_WORK/checksums.sha256")
	case $expected in
	'' | *[!0-9a-f]*) die "checksums.sha256 for $TAG has no valid entry for $ASSET; refusing to install an unverified binary" ;;
	esac
	[ "${#expected}" -eq 64 ] ||
		die "checksums.sha256 for $TAG has no valid entry for $ASSET; refusing to install an unverified binary"
	actual=$(sha256_file "$TMP_WORK/$ASSET") || die "could not compute the sha256 of $ASSET"
	if [ "$actual" != "$expected" ]; then
		die "checksum mismatch for $ASSET (expected $expected, got $actual); refusing to install"
	fi
	ok "sha256 checksum verified"

	mkdir "$TMP_WORK/extract"
	tar -xzf "$TMP_WORK/$ASSET" -C "$TMP_WORK/extract" || die "could not extract $ASSET"
	extracted=
	extracted_count=0
	for candidate in "$TMP_WORK/extract"/"$BIN_NAME"*; do
		if [ -f "$candidate" ]; then
			extracted=$candidate
			extracted_count=$((extracted_count + 1))
		fi
	done
	[ "$extracted_count" -eq 1 ] || die "$ASSET does not contain exactly one $BIN_NAME binary"

	mkdir -p "$INSTALL_DIR" || die "could not create $INSTALL_DIR"
	previous_version=
	if [ -f "$BIN_PATH" ]; then
		previous_version=$("$BIN_PATH" --version </dev/null 2>/dev/null || true)
		previous_version=${previous_version##* }
	fi

	# Stage next to the destination, then rename over it: the swap is atomic,
	# a running server keeps its old inode, and macOS never sees a signed
	# binary rewritten in place.
	STAGED=$INSTALL_DIR/.$BIN_NAME.new.$$
	cp "$extracted" "$STAGED" || die "could not write to $INSTALL_DIR"
	chmod 755 "$STAGED"
	if [ "$OS_NAME" = Darwin ] && command -v xattr >/dev/null 2>&1; then
		xattr -d com.apple.quarantine "$STAGED" 2>/dev/null || true
	fi
	version_line=$("$STAGED" --version </dev/null 2>&1) ||
		die "the downloaded binary does not run on this machine: $version_line"
	mv -f "$STAGED" "$BIN_PATH" || die "could not replace $BIN_PATH"
	STAGED=

	new_version=${version_line##* }
	if [ -n "$previous_version" ] && [ "$previous_version" != "$new_version" ]; then
		ok "installed $BIN_NAME $new_version (was $previous_version) at $BIN_PATH"
	else
		ok "installed $BIN_NAME $new_version at $BIN_PATH"
	fi

	path_hint

	if is_true "${SLIDE_NO_SETUP:-}"; then
		if supports_setup "$BIN_PATH"; then print_wizard_hint; else print_manual_steps; fi
		return 0
	fi
	if ! supports_setup "$BIN_PATH"; then
		say ""
		say "$BIN_NAME $TAG has no built-in setup wizard; connect it by hand instead."
		print_manual_steps
		return 0
	fi
	if ! has_tty && [ "$#" -eq 0 ]; then
		say ""
		say "No terminal is available for the interactive setup."
		print_wizard_hint
		return 0
	fi

	say ""
	step "Starting $BIN_NAME setup"
	setup_status=0
	run_wizard "$BIN_PATH" "$@" || setup_status=$?
	if [ "$setup_status" -ne 0 ]; then
		warn "setup did not finish (exit $setup_status). $BIN_NAME is installed; re-run setup any time with:"
		cmd "$BIN_PATH setup" >&2
		exit "$setup_status"
	fi
}

# -------------------------------------------------------------- uninstall

print_manual_removal() {
	say "Remove the \"slide\" server from your MCP apps by hand:"
	cmd "claude mcp remove slide"
	cmd "codex mcp remove slide"
	say "  Cursor, Windsurf, VS Code: delete the \"slide\" entry from their MCP config."
	say "  Claude Desktop: remove the "Slide Backup" extension under Settings -> Extensions."
}

do_uninstall() {
	if [ ! -e "$BIN_PATH" ]; then
		say "$BIN_NAME is not installed in $INSTALL_DIR (set SLIDE_INSTALL_DIR if you used another directory)."
		other=$(command -v "$BIN_NAME" 2>/dev/null || true)
		if [ -n "$other" ]; then say "Found another copy at $other."; fi
		return 0
	fi
	if is_true "${SLIDE_NO_SETUP:-}"; then
		say "SLIDE_NO_SETUP is set: MCP app registrations are left in place."
		print_manual_removal
	elif supports_setup "$BIN_PATH"; then
		if ! has_tty && [ "$#" -eq 0 ]; then
			say "No terminal is available to confirm which MCP apps to remove Slide from."
			say "Re-run with --yes (every app found) or --hosts LIST, or first run:"
			cmd "$BIN_PATH setup --remove"
			die "$BIN_PATH was kept so you can retry"
		fi
		step "Removing the slide server from your MCP apps"
		remove_status=0
		run_wizard "$BIN_PATH" --remove "$@" || remove_status=$?
		if [ "$remove_status" -ne 0 ]; then
			die "setup --remove failed (exit $remove_status); $BIN_PATH was kept so you can retry"
		fi
	else
		print_manual_removal
	fi
	rm -f "$BIN_PATH" || die "could not delete $BIN_PATH"
	ok "removed $BIN_PATH"
}

# ------------------------------------------------------------------- main

main() {
	init_colors

	UNINSTALL=0
	if is_true "${SLIDE_UNINSTALL:-}"; then UNINSTALL=1; fi
	# Take --uninstall out of the arguments; the rest go to `setup`.
	remaining=$#
	while [ "$remaining" -gt 0 ]; do
		arg=$1
		shift
		remaining=$((remaining - 1))
		if [ "$arg" = --uninstall ]; then
			UNINSTALL=1
		else
			set -- "$@" "$arg"
		fi
	done

	BASE_URL=${SLIDE_RELEASE_BASE_URL:-$DEFAULT_RELEASE_BASE_URL}
	BASE_URL=${BASE_URL%/}
	case $BASE_URL in
	https://*) HTTPS_ONLY=1 ;;
	http://*) HTTPS_ONLY=0 ;;
	*) die "SLIDE_RELEASE_BASE_URL must be an https:// URL" ;;
	esac
	resolve_install_dir

	if [ "$UNINSTALL" = 1 ]; then
		do_uninstall "$@"
	else
		do_install "$@"
	fi
}

trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

main "$@"
