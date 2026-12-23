#!/usr/bin/env bash
# Runs SurrealDB's cross-SDK conformance scenarios (surrealdb-protocol,
# conformance/) through this driver's adapter and compares the outcome of every
# scenario with expected_results.tsv.
#
#   SURREAL_URL=http://localhost:8000 ./conformance/protocol/run.sh [server-label]
#
# SURREAL_URL is a running server started with --user root --pass root and the
# env SURREAL_CAPS_ALLOW_ALL=true SURREAL_CAPS_ALLOW_EXPERIMENTAL=files (see
# README.md). Without SURREAL_URL the runner starts `surreal` itself
# (SURREAL_BIN, default `surreal` on the PATH), and the deny-* scenarios, which
# need their own server flags, run too; expected_results.tsv records the
# SURREAL_URL runs.
#
# server-label (v3.3.2, v4.0.2, ...) selects the block of expected_results.tsv;
# by default it is read from the server's /version.
#
# Environment:
#   TRANSPORT      ws,http (default) | ws | http
#   UPDATE=1       rewrite the label's block of expected_results.tsv from this run
#   PROTOCOL_DIR   checkout of surrealdb-protocol (default ~/.cache/surrealdb-protocol)
#   BUN            the bun binary (default: bun on the PATH, else ~/.bun/bin/bun)
#   OUT            where the driver binary and report.json go (default: a temp dir)
#
# Exit status: 0 = matches expectations (improvements are listed), 1 = regressions,
# 2 = harness error.
set -euo pipefail

# surrealdb-protocol v0.15.0, the protocol version the official Go SDK
# (surrealdb.go v2.0.1) pins.
PROTOCOL_REF=d6aba866653c4d271a10fe0df49aaabe3b82bd75
PROTOCOL_URL=https://github.com/surrealdb/surrealdb-protocol

here=$(cd "$(dirname "$0")" && pwd)
label=${1:-}
protocol=${PROTOCOL_DIR:-$HOME/.cache/surrealdb-protocol}
bun=${BUN:-$(command -v bun || echo "$HOME/.bun/bin/bun")}
transport=${TRANSPORT:-ws,http}
out=${OUT:-$(mktemp -d)}
mkdir -p "$out"

[ -x "$bun" ] || { echo "bun not found (set BUN)" >&2; exit 2; }

# 1. The scenarios and runner, at the pinned commit.
if [ ! -d "$protocol/.git" ]; then
	git clone --quiet "$PROTOCOL_URL" "$protocol" || exit 2
fi
(
	cd "$protocol"
	git cat-file -e "$PROTOCOL_REF^{commit}" 2>/dev/null || git fetch --quiet origin
	git checkout --quiet --detach "$PROTOCOL_REF"
	[ -d node_modules/yaml ] || "$bun" install --no-save >/dev/null
) || exit 2

# 2. The adapter.
(cd "$here" && go build -o "$out/driver" .) || exit 2

# 3. The run.
if [ -z "$label" ] && [ -n "${SURREAL_URL:-}" ]; then
	label=$(curl -fsS "${SURREAL_URL%/}/version" | sed -E 's/^surrealdb-/v/') || label=
fi
[ -n "$label" ] || { echo "cannot tell the server version: pass a server label" >&2; exit 2; }
echo "server $label, transports $transport, output in $out"
rm -f "$out/report.json"
(cd "$protocol" && "$bun" conformance/runner/cli.ts --driver "$out/driver" \
	--transport "$transport" --report "$out/report.json") >"$out/runner.log" 2>&1 || true
[ -s "$out/report.json" ] || { cat "$out/runner.log" >&2; exit 2; }
tail -n 2 "$out/runner.log"

# 4. The comparison.
"$bun" "$here/compare.ts" "$out/report.json" "$here/expected_results.tsv" "$label" ${UPDATE:+--update}
