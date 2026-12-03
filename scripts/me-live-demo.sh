#!/usr/bin/env bash
# Run the whole demo against a deployment on the ME Hub testnet: the gateway pays a case through the
# treasury contract and the anchor service writes a checkpoint to the anchor contract, both on chain.
# Everything else (log, API, gateway, anchor, Postgres) is local, on dev keys, as in scripts/with-stack.sh.
#
#   scripts/me-live-demo.sh check        read-only: verifies the deployment, keys, balances and treasury funds
#   scripts/me-live-demo.sh run --yes    registers the demo's delegation on chain, pays a case, anchors, verifies
#
# `run` SPENDS testnet funds from the keys in ME_KEYS_DIR and refuses without an explicit --yes. Nothing here
# has been run by its author: `check` is the first thing to run, and it sends nothing.
#
# Needs: lib/deployment.json from `chainctl deploy`; <ME_KEYS_DIR>/{admin,agent,operator}.hex (throwaway testnet
# keys, 64 hex characters, never printed here); curl, jq, go; for `run`, DATABASE_URL=an EMPTY Postgres database.
# The deployment must have been made with the DEV log and rules keys (GLASSBOX_DEV_KEYS), because the local
# stack signs with them: the contracts only accept checkpoints and approvals from the keys they were deployed with.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
die() { echo "me-live-demo.sh: $*" >&2; exit 2; }

mode="${1:-}"; [ $# -gt 0 ] && shift
case "$mode" in check|run) ;; *) die "usage: $0 check | run --yes" ;; esac
yes=0; for a in "$@"; do [ "$a" = "--yes" ] && yes=1 || die "unknown argument $a"; done
[ "$mode" = run ] && [ "$yes" = 1 ] || [ "$mode" = check ] || die "run spends testnet funds: pass --yes"

[ "${ME_CHAIN_ID:-}" != me-chain ] && [ "${ME_EXPECT_CHAIN_ID:-}" != me-chain ] || die "refusing to run against the ME mainnet (me-chain): this script uses throwaway testnet keys"
for c in curl jq go; do command -v "$c" >/dev/null || die "$c not found on PATH"; done
for v in ME_REST_URL ME_CHAIN_ID ME_EXPECT_CHAIN_ID; do [ -n "${!v:-}" ] || die "$v is required (no default)"; done
[ "$ME_CHAIN_ID" = "$ME_EXPECT_CHAIN_ID" ] || die "ME_CHAIN_ID ($ME_CHAIN_ID) differs from ME_EXPECT_CHAIN_ID ($ME_EXPECT_CHAIN_ID)"
dep="${ME_DEPLOYMENT:-$root/lib/deployment.json}"; keys="${ME_KEYS_DIR:-$HOME/.glassbox-testnet}"
[ -f "$dep" ] || die "$dep not found (run chainctl deploy first)"
[ "$(jq -r .complete "$dep")" = true ] || die "$dep is not a complete deployment"
for k in admin agent operator; do [ -f "$keys/$k.hex" ] || die "$keys/$k.hex not found"; done

# Gas and fee for every ordinary transaction: the testnet charges 100 gas per byte and refuses fees under 10000 umec.
export ME_BECH32_PREFIX="${ME_BECH32_PREFIX:-me}" ME_FEE_DENOM="${ME_FEE_DENOM:-umec}" ME_GAS_LIMIT="${ME_GAS_LIMIT:-600000}" ME_FEE_AMOUNT="${ME_FEE_AMOUNT:-12000}"
owed="${DEMO_OWED:-40}"   # US dollars; the treasury holds umec at units_per_cent per cent, so keep this small

tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
(cd "$root/lib" && go build -o "$tmp/chainctl" ./chain/cmd/chainctl)
addr() { ME_DEPLOYER_KEY_HEX="$(cat "$keys/$1.hex")" "$tmp/chainctl" address; }
admin_addr="$(addr admin)"; agent_addr="$(addr agent)"; operator_addr="$(addr operator)"
anchor="$(jq -r .contracts.anchor.address "$dep")"; deleg="$(jq -r .contracts.delegations.address "$dep")"; treasury="$(jq -r .contracts.treasury.address "$dep")"
recipient="${DEMO_PAYOUT_ADDRESS:-$admin_addr}"   # where the demo's payout goes: an address you control, so you can see it arrive

R="${ME_REST_URL%/}"
smart() { printf '%s' "$2" | base64 -w0 | tr '+/' '-_' | xargs -I{} curl -fsS -m 8 --retry 12 --retry-all-errors --retry-delay 1 "$R/cosmwasm/wasm/v1/contract/$1/smart/{}"; }
bal() { curl -fsS -m 8 --retry 12 --retry-all-errors --retry-delay 1 "$R/cosmos/bank/v1beta1/balances/$1" | jq -r --arg d "$ME_FEE_DENOM" '([.balances[]|select(.denom==$d)|.amount|tonumber]|add) // 0'; }
fail=0; ok() { echo "  ok    $*"; }; bad() { echo "  FAIL  $*"; fail=1; }

