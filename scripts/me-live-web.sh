#!/usr/bin/env bash
# Bring the whole app up for testing in the browser, with the payout going through your ME testnet deployment.
#
#   scripts/me-live-web.sh sim           the same stack and website on the simulated rail: nothing on chain, no funds spent
#   scripts/me-live-web.sh check         read-only: verifies the deployment, keys, balances and treasury funds
#   scripts/me-live-web.sh run --yes     the chain rail: registers the payout delegation, then pays real testnet funds as you click
#   add --reset-db to sim or run to empty the database first (asks you to type its name; see reset_db below)
#   add --passkeys for passkey sign-in (alongside the shared token), and --mobile-sim to pay through the simulated mobile-money provider
#
# Needs DATABASE_URL (an EMPTY Postgres database), Node 18+, Go, curl, jq, and for the chain rail the same inputs as
# scripts/me-live-demo.sh (read its header). Stays running until Ctrl-C. Not run by its author.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
die() { echo "me-live-web.sh: $*" >&2; exit 2; }
[ "${ME_CHAIN_ID:-}" != me-chain ] && [ "${ME_EXPECT_CHAIN_ID:-}" != me-chain ] || die "refusing to run against the ME mainnet (me-chain): this script uses throwaway testnet keys"
mode="${1:-}"

# --reset-db (anywhere after the mode): the stack wants an EMPTY database, so drop and recreate the public (and drizzle) schema first.
# DESTRUCTIVE and irreversible: it removes every table in DATABASE_URL's database. It prints the host and database and waits for you to type
# the database name before doing anything. Never use it on a database you want to keep.
# It also refuses unless the database host in DATABASE_URL is loopback (localhost, 127.0.0.1, ::1); set ALLOW_REMOTE_RESET=1 to reset a remote database.
reset_db() {
  : "${DATABASE_URL:?--reset-db needs DATABASE_URL}"; command -v psql >/dev/null || { echo "psql not found" >&2; exit 2; }
  if [ "${ALLOW_REMOTE_RESET:-}" != 1 ]; then
    local hostpart="${DATABASE_URL#*://}"; hostpart="${hostpart%%[/?]*}"; hostpart="${hostpart##*@}"
    case "$hostpart" in \[*) hostpart="${hostpart%%]*}"; hostpart="${hostpart#[}" ;; *) hostpart="${hostpart%%:*}" ;; esac
    case "$hostpart" in localhost|127.0.0.1|::1) ;; *) die "--reset-db refuses a database host that is not loopback (got '${hostpart:-none}'): set ALLOW_REMOTE_RESET=1 to reset a remote database" ;; esac
    case "$DATABASE_URL" in *host=*) die "--reset-db refuses a DATABASE_URL with a host= parameter: set ALLOW_REMOTE_RESET=1 to reset it anyway" ;; esac
  fi
  local info; info="$(psql "$DATABASE_URL" -Atc "select current_database() || ' on ' || coalesce(inet_server_addr()::text, 'a local socket') || ' (' || (select count(*) from pg_tables where schemaname not in ('pg_catalog','information_schema')) || ' tables)'")"
  echo "--reset-db will DROP EVERYTHING in: $info" >&2
  local db="${info%% on *}" typed; read -r -p "type the database name ($db) to confirm: " typed
  [ "$typed" = "$db" ] || { echo "not confirmed; nothing changed" >&2; exit 2; }
  psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -q <<SQL
BEGIN;
DROP SCHEMA IF EXISTS drizzle CASCADE;
DROP SCHEMA public CASCADE;
CREATE SCHEMA public;
GRANT USAGE, CREATE ON SCHEMA public TO PUBLIC;
GRANT ALL ON SCHEMA public TO CURRENT_USER;
COMMIT;
SQL
  echo "database reset" >&2
}
# --passkeys: staff may sign in with a passkey (STAFF_AUTH=both: the shared token still works, so you can enrol one from the dashboard).
#   WebAuthn needs a real authenticator (a platform key, a security key, or a browser's virtual authenticator); the relying party is localhost.
# --mobile-sim: pay through the simulated mobile-money provider (PAYOUT_RAIL=simulated-async; it pays in US dollars) instead of the plain
#   simulated rail, so a payout is first "waiting for the provider" and then paid, and the dashboard's Details panel shows the attempt.
args=(); reset=0; passkeys=0; mobile=0
for a in "$@"; do case "$a" in --reset-db) reset=1 ;; --passkeys) passkeys=1 ;; --mobile-sim) mobile=1 ;; *) args+=("$a") ;; esac; done
if [ "$passkeys" = 1 ]; then export STAFF_AUTH=both WEBAUTHN_RP_ID=localhost WEBAUTHN_RP_NAME="Glassbox local" WEBAUTHN_ORIGINS="http://localhost:${WEB_PORT:-3000}"; fi
if [ "$mobile" = 1 ]; then
  export PAYOUT_RAIL=simulated-async CHAIN_PAYOUTS=0 PAYOUT_FX_AS_OF="$(date -u +%Y-%m-%dT%H:%M:%SZ)" PAYOUT_FX_RATES='{"KES":"129.50"}' \
    PAYOUT_ROUTES='[{"prefix":"+254","provider":"simulated-async","currency":"KES","network":"SIM"}]'
fi
set -- ${args[@]+"${args[@]}"}; mode="${1:-}"
# --reset-db drops the whole database, so a run that would be refused (no --yes) must not drop it first.
if [ "$reset" = 1 ] && [ "$mode" = run ]; then case " $* " in *" --yes "*) ;; *) echo "--reset-db with run needs --yes too; nothing changed" >&2; exit 2 ;; esac; fi
if [ "$reset" = 1 ] && { [ "$mode" = sim ] || [ "$mode" = run ]; }; then reset_db; fi
case "$mode" in
  check) shift; exec "$root/scripts/me-live-demo.sh" check "$@" ;;
  run)   shift; export ME_LIVE_INNER="$root/scripts/me-live-web-run.sh"; exec "$root/scripts/me-live-demo.sh" run "$@" ;;
  sim)   : "${DATABASE_URL:?set DATABASE_URL to an empty Postgres database}"
         export ME_LIVE_SIM=1 CHAIN_PAYOUTS="${CHAIN_PAYOUTS:-1}" LOG_ATTESTED_TOKEN="${LOG_ATTESTED_TOKEN:-dev-attested}"
         exec "$root/scripts/with-stack.sh" "$root/scripts/me-live-web-run.sh" ;;
  *) echo "usage: $0 sim [--passkeys] [--mobile-sim] | check | run --yes [--passkeys]" >&2; exit 2 ;;
esac
