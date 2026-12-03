#!/usr/bin/env bash
# Offline tests for install.sh.
#
# Builds fake releases (stub executables that answer --version and
# `setup`), serves them on 127.0.0.1 with scripts/fake-release-server.py laid
# out like GitHub Releases, and runs install.sh against them with a temp
# HOME, TMPDIR and SLIDE_INSTALL_DIR and an otherwise empty environment. It
# never touches the real HOME, PATH or any MCP app config.
#
# When Go is available it also builds the real slide-mcp-server from this
# checkout and drives its `setup` wizard, but only in ways that need no token
# and change nothing (--dry-run, --hosts claude-desktop, --remove), with no
# app CLIs on PATH.
#
# Usage: scripts/test-install.sh
#   TEST_SHELLS="sh dash"   shells to run install.sh with (default: sh, plus
#                           dash when installed and different from sh)
#   SKIP_REAL_BINARY=1      skip the real-binary cases

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
INSTALLER="$ROOT_DIR/install.sh"
SERVER="$ROOT_DIR/scripts/fake-release-server.py"

TMP_ROOT="${TMPDIR:-/tmp}"
WORK="$(mktemp -d "${TMP_ROOT%/}/slide-install-test.XXXXXX")"
SERVER_PID=""
cleanup() {
    if [ -n "$SERVER_PID" ]; then kill "$SERVER_PID" 2>/dev/null || true; fi
    rm -rf "$WORK"
}
trap cleanup EXIT

PASS=0
FAIL=0
LAST_OUT=""
RC=0

sha256() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$@"
    else
        shasum -a 256 "$@"
    fi
}

# ----------------------------------------------------------- fake release

REL="$WORK/release"
STAGE="$WORK/stage"
mkdir -p "$REL/download" "$STAGE"

# write_stub FILE VERSION PLATFORM HAS_SETUP
write_stub() {
    cat >"$1" <<EOF
#!/bin/sh
# Fake slide-mcp-server for installer tests. platform=$3
case "\${1:-}" in
--version)
    echo "slide-mcp-server version $2"
    exit 0
    ;;
setup)
    if [ "$4" != 1 ]; then
        # Like releases before v5.2.0: "setup" is a stray argument, so the
        # MCP server starts if a token is set and fails fast otherwise.
        echo "old-setup-invoked" >>"\$STUB_LOG"
        if [ -n "\${SLIDE_API_KEY:-}" ]; then
            echo "old-setup-with-key" >>"\$STUB_LOG"
            echo "Slide MCP Server v$2 starting (mode=safe)..." >&2
            exit 0
        fi
        echo "Error: Slide API token not provided." >&2
        exit 1
    fi
    shift
    if [ "\${1:-}" = --help ]; then
        echo "Usage: slide-mcp-server setup [flags]"
        exit 0
    fi
    { printf 'setup'; for a in "\$@"; do printf ' %s' "\$a"; done; echo; } >>"\$STUB_LOG"
    if [ -n "\${SLIDE_API_KEY:-}" ]; then echo "stub saw SLIDE_API_KEY" >>"\$STUB_LOG"; fi
    exit "\${STUB_SETUP_EXIT:-0}"
    ;;
esac
echo "fake slide-mcp-server: unexpected arguments: \$*" >&2
exit 64
EOF
    chmod 755 "$1"
}

