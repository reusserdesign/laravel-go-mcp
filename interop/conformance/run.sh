#!/bin/bash
# Runs the official MCP conformance suite against laravel-go-mcp: the server
# at protocols 2026-07-28 and 2025-11-25, then the client with every client
# scenario. Each run fails on a failure the baseline beside this script
# doesn't expect, or on a baseline entry that now passes.
#
#	interop/conformance/run.sh [--result_dir <dir>]
#
# It needs Go and Node.js (npx). CONFORMANCE_VERSION picks the suite's npm
# version, PORT the server's port.

set -euo pipefail

CONFORMANCE_VERSION="${CONFORMANCE_VERSION:-0.2.0-alpha.11}"
PORT="${PORT:-3001}"
HERE="$(cd "$(dirname "$0")" && pwd)"
RESULT_DIR=""

if [[ "${1:-}" == "--result_dir" ]]; then
    mkdir -p "$2"
    RESULT_DIR="$(cd "$2" && pwd)"
fi
WORKDIR="${RESULT_DIR:-$(mktemp -d)}"

conformance() {
    (cd "$WORKDIR" && npx -y "@modelcontextprotocol/conformance@${CONFORMANCE_VERSION}" "$@")
}

(cd "$HERE/.." && go build -o "$WORKDIR/conformance-server" ./cmd/conformance-server \
    && go build -o "$WORKDIR/conformance-client" ./cmd/conformance-client)

"$WORKDIR/conformance-server" -http "localhost:$PORT" &
SERVER_PID=$!
trap 'kill "$SERVER_PID" 2>/dev/null || true; wait "$SERVER_PID" 2>/dev/null || true' EXIT
timeout 30 bash -c "until curl -s -o /dev/null http://localhost:$PORT/mcp; do sleep 0.5; done"

STATUS=0
for revision in 2026-07-28 2025-11-25; do
    echo "== Server, protocol $revision"
    conformance server --url "http://localhost:$PORT/mcp" --requirements "$revision" \
        --expected-failures "$HERE/server-$revision.yml" ${RESULT_DIR:+--output-dir "$RESULT_DIR/server-$revision"} || STATUS=1
done

echo "== Client, all scenarios"
conformance client --command "$WORKDIR/conformance-client" --suite all \
    --expected-failures "$HERE/client.yml" ${RESULT_DIR:+--output-dir "$RESULT_DIR/client"} || STATUS=1

exit $STATUS
