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
exec "$root/scripts/with-stack.sh" "$root/scripts/e2e-run.sh" "$@"
