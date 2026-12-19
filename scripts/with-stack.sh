#!/usr/bin/env bash
# Run a command against a fresh local stack: builds the four Go services, starts them on dev keys
# against the Postgres in DATABASE_URL (an empty database; the API applies its own migrations),
# seeds a demo charity, runs "$@", then stops everything. No Docker needed.
#
#   DATABASE_URL=postgres://user:pass@127.0.0.1:5432/glassbox_dev?sslmode=disable scripts/with-stack.sh make redteam
#
# Ports: log 8081, api 8080, gateway 8082 (override with *_ADDR). Data goes to a temp dir.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
: "${DATABASE_URL:?set DATABASE_URL to an empty Postgres database}"
command -v go >/dev/null || { echo "go not found on PATH" >&2; exit 1; }

work="$(mktemp -d)"
pids=()
# STACK_LOG_DIR=dir keeps each service's output there when the run ends, to read why a run failed.
cleanup() {
  for p in "${pids[@]:-}"; do kill "$p" 2>/dev/null || true; done
  if [ -n "${STACK_LOG_DIR:-}" ]; then mkdir -p "$STACK_LOG_DIR" && cp "$work"/*.out "$STACK_LOG_DIR"/ 2>/dev/null || true; fi
  rm -rf "$work"
}
trap cleanup EXIT

# The demos, the red-team cases and the browser tests make many cases from one test phone number and expect each to be approved on its own. The repeat
# check (docs/repeat-applicants.md) would hold the later ones for a person, so it is off here. A server sets REPEAT_APPLICANT_DAYS itself.
export REPEAT_APPLICANT_DAYS="${REPEAT_APPLICANT_DAYS:-0}"
export DONATION_MODE=demo   # the demo funds its pool through the public donate endpoint; the API default (verified) refuses that
export GLASSBOX_DEV_KEYS=1 INTERNAL_TOKEN="${INTERNAL_TOKEN:-dev-internal-token}" STAFF_TOKEN="${STAFF_TOKEN:-dev-staff-token}"
export SPECS_DIR="$root/specs" TOOLS_DIR="$root/services/gateway/tools"
# The dev stack runs on public dev tokens (and, in the live-testnet scripts, real testnet keys): it listens on the loopback only,
# so nobody else on the network can reach it. Set the *_ADDR variables yourself to expose it (for example :8080 in a container).
export LOG_ADDR="${LOG_ADDR:-127.0.0.1:8081}" API_ADDR="${API_ADDR:-127.0.0.1:8080}" GATEWAY_ADDR="${GATEWAY_ADDR:-127.0.0.1:8082}" ANCHOR_ADDR="${ANCHOR_ADDR:-127.0.0.1:8083}"
export LOG_URL="${LOG_URL:-http://localhost:8081}" API_URL="${API_URL:-http://localhost:8080}" GATEWAY_URL="${GATEWAY_URL:-http://localhost:8082}"
export LOG_DATA_DIR="$work/log" ANCHOR_DATA_DIR="$work/anchor" ANCHOR_EVERY_RECORDS=5 ANCHOR_POLL_SECONDS=1

mkdir -p "$work/bin"
for s in log api gateway anchor; do (cd "$root/services/$s" && go build -o "$work/bin/$s" .); done
(cd "$root/services/api" && go build -o "$work/bin/seed" ./cmd/seed)

start() { "$work/bin/$1" >"$work/$1.out" 2>&1 & pids+=("$!"); }
wait_http() { for _ in $(seq 1 60); do curl -fs "$1" >/dev/null 2>&1 && return 0; sleep 0.5; done; echo "timed out waiting for $1" >&2; tail -20 "$work"/*.out >&2; exit 1; }
port() { echo "${1##*:}"; }

start log;     wait_http "http://localhost:$(port "$LOG_ADDR")/healthz"
start api;     wait_http "http://localhost:$(port "$API_ADDR")/healthz"
start gateway; wait_http "http://localhost:$(port "$GATEWAY_ADDR")/healthz"
start anchor

mkdir -p "$work/run/secrets"
(cd "$work/run" && "$work/bin/seed" >/dev/null)
export SEED_FILE="$work/run/secrets/seed.json"
cd "$root"
"$@"
