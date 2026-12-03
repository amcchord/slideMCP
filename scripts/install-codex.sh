#!/usr/bin/env bash
# Register slide-mcp-server with OpenAI Codex (CLI, desktop app and IDE
# extension share one MCP configuration). Thin wrapper around the built-in
# setup wizard, so there is one code path:
#
#   slide-mcp-server setup --hosts codex --yes
#
# Usage:
#   SLIDE_API_KEY=tk_... ./scripts/install-codex.sh [path/to/slide-mcp-server] [setup flags...]
#
# Without SLIDE_API_KEY, setup asks for the token (hidden input) when run in
# a terminal. Safe to re-run after replacing the binary or rotating the token.

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"

BIN="$ROOT_DIR/build/slide-mcp-server"
if [ $# -gt 0 ] && [ "${1#-}" = "$1" ]; then
    BIN="$1"
    shift
fi
if [ ! -x "$BIN" ]; then
    echo "ERROR: $BIN is not executable. Run 'make build' first." >&2
    exit 1
fi

exec "$BIN" setup --hosts codex --yes "$@"