echo "CHECK (read-only)"
net="$(curl -fsS -m 8 --retry 12 --retry-all-errors --retry-delay 1 "$R/cosmos/base/tendermint/v1beta1/node_info" | jq -r .default_node_info.network)"
[ "$net" = "$ME_EXPECT_CHAIN_ID" ] && ok "node reports chain $net" || bad "node reports $net, expected $ME_EXPECT_CHAIN_ID"
# The code LIST carries each code's hash without its bytes; /code/<id> returns the whole wasm (200 to 400 KB), which the testnet
# Hub often cannot deliver inside a short timeout, so the check used to fail on a slow node for no good reason.
codes="$(curl -fsS -m 10 --retry 12 --retry-all-errors --retry-delay 1 "$R/cosmwasm/wasm/v1/code?pagination.limit=500&pagination.reverse=true")" || { bad "could not list the stored codes"; codes='{}'; }
for n in anchor delegations treasury; do
  id="$(jq -r ".contracts.$n.code_id" "$dep")"; want="$(jq -r ".contracts.$n.wasm_sha256" "$dep")"
  got="$(jq -r --arg id "$id" '.code_infos[] | select(.code_id==$id) | .data_hash' <<<"$codes" 2>/dev/null | tr 'A-F' 'a-f')"
  [ "$got" = "$want" ] && ok "$n code $id hash matches the deployment record" || bad "$n code $id hash $got != $want"
done
smart "$deleg" '{"config":{}}' | jq -e --arg a "$admin_addr" '.data.admins | index($a)' >/dev/null && ok "admin $admin_addr administers the delegations contract" || bad "$admin_addr does not administer the delegations contract"
cfg="$(smart "$treasury" '{"config":{}}')"
units="$(jq -r .data.units_per_cent <<<"$cfg")"; paused="$(jq -r .data.paused <<<"$cfg")"
[ "$paused" = false ] && ok "treasury is not paused" || bad "treasury is paused"
need=$(( owed * 100 * units )); have="$(smart "$treasury" '{"balance":{}}' | jq -r .data.amount)"
[ "$have" -ge "$need" ] && ok "treasury holds $have $ME_FEE_DENOM, the demo pays \$$owed = $need" || bad "treasury holds $have $ME_FEE_DENOM but the demo pays \$$owed = $need: deposit more (chainctl treasury deposit) or lower DEMO_OWED"
for who in admin:"$admin_addr":100000 agent:"$agent_addr":100000 operator:"$operator_addr":500000; do
  IFS=: read -r name a min <<<"$who"; b="$(bal "$a")"
  [ "$b" -ge "$min" ] && ok "$name $a holds $b" || bad "$name $a holds $b, needs at least $min for fees: fund it from the faucet"
done
echo "  plan  pay \$$owed ($need $ME_FEE_DENOM) from the treasury to $recipient; register the seed's payout delegation for $agent_addr; anchor to $anchor"
echo "  fees  every transaction: gas $ME_GAS_LIMIT, fee $ME_FEE_AMOUNT $ME_FEE_DENOM (about 3 to 5 transactions in all)"
[ "$fail" = 0 ] || die "check failed: nothing was sent"
[ "$mode" = check ] && { echo "check passed; run: $0 run --yes   (DATABASE_URL must point at an empty Postgres database)"; exit 0; }

: "${DATABASE_URL:?set DATABASE_URL to an empty Postgres database}"
# The services read these; the keys are exported into this process only and never printed.
export PAYOUT_RAIL=me ANCHOR_CHAIN=me CHAIN_PAYOUTS=1
export ME_TREASURY_CONTRACT="$treasury" ME_ANCHOR_CONTRACT="$anchor" ME_DELEGATIONS_CONTRACT="$deleg"
# The multisig that holds the treasury's admin powers, when the deployment has one: the dashboard then shows who holds what and builds multisig commands.
multisig="$(jq -r '.contracts.multisig.address // empty' "$dep")"; [ -n "$multisig" ] && export ME_MULTISIG_CONTRACT="$multisig"
export ME_AGENT_KEY_HEX="$(cat "$keys/agent.hex")" ME_OPERATOR_KEY_HEX="$(cat "$keys/operator.hex")"
export ME_LIVE_ADMIN_KEY_FILE="$keys/admin.hex" ME_LIVE_AGENT_ADDR="$agent_addr" ME_LIVE_RECIPIENT="$recipient"
# The browser version also serves the dashboard's treasury controls (docs/treasury-controls.md): the API signs as the treasury administrator,
# which on this deployment is the admin key, and a second administrator (stf_admin2) is added so one can request and the other approve.
if [ -n "${ME_LIVE_INNER:-}" ]; then
  # The dashboard's treasury controls sign as the admin key, which only works while that key IS the treasury's admin. Once the
  # admin role has been handed to a multisig (docs/me-testnet.md, "Admin handover to a multisig"), a transaction from this key
  # would be refused on chain, so the controls are left read-only instead of offering buttons that cannot work.
  cur_admin=""; for _ in 1 2 3 4; do cur_admin="$(smart "$treasury" '{"config":{}}' 2>/dev/null | jq -r '.data.admin // empty' 2>/dev/null)" || cur_admin=""; [ -n "$cur_admin" ] && break; sleep 3; done
  if [ "$cur_admin" = "$admin_addr" ]; then
    export ME_TREASURY_ADMIN_KEY_HEX="$(cat "$keys/admin.hex")" ME_LIVE_EXTRA_ADMIN=1
  else
    echo "note: the treasury's admin is ${cur_admin:-unknown (the Hub did not answer)}, not the demo's admin key: the dashboard's treasury controls are read-only here (use chainctl and the multisig)." >&2
  fi
fi
export CHAINCTL="$tmp/chainctl" DEMO_OWED="$owed" DEMO_PAYOUT_ADDRESS="$recipient"
# ME_LIVE_INNER lets scripts/me-live-web.sh run the browser-driven version of the same stack and chain setup.
exec "$root/scripts/with-stack.sh" "${ME_LIVE_INNER:-$root/scripts/me-live-run.sh}"
