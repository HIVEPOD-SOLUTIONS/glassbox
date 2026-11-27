#!/usr/bin/env bash
# Run the Playwright suite against a real local stack: the four Go services on ports 9080-9083
# (so it never touches a stack you already have running), the agent demo to give the log something
# to verify, and the built web app. Needs the Chrome the machine already has; nothing is downloaded.
#
#   DATABASE_URL=postgres://user:pass@127.0.0.1:5432/e2e?sslmode=disable PYTHON=.venv/bin/python scripts/e2e.sh
#
# DATABASE_URL must point at an empty database. Extra arguments go to `playwright test`.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
: "${DATABASE_URL:?set DATABASE_URL to an empty Postgres database}"
export LOG_ADDR=:9081 API_ADDR=:9080 GATEWAY_ADDR=:9082 ANCHOR_ADDR=:9083
export LOG_URL=http://localhost:9081 API_URL=http://localhost:9080 GATEWAY_URL=http://localhost:9082
# Anchor often, so the anchor covering the demo's records exists by the time the browser looks for it.
export ANCHOR_EVERY_SECONDS=3
# Ask applicants for an optional wallet address, as a chain-paying deployment does.
export CHAIN_PAYOUTS=1
# Staff sign in by shared token or by passkey (the passkey spec uses Chrome's virtual authenticator).
# The origin a passkey is bound to is the one the browser sees: the web app.
export STAFF_AUTH=both WEBAUTHN_RP_ID=localhost WEBAUTHN_RP_NAME="Glassbox e2e" WEBAUTHN_ORIGINS="http://localhost:${E2E_WEB_PORT:-3100}"
# The attestation spec uses a SYNTHETIC enclave. The API and the web app trust the committed TEST root
# only because this variable says so (never in production: both refuse it when GLASSBOX_ENV=production).
export ATTEST_TEST_ROOT_PEM="$(cat "$root/lib/attest/attesttest/testroot.crt")"
# The log appends an aws-nitro receipt only from the API, which checks the document (docs/attestation.md).
export LOG_ATTESTED_TOKEN=e2e-attested-token
exec "$root/scripts/with-stack.sh" "$root/scripts/e2e-run.sh" "$@"
