#!/usr/bin/env bash
# Bring the whole app up for testing in the browser, with the payout going through your ME testnet deployment.
#
#   scripts/me-live-web.sh sim           the same stack and website on the simulated rail: nothing on chain, no funds spent
#   scripts/me-live-web.sh check         read-only: verifies the deployment, keys, balances and treasury funds
#   scripts/me-live-web.sh run --yes     the chain rail: registers the payout delegation, then pays real testnet funds as you click
#   add --reset-db to sim or run to empty the database first (asks you to type its name; see reset_db below)
#
# Needs DATABASE_URL (an EMPTY Postgres database), Node 18+, Go, curl, jq, and for the chain rail the same inputs as
# scripts/me-live-demo.sh (read its header). Stays running until Ctrl-C. Not run by its author.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
mode="${1:-}"

# --reset-db (anywhere after the mode): the stack wants an EMPTY database, so drop and recreate the public (and drizzle) schema first.
# DESTRUCTIVE and irreversible: it removes every table in DATABASE_URL's database. It prints the host and database and waits for you to type
# the database name before doing anything. Never use it on a database you want to keep.
reset_db() {
  : "${DATABASE_URL:?--reset-db needs DATABASE_URL}"; command -v psql >/dev/null || { echo "psql not found" >&2; exit 2; }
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
args=(); reset=0; for a in "$@"; do if [ "$a" = "--reset-db" ]; then reset=1; else args+=("$a"); fi; done
set -- ${args[@]+"${args[@]}"}; mode="${1:-}"
# --reset-db drops the whole database, so a run that would be refused (no --yes) must not drop it first.
if [ "$reset" = 1 ] && [ "$mode" = run ]; then case " $* " in *" --yes "*) ;; *) echo "--reset-db with run needs --yes too; nothing changed" >&2; exit 2 ;; esac; fi
if [ "$reset" = 1 ] && { [ "$mode" = sim ] || [ "$mode" = run ]; }; then reset_db; fi
case "$mode" in
  check) shift; exec "$root/scripts/me-live-demo.sh" check "$@" ;;
  run)   shift; export ME_LIVE_INNER="$root/scripts/me-live-web-run.sh"; exec "$root/scripts/me-live-demo.sh" run "$@" ;;
  sim)   : "${DATABASE_URL:?set DATABASE_URL to an empty Postgres database}"
         export ME_LIVE_SIM=1 CHAIN_PAYOUTS=1 LOG_ATTESTED_TOKEN="${LOG_ATTESTED_TOKEN:-dev-attested}"
         exec "$root/scripts/with-stack.sh" "$root/scripts/me-live-web-run.sh" ;;
  *) echo "usage: $0 sim | check | run --yes" >&2; exit 2 ;;
esac
