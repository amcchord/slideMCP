#!/usr/bin/env bash
# Claude Desktop installs Slide through the one-click .mcpb extension, not
# by editing claude_desktop_config.json (a manual entry would show up next
# to the extension as a duplicate). This wrapper prints the install steps
# via the built-in setup wizard:
#
#   slide-mcp-server setup --hosts claude-desktop --yes
#
# To remove an older manual "slide" entry this script used to write:
#   slide-mcp-server setup --remove --hosts claude-desktop
#
# Testing a local build in Claude Desktop: run `make pack-dxt` and
# double-click build/slide-mcp-server.mcpb (or drag it into Settings ->
# Extensions).

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"

BIN=""
if [ $# -gt 0 ] && [ "${1#-}" = "$1" ]; then
    BIN="$1"
    shift
fi
if [ -z "$BIN" ]; then
    if [ -x "$ROOT_DIR/build/slide-mcp-server" ]; then
        BIN="$ROOT_DIR/build/slide-mcp-server"
    elif [ -x "/usr/local/bin/slide-mcp-server" ]; then
        BIN="/usr/local/bin/slide-mcp-server"
    elif command -v slide-mcp-server >/dev/null 2>&1; then
        BIN="$(command -v slide-mcp-server)"
    else
        echo "ERROR: could not find a slide-mcp-server binary. Run 'make build' first." >&2
        exit 1
    fi
fi

if [ ! -x "$BIN" ]; then
    echo "ERROR: $BIN is not executable." >&2
    exit 1
fi

"$BIN" setup --hosts claude-desktop --yes "$@"
echo
echo "Testing a local build instead of the release? Run 'make pack-dxt' and"
echo "double-click $ROOT_DIR/build/slide-mcp-server.mcpb."
