#!/usr/bin/env bash
# Thin wrapper around `chainctl deploy` for the ME Hub testnet (see docs/me-testnet.md).
#
#   scripts/me-testnet.sh dry-run            preflight + build and sign everything, send nothing
#   scripts/me-testnet.sh simulate           preflight + ask the node for gas estimates, send nothing
#   scripts/me-testnet.sh deploy --yes       store and instantiate the three contracts (spends testnet funds)
#
# It does nothing unless every required variable is set, and `deploy` does nothing unless --yes is passed
# on the command line, by you, for this run. Nothing has been run against the live chain by the author.
# It never prints key material. Production keys belong in KMS (docs/kms.md), not in these variables.
set -euo pipefail

die() { echo "me-testnet.sh: $*" >&2; exit 2; }

mode="${1:-}"; [ $# -gt 0 ] && shift
case "$mode" in dry-run|simulate|deploy) ;; *) die "usage: $0 dry-run | simulate | deploy --yes" ;; esac

# No defaults: every one of these depends on the chain or is your explicit confirmation.
for v in ME_REST_URL ME_CHAIN_ID ME_BECH32_PREFIX ME_FEE_DENOM ME_EXPECT_CHAIN_ID DEPLOY_CONFIG; do
  [ -n "${!v:-}" ] || die "$v is required (no default)"
done
if [ -n "${ME_DEPLOYER_KMS_KEY:-}" ] && [ -n "${ME_DEPLOYER_KEY_HEX:-}" ]; then
  die "ME_DEPLOYER_KMS_KEY and ME_DEPLOYER_KEY_HEX are both set: use only one"
fi
[ -n "${ME_DEPLOYER_KMS_KEY:-}" ] || [ -n "${ME_DEPLOYER_KEY_HEX:-}" ] || die "set ME_DEPLOYER_KMS_KEY (production) or ME_DEPLOYER_KEY_HEX (a throwaway testnet key)"
[ "${ME_CHAIN_ID:-}" != me-chain ] && [ "${ME_EXPECT_CHAIN_ID:-}" != me-chain ] || die "refusing to run against the ME mainnet (me-chain): this script uses throwaway testnet keys"
[ "$ME_CHAIN_ID" = "$ME_EXPECT_CHAIN_ID" ] || die "ME_CHAIN_ID ($ME_CHAIN_ID) differs from ME_EXPECT_CHAIN_ID ($ME_EXPECT_CHAIN_ID)"
[ -f "$DEPLOY_CONFIG" ] || die "DEPLOY_CONFIG=$DEPLOY_CONFIG is not a file"

yes=0; extra=()
for a in "$@"; do
  case "$a" in
    --yes) yes=1 ;;
    --dry-run|--simulate) die "do not pass $a: use the dry-run / simulate subcommands" ;;
    *) extra+=("$a") ;;
  esac
done
case "$mode" in
  deploy)  [ "$yes" = 1 ] || die "deploy spends funds on $ME_CHAIN_ID: pass --yes explicitly (run dry-run first)"; flag="--yes" ;;
  dry-run) [ "$yes" = 0 ] || die "--yes makes no sense with dry-run"; flag="--dry-run" ;;
  simulate) [ "$yes" = 0 ] || die "--yes makes no sense with simulate"; flag="--simulate" ;;
esac

cd "$(dirname "$0")/../lib"
exec go run ./chain/cmd/chainctl deploy --expect-chain-id "$ME_EXPECT_CHAIN_ID" --config "$DEPLOY_CONFIG" \
  --out "${DEPLOYMENT_OUT:-deployment.json}" "$flag" ${extra[@]+"${extra[@]}"}
