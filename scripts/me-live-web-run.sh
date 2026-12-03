#!/usr/bin/env bash
# Inside the local stack (scripts/with-stack.sh): registers the payout delegation on chain (unless ME_LIVE_SIM=1), builds
# and starts the web app, starts the payout agent loop, prints where to click, and stays up until Ctrl-C. Do not run directly:
# use scripts/me-live-web.sh.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
die() { echo "me-live-web-run.sh: $*" >&2; exit 2; }
[ "${ME_CHAIN_ID:-}" != me-chain ] && [ "${ME_EXPECT_CHAIN_ID:-}" != me-chain ] || die "refusing to run against the ME mainnet (me-chain): this script uses throwaway testnet keys"
: "${SEED_FILE:?}"
web_port="${WEB_PORT:-3000}"
R="${ME_REST_URL:-}"; R="${R%/}"
smart() { printf '%s' "$2" | base64 -w0 | tr '+/' '-_' | xargs -I{} curl -fsS -m 8 --retry 12 --retry-all-errors --retry-delay 1 "$R/cosmwasm/wasm/v1/contract/$1/smart/{}"; }
kids=(); cleanup() { for p in "${kids[@]:-}"; do kill "$p" 2>/dev/null || true; done; }; trap cleanup EXIT INT TERM

if [ "${ME_LIVE_SIM:-}" != 1 ]; then
  echo "registering the seed's payout delegation on chain (the gateway pays as the agent account)..."
  id="$(jq -r .payout.id "$SEED_FILE")"; th="$(jq -r .payout.token_hash "$SEED_FILE")"
  if smart "$ME_DELEGATIONS_CONTRACT" "{\"get\":{\"id\":\"$id\"}}" >/dev/null 2>&1; then
    echo "  $id is already registered"
  else
    # The signed grant's own expiry: chainsync compares the chain with the log record and alerts on any difference (expires included).
  exp="$(jq -r .payout.expires_at "$SEED_FILE")"
    ME_ADMIN_KEY_HEX="$(cat "$ME_LIVE_ADMIN_KEY_FILE")" "$CHAINCTL" register-delegation --id "$id" --agent-address "$ME_LIVE_AGENT_ADDR" \
      --token-hash "$th" --per-tx-cents 25000 --per-period-cents 500000 --period-secs 604800 --expires "$exp" --yes
  fi
fi

if [ "${ME_LIVE_EXTRA_ADMIN:-}" = 1 ]; then
  # A second administrator, so one can request a treasury change and the other approve it (scripts/treasury-controls-sim.sh).
  psql "$DATABASE_URL" -q -c "INSERT INTO staff (id, charity_id, display_name, role) SELECT 'stf_admin2', charity_id, 'Second Admin', 'admin' FROM staff WHERE id='stf_admin' ON CONFLICT DO NOTHING"
fi

node_major="$(node -p 'process.versions.node.split(".")[0]' 2>/dev/null || echo 0)"
[ "$node_major" -ge 18 ] || { echo "the web app needs Node 18 or newer (found: $(node -v 2>/dev/null || echo none)); put a newer node first on PATH" >&2; exit 1; }
py="${PYTHON:-}"; [ -n "$py" ] || { [ -x "$root/.venv/bin/python" ] && py="$root/.venv/bin/python" || py=python; }

echo "building the web app (a minute or two)..."
cd "$root/web"
export NEXT_PUBLIC_API_URL="$API_URL" NEXT_PUBLIC_LOG_URL="$LOG_URL" NEXT_PUBLIC_ANCHOR_URL="http://localhost:${ANCHOR_ADDR##*:}"
npm run build >"$(dirname "$SEED_FILE")/web-build.out" 2>&1 || { tail -30 "$(dirname "$SEED_FILE")/web-build.out" >&2; exit 1; }
"$root/web/node_modules/.bin/next" start -H 127.0.0.1 -p "$web_port" >"$(dirname "$SEED_FILE")/web.out" 2>&1 & kids+=("$!")
for _ in $(seq 1 60); do curl -fs "http://localhost:$web_port/" >/dev/null 2>&1 && break; sleep 1; done
curl -fs "http://localhost:$web_port/" >/dev/null || { tail -20 "$(dirname "$SEED_FILE")/web.out" >&2; echo "the web app did not start" >&2; exit 1; }

(cd "$root/agents" && exec "$py" -m glassbox_agents.payout_loop) & kids+=("$!")

if [ "${ME_LIVE_SIM:-}" = 1 ]; then rail="SIMULATED (no chain, no funds spent)"; else
  units="$(smart "$ME_TREASURY_CONTRACT" '{"config":{}}' | jq -r .data.units_per_cent)"
  bal="$(smart "$ME_TREASURY_CONTRACT" '{"balance":{}}' | jq -r .data.amount)"
  rail="ME TESTNET: pays from the treasury $ME_TREASURY_CONTRACT, which holds $bal $ME_FEE_DENOM = up to \$$(( bal / 100 / units )) of payouts"
fi
cat <<EOF

================================================================================================
 Glassbox is up.   Rail: $rail
------------------------------------------------------------------------------------------------
   Website        http://localhost:$web_port
   Staff          http://localhost:$web_port/charity    staff id: stf_reviewer${ME_LIVE_EXTRA_ADMIN:+ (or stf_admin, stf_admin2)}   access token: ${STAFF_TOKEN:-dev-staff-token}
${ME_LIVE_EXTRA_ADMIN:+   Treasury       http://localhost:$web_port/charity/treasury    (administrators only: stf_admin requests, stf_admin2 approves)
}
   Case API       $API_URL        Log  $LOG_URL        Anchor status  http://localhost:${ANCHOR_ADDR##*:}

 Try it:
   1. /donate           give to emergency-rent (the demo is already funded with a \$500 pool).
   2. /apply            apply; in the wallet field paste a testnet address (me1...), for example ${ME_LIVE_RECIPIENT:-your own}.
                        Income under \$300 a month and at least one month behind. Ask for NO MORE than the treasury can pay.
   3. /charity          sign in; approve the case if it is over the review threshold (\$200); press "Verify identity" on it.
   4. The payout agent running in this terminal pays within a few seconds. Watch for the PAID line.
   5. /track/<your donor token> and the case page show the log records; with the chain rail the reference is a transaction hash
      you can look up at the testnet REST node: /cosmos/tx/v1beta1/txs/<hash>.
 Stop with Ctrl-C (everything shuts down; the database you gave it keeps the cases).
================================================================================================

EOF
wait
