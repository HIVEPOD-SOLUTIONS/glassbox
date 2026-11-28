#!/usr/bin/env bash
# Try the dashboard's treasury controls (http://localhost:3000/charity/treasury) without a chain and without spending anything.
#
# It starts `devchain`, a development stand-in for a chain with a treasury on it (lib/chain/chaintest/cmd/devchain: it models the
# admin state but is NOT the contract), then the same local stack and website as `scripts/me-live-web.sh sim`, with the API pointed at it
# and holding the devchain administrator's key (ME_TREASURY_ADMIN_KEY_HEX). A second administrator, `stf_admin2`, is added so you can approve what `stf_admin` requests.
# Sign in at /charity with the staff id and the access token the banner prints.
#
#   DATABASE_URL=postgres://...@127.0.0.1:5432/emptydb?sslmode=disable scripts/treasury-controls-sim.sh
#
# Stays up until Ctrl-C. Needs the same things as me-live-web.sh (Node 18+, Go, curl, jq, an EMPTY Postgres database).
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
: "${DATABASE_URL:?set DATABASE_URL to an empty Postgres database}"
command -v go >/dev/null || { echo "go not found on PATH" >&2; exit 1; }
tmp="$(mktemp -d)"; pid=""; trap '[ -z "$pid" ] || kill "$pid" 2>/dev/null || true; rm -rf "$tmp"' EXIT INT TERM
(cd "$root/lib" && go build -o "$tmp/devchain" ./chain/chaintest/cmd/devchain)
key="$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')"
port="${DEVCHAIN_PORT:-1317}"
"$tmp/devchain" -addr "127.0.0.1:$port" -admin-key-hex "$key" >"$tmp/devchain.out" 2>&1 & pid=$!
for _ in $(seq 1 40); do grep -q ME_TREASURY_CONTRACT "$tmp/devchain.out" 2>/dev/null && break; sleep 0.5; done
contract="$(sed -n 's/^  ME_TREASURY_CONTRACT=//p' "$tmp/devchain.out")"
[ -n "$contract" ] || { cat "$tmp/devchain.out" >&2; echo "devchain did not start" >&2; exit 1; }
export ME_REST_URL="http://127.0.0.1:$port" ME_CHAIN_ID=devchain-1 ME_BECH32_PREFIX=me ME_FEE_DENOM=umec ME_FEE_AMOUNT=10000 ME_GAS_LIMIT=600000
export ME_TREASURY_CONTRACT="$contract" ME_TREASURY_ADMIN_KEY_HEX="$key" ME_LIVE_EXTRA_ADMIN=1
echo "devchain up (a stand-in, not the contract); starting the stack..."
"$root/scripts/me-live-web.sh" sim "$@"