# make_release TAG VERSION HAS_SETUP [MODE]
#   MODE: ok (default) | corrupt | no-entry | no-checksums
make_release() {
    local tag="$1" version="$2" has_setup="$3" mode="${4:-ok}"
    local dir="$REL/download/$tag" plat
    mkdir -p "$dir"
    for plat in darwin-universal linux-amd64 linux-arm64; do
        mkdir -p "$STAGE/$tag/$plat"
        write_stub "$STAGE/$tag/$plat/slide-mcp-server-$plat" "$version" "$plat" "$has_setup"
        COPYFILE_DISABLE=1 tar -czf "$dir/slide-mcp-server-$tag-$plat.tar.gz" \
            -C "$STAGE/$tag/$plat" "slide-mcp-server-$plat"
    done
    (cd "$dir" && sha256 ./*.tar.gz | sed 's#  \./#  #' >checksums.sha256)
    case "$mode" in
    corrupt)
        for plat in darwin-universal linux-amd64 linux-arm64; do
            printf 'tampered' >>"$dir/slide-mcp-server-$tag-$plat.tar.gz"
        done
        ;;
    no-entry)
        grep -v -e 'darwin-universal' -e 'linux-amd64' -e 'linux-arm64' "$dir/checksums.sha256" \
            >"$dir/checksums.tmp" || true
        echo "0000000000000000000000000000000000000000000000000000000000000000  slide-mcp-server-$tag-windows-x64.zip" \
            >>"$dir/checksums.tmp"
        mv "$dir/checksums.tmp" "$dir/checksums.sha256"
        ;;
    no-checksums)
        rm -f "$dir/checksums.sha256"
        ;;
    esac
}

make_release v9.0.0 9.0.0 1
make_release v9.1.0 9.1.0 1
make_release v9.2.0 9.2.0 1 corrupt
make_release v9.3.0 9.3.0 1 no-entry
make_release v9.4.0 9.4.0 1 no-checksums
make_release v8.0.0 8.0.0 0
make_release v5.1.0 5.1.0 0
echo v9.0.0 >"$REL/LATEST"

python3 -I "$SERVER" "$REL" "$WORK/port" &
SERVER_PID=$!
for _ in $(seq 1 100); do
    [ -s "$WORK/port" ] && break
    sleep 0.1
done
[ -s "$WORK/port" ] || { echo "fake release server did not start" >&2; exit 1; }
BASE_URL="http://127.0.0.1:$(cat "$WORK/port")"

# uname shims for platform-detection cases.
make_uname_shim() { # DIR OS ARCH
    mkdir -p "$1"
    cat >"$1/uname" <<EOF
#!/bin/sh
case "\${1:-}" in
-m) echo "$3" ;;
*) echo "$2" ;;
esac
EOF
    chmod 755 "$1/uname"
}
make_uname_shim "$WORK/shim-darwin-arm64" Darwin arm64
make_uname_shim "$WORK/shim-darwin-x86_64" Darwin x86_64
make_uname_shim "$WORK/shim-darwin-ppc" Darwin "Power Macintosh"
make_uname_shim "$WORK/shim-linux-arm64" Linux aarch64
make_uname_shim "$WORK/shim-linux-amd64" Linux x86_64
make_uname_shim "$WORK/shim-linux-armv7" Linux armv7l
make_uname_shim "$WORK/shim-windows" MINGW64_NT-10.0-19045 x86_64
make_uname_shim "$WORK/shim-freebsd" FreeBSD amd64

TOOLBIN="$WORK/toolbin"
mkdir -p "$TOOLBIN"
for tool in curl wget python3; do
    if command -v "$tool" >/dev/null 2>&1; then ln -s "$(command -v "$tool")" "$TOOLBIN/$tool"; fi
done

# Real binary from this checkout, published as release v<its version>.
REAL_TAG=""
if [ -z "${SKIP_REAL_BINARY:-}" ] && command -v go >/dev/null 2>&1; then
    mkdir -p "$STAGE/real"
    (cd "$ROOT_DIR" && CGO_ENABLED=0 go build -trimpath -o "$STAGE/real/slide-mcp-server" .)
    REAL_VERSION="$("$STAGE/real/slide-mcp-server" --version </dev/null | awk '{ print $NF }')"
    REAL_TAG="v$REAL_VERSION"
    mkdir -p "$REL/download/$REAL_TAG"
    for plat in darwin-universal linux-amd64 linux-arm64; do
        cp "$STAGE/real/slide-mcp-server" "$STAGE/real/slide-mcp-server-$plat"
        COPYFILE_DISABLE=1 tar -czf "$REL/download/$REAL_TAG/slide-mcp-server-$REAL_TAG-$plat.tar.gz" \
            -C "$STAGE/real" "slide-mcp-server-$plat"
    done
    (cd "$REL/download/$REAL_TAG" && sha256 ./*.tar.gz | sed 's#  \./#  #' >checksums.sha256)
fi

# -------------------------------------------------------------- harness

ok_() { PASS=$((PASS + 1)); printf 'ok   - %s\n' "$1"; }
not_ok() {
    FAIL=$((FAIL + 1))
    printf 'FAIL - %s\n' "$1"
    if [ -n "$LAST_OUT" ] && [ -f "$LAST_OUT" ]; then sed 's/^/       | /' "$LAST_OUT"; fi
}
check() { # DESCRIPTION COMMAND...
    local desc="$1"
    shift
    if "$@"; then ok_ "$desc"; else not_ok "$desc"; fi
}
out_has() { grep -qF -- "$1" "$LAST_OUT"; }
out_lacks() { ! grep -qF -- "$1" "$LAST_OUT"; }
log_has() { [ -f "$STUB_LOG" ] && grep -qF -- "$1" "$STUB_LOG"; }
log_empty() { [ ! -s "$STUB_LOG" ]; }
home_empty() { [ -z "$(ls -A "$TEST_HOME")" ]; }
log_lacks() { ! grep -qF -- "$1" "$STUB_LOG"; }
rc_is() { [ "$RC" -eq "$1" ]; }
rc_not() { [ "$RC" -ne "$1" ]; }
installed_version() { "$INSTALL_DIR/slide-mcp-server" --version </dev/null 2>/dev/null | awk '{ print $NF }'; }
version_is() { [ "$(installed_version)" = "$1" ]; }
is_executable_755() { [ -n "$(find "$INSTALL_DIR/slide-mcp-server" -perm 0755)" ]; }
install_dir_clean() { [ "$(ls -A "$INSTALL_DIR")" = "slide-mcp-server" ]; }
tmp_clean() { [ -z "$(ls -A "$TEST_TMP")" ]; }
not_installed() { [ ! -e "$INSTALL_DIR/slide-mcp-server" ]; }
file_has() { grep -qF -- "$2" "$1"; }
has_tty() { (exec </dev/tty) 2>/dev/null; }

# run_installer [pipe] [VAR=value ...] [-- ARGS...]
#   Runs install.sh with an empty environment plus the test baseline; "pipe"
#   feeds the script on stdin (`sh -s -- ARGS`) like `curl ... | sh`.
CASE_NO=0
run_installer() {
    local mode=file
    if [ "${1:-}" = pipe ]; then mode=pipe; shift; fi
    local extra=()
    while [ $# -gt 0 ] && [ "$1" != -- ]; do extra+=("$1"); shift; done
    if [ "${1:-}" = -- ]; then shift; fi
    CASE_NO=$((CASE_NO + 1))
    LAST_OUT="$WORK/out.$TEST_SH_NAME.$CASE_NO"
    : >"$STUB_LOG"
    local path="$BASE_PATH"
    local env_args=(
        "HOME=$TEST_HOME" "TMPDIR=$TEST_TMP" "TERM=dumb" "SHELL=/bin/zsh"
        "STUB_LOG=$STUB_LOG" "SLIDE_RELEASE_BASE_URL=$BASE_URL"
        "SLIDE_INSTALL_DIR=$INSTALL_DIR"
    )
    local kv
    for kv in ${extra[@]+"${extra[@]}"}; do
        case "$kv" in
        SHIM=*) path="${kv#SHIM=}:$path" ;;
        *) env_args+=("$kv") ;;
        esac
    done
    set +e
    if [ "$mode" = pipe ]; then
        env -i "PATH=$path" "${env_args[@]}" "$TEST_SH" -s -- "$@" <"$INSTALLER" >"$LAST_OUT" 2>&1
    else
        env -i "PATH=$path" "${env_args[@]}" "$TEST_SH" "$INSTALLER" "$@" </dev/null >"$LAST_OUT" 2>&1
    fi
    RC=$?
    set -e
}

# --------------------------------------------------------------- cases

run_suite() {
    TEST_SH="$1"
    TEST_SH_NAME="$(basename "$1")"
    local s="[$TEST_SH_NAME]"
    TEST_HOME="$WORK/$TEST_SH_NAME/home"
    TEST_TMP="$WORK/$TEST_SH_NAME/tmp"
    INSTALL_DIR="$WORK/$TEST_SH_NAME/bin"
    STUB_LOG="$WORK/$TEST_SH_NAME/stub.log"
    mkdir -p "$TEST_HOME" "$TEST_TMP"
    # System dirs plus only the tools the tests need, so no real MCP app CLI
    # (claude, codex, code, cursor) can be found. The install dir is
    # deliberately not on PATH.
    BASE_PATH="$TOOLBIN:/usr/bin:/bin:/usr/sbin:/sbin"

    echo "# install.sh under $TEST_SH"

    run_installer SLIDE_NO_SETUP=1
    check "$s fresh install of latest (redirect) exits 0" rc_is 0
    check "$s fresh install resolves latest to v9.0.0" version_is 9.0.0
    check "$s binary is mode 755" is_executable_755
    check "$s checksum verification reported" out_has "sha256 checksum verified"
    check "$s PATH hint printed for zsh" out_has "echo 'export PATH=\"$INSTALL_DIR:\$PATH\"' >> ~/.zshrc"
    check "$s SLIDE_NO_SETUP prints the wizard command" out_has "$INSTALL_DIR/slide-mcp-server setup"
    check "$s SLIDE_NO_SETUP mentions the Claude Desktop .mcpb" out_has "$BASE_URL/latest/download/slide-mcp-server.mcpb"
    check "$s SLIDE_NO_SETUP does not run setup" log_empty
    check "$s install dir holds only the binary" install_dir_clean
    check "$s temp dir cleaned up" tmp_clean

    run_installer SLIDE_NO_SETUP=1 SLIDE_VERSION=9.1.0
    check "$s pinned upgrade (version without v) exits 0" rc_is 0
    check "$s pinned upgrade installs 9.1.0" version_is 9.1.0
    check "$s upgrade reports old -> new" out_has "installed slide-mcp-server 9.1.0 (was 9.0.0)"
    check "$s upgrade leaves no staged files" install_dir_clean

    run_installer SLIDE_NO_SETUP=1 SLIDE_VERSION=v9.1.0
    check "$s re-install of the same version exits 0" rc_is 0
    check "$s re-install keeps 9.1.0" version_is 9.1.0

    run_installer SLIDE_NO_SETUP=1 SLIDE_VERSION=v9.2.0
    check "$s checksum mismatch is refused" rc_not 0
    check "$s checksum mismatch explains why" out_has "checksum mismatch"
    check "$s checksum mismatch keeps the previous binary" version_is 9.1.0
    check "$s checksum mismatch leaves no staged files" install_dir_clean
    check "$s checksum mismatch cleans temp dir" tmp_clean

    run_installer SLIDE_NO_SETUP=1 SLIDE_VERSION=v9.3.0
    check "$s missing checksum entry is refused" rc_not 0
    check "$s missing checksum entry explains why" out_has "no valid entry"
    check "$s missing checksum entry keeps the previous binary" version_is 9.1.0

    run_installer SLIDE_NO_SETUP=1 SLIDE_VERSION=v9.4.0
    check "$s missing checksums.sha256 is refused" rc_not 0
    check "$s missing checksums.sha256 explains why" out_has "refusing to install an unverified binary"

    run_installer SLIDE_NO_SETUP=1 SLIDE_VERSION=v0.0.1
    check "$s unknown release fails" rc_not 0
    check "$s unknown release names the URL" out_has "download failed"

    run_installer SLIDE_NO_SETUP=1 'SLIDE_VERSION=v1.2.3;id'
    check "$s malformed SLIDE_VERSION is refused" rc_not 0
    check "$s malformed SLIDE_VERSION explains why" out_has "is not a release version"

    run_installer SLIDE_NO_SETUP=1 "SHIM=$WORK/shim-linux-arm64"
    check "$s Linux aarch64 install exits 0" rc_is 0
    check "$s Linux aarch64 gets the linux-arm64 asset" file_has "$INSTALL_DIR/slide-mcp-server" "platform=linux-arm64"

    run_installer SLIDE_NO_SETUP=1 "SHIM=$WORK/shim-linux-amd64" SHELL=/bin/bash
    check "$s Linux x86_64 install exits 0" rc_is 0
    check "$s Linux x86_64 gets the linux-amd64 asset" file_has "$INSTALL_DIR/slide-mcp-server" "platform=linux-amd64"
    check "$s PATH hint for bash on Linux uses ~/.bashrc" out_has ">> ~/.bashrc"

    run_installer SLIDE_NO_SETUP=1 "SHIM=$WORK/shim-darwin-arm64" SHELL=/bin/bash
    check "$s macOS arm64 gets the universal asset" file_has "$INSTALL_DIR/slide-mcp-server" "platform=darwin-universal"
    check "$s PATH hint for bash on macOS uses ~/.bash_profile" out_has ">> ~/.bash_profile"

    run_installer SLIDE_NO_SETUP=1 "SHIM=$WORK/shim-darwin-x86_64" SHELL=/usr/local/bin/fish
    check "$s macOS x86_64 gets the universal asset" file_has "$INSTALL_DIR/slide-mcp-server" "platform=darwin-universal"
    check "$s PATH hint for fish uses fish_add_path" out_has "fish_add_path $INSTALL_DIR"

    run_installer SLIDE_NO_SETUP=1 "SHIM=$WORK/shim-darwin-ppc"
    check "$s unsupported Mac architecture is refused" rc_not 0

    run_installer SLIDE_NO_SETUP=1 "SHIM=$WORK/shim-linux-armv7"
    check "$s unsupported architecture is refused" rc_not 0
    check "$s unsupported architecture is named" out_has "unsupported Linux architecture: armv7l"

    run_installer SLIDE_NO_SETUP=1 "SHIM=$WORK/shim-windows"
    check "$s Windows shells are refused" rc_not 0
    check "$s Windows shells are pointed at install.ps1" out_has "install.ps1 | iex"

    run_installer SLIDE_NO_SETUP=1 "SHIM=$WORK/shim-freebsd"
    check "$s unsupported OS is refused" rc_not 0
    check "$s unsupported OS is named" out_has "unsupported operating system: FreeBSD"

    run_installer SLIDE_VERSION=v8.0.0 SLIDE_API_KEY=tk_SECRET_OLD_RELEASE -- --yes
    check "$s old release without setup exits 0" rc_is 0
    check "$s old release installs 8.0.0" version_is 8.0.0
    check "$s old release explains the missing wizard" out_has "has no built-in setup wizard"
    check "$s old release prints Claude Code command with absolute path" \
        out_has "claude mcp add slide --env SLIDE_API_KEY=<your-token> -- $INSTALL_DIR/slide-mcp-server"
    check "$s old release prints Codex command" out_has "codex mcp add slide"
    check "$s old release prints JSON config with absolute path" out_has "\"command\": \"$INSTALL_DIR/slide-mcp-server\","
    check "$s old release prints the pinned .mcpb URL" out_has "$BASE_URL/download/v8.0.0/slide-mcp-server.mcpb"
    check "$s old release never prints the token" out_lacks "tk_SECRET_OLD_RELEASE"
    check "$s old release probe runs without the token" log_lacks "old-setup-with-key"
    check "$s old release never gets real setup args" log_lacks "--yes"

    run_installer SLIDE_VERSION=v5.1.0 SLIDE_API_KEY=tk_SECRET_V510 -- --yes
    check "$s v5.1.0 install exits 0" rc_is 0
    check "$s v5.1.0 gets manual next steps" out_has "has no built-in setup wizard"
    check "$s v5.1.0 is never asked about setup (version gate)" log_empty

    run_installer pipe SLIDE_VERSION=v9.1.0 SLIDE_API_KEY=tk_SECRET_WIZARD -- --yes --tools read-only
    check "$s curl|sh mode with setup args exits 0" rc_is 0
    check "$s curl|sh mode upgrades 5.1.0 to 9.1.0" out_has "installed slide-mcp-server 9.1.0 (was 5.1.0)"
    check "$s setup receives the args after sh -s --" log_has "setup --yes --tools read-only"
    check "$s setup receives SLIDE_API_KEY from the environment" log_has "stub saw SLIDE_API_KEY"
    check "$s wizard run never prints the token" out_lacks "tk_SECRET_WIZARD"

    run_installer SLIDE_VERSION=v9.1.0 SLIDE_NO_SETUP=1 -- --yes
    check "$s SLIDE_NO_SETUP=1 wins over setup args" log_empty

    run_installer SLIDE_VERSION=v9.1.0
    check "$s no-args install exits 0" rc_is 0
    if has_tty; then
        check "$s no-args install with a terminal runs setup" log_has "setup"
    else
        check "$s no-args install without a terminal skips setup" log_empty
        check "$s no-args install without a terminal prints next step" out_has "No terminal is available"
    fi

    run_installer SLIDE_VERSION=v9.1.0 STUB_SETUP_EXIT=3 -- --yes
    check "$s failed setup returns its exit code" rc_is 3
    check "$s failed setup keeps the installed binary" version_is 9.1.0
    check "$s failed setup says how to retry" out_has "re-run setup any time"

    if ! has_tty; then
        run_installer -- --uninstall
        check "$s --uninstall without a terminal or --yes is refused" rc_not 0
        check "$s --uninstall without a terminal says how to proceed" out_has "Re-run with --yes"
        check "$s --uninstall without a terminal keeps the binary" version_is 9.1.0
        check "$s --uninstall without a terminal never calls setup" log_empty
    fi

    run_installer -- --uninstall --yes
    check "$s --uninstall exits 0" rc_is 0
    check "$s --uninstall runs setup --remove with the other args" log_has "setup --remove --yes"
    check "$s --uninstall deletes the binary" not_installed

    run_installer -- --uninstall
    check "$s --uninstall when not installed exits 0" rc_is 0
    check "$s --uninstall when not installed says so" out_has "is not installed"

    run_installer SLIDE_VERSION=v8.0.0 SLIDE_NO_SETUP=1
    run_installer SLIDE_UNINSTALL=1
    check "$s SLIDE_UNINSTALL=1 of an old release exits 0" rc_is 0
    check "$s old-release uninstall prints manual removal steps" out_has "claude mcp remove slide"
    check "$s old-release uninstall deletes the binary" not_installed

    if command -v wget >/dev/null 2>&1; then
        run_installer SLIDE_NO_SETUP=1 SLIDE_DOWNLOADER=wget
        check "$s wget fallback resolves latest and installs" rc_is 0
        check "$s wget fallback installs 9.0.0" version_is 9.0.0
    else
        echo "skip - wget not installed"
    fi

    run_installer SLIDE_NO_SETUP=1 SLIDE_RELEASE_BASE_URL=ftp://example.invalid
    check "$s non-https release URL is refused" rc_not 0

    mv "$REL/LATEST" "$REL/LATEST.off"
    run_installer SLIDE_NO_SETUP=1
    mv "$REL/LATEST.off" "$REL/LATEST"
    check "$s missing latest release is refused" rc_not 0
    check "$s missing latest release explains why" out_has "could not determine the latest release"

    if [ -n "$REAL_TAG" ]; then
        # Fresh HOME: the wget case above leaves ~/.wget-hsts behind.
        rm -rf "$TEST_HOME"
        mkdir -p "$TEST_HOME"
        run_installer SLIDE_NO_SETUP=1 SLIDE_VERSION="$REAL_TAG" SLIDE_API_KEY=tk_SECRET_REAL
        check "$s real binary installs $REAL_TAG" version_is "${REAL_TAG#v}"
        check "$s real binary: setup is detected (wizard hint shown)" out_has "$INSTALL_DIR/slide-mcp-server setup"
        check "$s real binary: no manual fallback" out_lacks "has no built-in setup wizard"

        run_installer SLIDE_VERSION="$REAL_TAG" -- --yes --hosts claude-desktop --dry-run
        check "$s real setup (claude-desktop, dry run) exits 0" rc_is 0
        check "$s real setup runs in dry-run mode" out_has "DRY RUN"
        check "$s real setup points Claude Desktop at the .mcpb" out_has "slide-mcp-server.mcpb"

        run_installer -- --uninstall --yes --dry-run
        check "$s real setup --remove (dry run) then uninstall exits 0" rc_is 0
        check "$s real uninstall deletes the binary" not_installed
        check "$s real setup --remove found nothing to change" out_has "nothing to remove"
        check "$s real setup never touched the temp HOME" home_empty
    else
        echo "skip - real binary cases (go not found or SKIP_REAL_BINARY set)"
    fi

    rm -f "$INSTALL_DIR/slide-mcp-server"
}

# --------------------------------------------------------------- static

echo "# static checks"
LAST_OUT=""
for f in "$INSTALLER" "$ROOT_DIR/install.ps1"; do
    if [ -f "$f" ]; then
        # shellcheck disable=SC2016 # $1 expands in the inner sh
        check "$(basename "$f") is ASCII-only (PowerShell 5.1 reads BOM-less files as ANSI)" \
            env LC_ALL=C sh -c '! grep -q "[^ -~	]" "$1"' _ "$f"
    fi
done

SHELLS=()
if [ -n "${TEST_SHELLS:-}" ]; then
    read -r -a SHELLS <<<"$TEST_SHELLS"
else
    SHELLS=(sh)
    if command -v dash >/dev/null 2>&1 && [ "$(command -v dash)" != "$(readlink -f "$(command -v sh)" 2>/dev/null || true)" ]; then
        SHELLS+=(dash)
    fi
fi

for sh_name in "${SHELLS[@]}"; do
    sh_path="$(command -v "$sh_name")" || { echo "shell not found: $sh_name" >&2; exit 1; }
    "$sh_path" -n "$INSTALLER" || { echo "syntax error under $sh_name" >&2; exit 1; }
    run_suite "$sh_path"
done

echo
echo "install.sh tests: $PASS passed, $FAIL failed"
[ "$FAIL" -eq 0 ]
