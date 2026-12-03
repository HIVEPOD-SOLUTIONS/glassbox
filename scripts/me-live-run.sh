#!/usr/bin/env bash
# The part of scripts/me-live-demo.sh that runs inside the local stack (scripts/with-stack.sh): the stack is up,
# seeded, and its gateway and anchor point at the ME testnet. Do not run this directly.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
die() { echo "me-live-run.sh: $*" >&2; exit 2; }
[ "${ME_CHAIN_ID:-}" != me-chain ] && [ "${ME_EXPECT_CHAIN_ID:-}" != me-chain ] || die "refusing to run against the ME mainnet (me-chain): this script uses throwaway testnet keys"
: "${CHAINCTL:?}" "${SEED_FILE:?}" "${ME_LIVE_ADMIN_KEY_FILE:?}" "${ME_LIVE_AGENT_ADDR:?}" "${ME_LIVE_RECIPIENT:?}"
R="${ME_REST_URL%/}"
smart() { printf '%s' "$2" | base64 -w0 | tr '+/' '-_' | xargs -I{} curl -fsS -m 8 --retry 12 --retry-all-errors --retry-delay 1 "$R/cosmwasm/wasm/v1/contract/$1/smart/{}"; }
bal() { curl -fsS -m 8 --retry 12 --retry-all-errors --retry-delay 1 "$R/cosmos/bank/v1beta1/balances/$1" | jq -r --arg d "$ME_FEE_DENOM" '([.balances[]|select(.denom==$d)|.amount|tonumber]|add) // 0'; }
step() { echo; echo "== $*"; }

step "1. register the seed's payout delegation on chain (the gateway pays as the agent account)"
id="$(jq -r .payout.id "$SEED_FILE")"; th="$(jq -r .payout.token_hash "$SEED_FILE")"
if smart "$ME_DELEGATIONS_CONTRACT" "{\"get\":{\"id\":\"$id\"}}" >/dev/null 2>&1; then
  echo "   $id is already registered"
else
  # The signed grant's own expiry: chainsync compares the chain with the log record and alerts on any difference (expires included).
  exp="$(jq -r .payout.expires_at "$SEED_FILE")"
  # Caps mirror the seed: $250 per payment, $5000 per week, in cents.
  ME_ADMIN_KEY_HEX="$(cat "$ME_LIVE_ADMIN_KEY_FILE")" "$CHAINCTL" register-delegation --id "$id" --agent-address "$ME_LIVE_AGENT_ADDR" \
    --token-hash "$th" --per-tx-cents 25000 --per-period-cents 500000 --period-secs 604800 --expires "$exp" --yes
fi

step "2. the demo: apply, decide, pay through the chain treasury"
before_t="$(smart "$ME_TREASURY_CONTRACT" '{"balance":{}}' | jq -r .data.amount)"; before_r="$(bal "$ME_LIVE_RECIPIENT")"
py="${PYTHON:-}"; [ -n "$py" ] || { [ -x "$root/.venv/bin/python" ] && py="$root/.venv/bin/python" || py=python; }
(cd "$root/agents" && "$py" -m glassbox_agents.demo) | tee "$(dirname "$SEED_FILE")/demo.out"
case_id="$(grep -o 'case_[A-Za-z0-9]*' "$(dirname "$SEED_FILE")/demo.out" | head -1)"
[ -n "$case_id" ] || { echo "no case id in the demo output" >&2; exit 1; }

step "3. what the chain says about $case_id"
p="$(smart "$ME_TREASURY_CONTRACT" "{\"payout\":{\"case_id\":\"$case_id\"}}")"; echo "   treasury payout record: $(jq -c .data <<<"$p")"
[ "$(jq -r .data <<<"$p")" != null ] || { echo "the treasury has no payout for $case_id" >&2; exit 1; }
after_t="$(smart "$ME_TREASURY_CONTRACT" '{"balance":{}}' | jq -r .data.amount)"; after_r="$(bal "$ME_LIVE_RECIPIENT")"
echo "   treasury: $before_t -> $after_t   recipient $ME_LIVE_RECIPIENT: $before_r -> $after_r"
paid=$(( before_t - after_t ))
[ "$paid" -gt 0 ] && [ $(( after_r - before_r )) -ge "$paid" ] || { echo "the treasury and recipient balances do not agree with a payout" >&2; exit 1; }

step "4. wait for the anchor service to write a checkpoint to the anchor contract"
for _ in $(seq 1 90); do
  a="$(smart "$ME_ANCHOR_CONTRACT" '{"latest":{"log_id":"glassbox"}}' 2>/dev/null || true)"
  if [ -n "$a" ] && [ "$(jq -r '.data // empty | .size // empty' <<<"$a" 2>/dev/null)" != "" ]; then echo "   anchored on chain: $(jq -c .data <<<"$a")"; break; fi
  sleep 2
done
[ -n "${a:-}" ] && [ "$(jq -r '.data // empty | .size // empty' <<<"$a" 2>/dev/null)" != "" ] || { echo "no checkpoint reached the anchor contract within 180s; see the anchor's output" >&2; exit 1; }
cp="$(curl -fsS "$LOG_URL/checkpoint")"; echo "   local log checkpoint: size $(jq -r .size <<<"$cp"), root $(jq -r .root <<<"$cp")"
echo; echo "LIVE DEMO PASSED: a case was decided by the signed rule, paid by the chain treasury, and the log was anchored on chain."
