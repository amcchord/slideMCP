#!/usr/bin/env bash
# Register slide-mcp-server with Claude Code (user scope). Thin wrapper
# around the built-in setup wizard, so there is one code path:
#
#   slide-mcp-server setup --hosts claude-code --yes
#
# Usage:
#   SLIDE_API_KEY=tk_... ./scripts/install-claude-code.sh [path/to/slide-mcp-server] [setup flags...]
#
# Without SLIDE_API_KEY, setup asks for the token (hidden input) when run in
# a terminal. Safe to re-run: it replaces the existing `slide` entry.
# Extra flags are passed to setup, e.g. --tools read-only or --dry-run.
#
# If no binary path is supplied, the script prefers:
#   1) build/slide-mcp-server in the repo
#   2) /usr/local/bin/slide-mcp-server
#   3) the first slide-mcp-server on $PATH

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
        echo "ERROR: could not find a slide-mcp-server binary." >&2
        echo "       Run 'make build' first, or pass a path:" >&2
        echo "         $0 /path/to/slide-mcp-server" >&2
        exit 1
    fi
fi

if [ ! -x "$BIN" ]; then
    echo "ERROR: $BIN is not executable." >&2
    exit 1
fi

exec "$BIN" setup --hosts claude-code --yes "$@"
