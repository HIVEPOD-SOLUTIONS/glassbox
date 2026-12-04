#!/usr/bin/env bash
# Runs inside scripts/with-stack.sh (the stack is up and seeded). See scripts/e2e.sh.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
py="${PYTHON:-python}"
web_port="${E2E_WEB_PORT:-3100}"
work="$(mktemp -d)"
web=""
cleanup() { [ -z "$web" ] || kill "$web" 2>/dev/null || true; rm -rf "$work"; }
trap cleanup EXIT

# Something for the browser to verify: a donation, a decided case, a payout, a blocked attack, anchors.
(cd "$root/agents" && "$py" -m glassbox_agents.demo) | tee "$work/demo.out"
# Synthetic hardware attestation for the Models page: an attested model, a wrong-image model, an unattested one.
(cd "$root/lib" && go run ./attest/cmd/attestdemo) | tee -a "$work/demo.out"
E2E_TRACK_PATH="$(grep -o '/track/[^ ]*' "$work/demo.out" | tail -1)"
export E2E_TRACK_PATH

# The tests expect an anchor over the donor's chain; wait for the anchor service to write one.
covered=""
for _ in $(seq 1 90); do
  if curl -fs "$API_URL$E2E_TRACK_PATH" | python3 -c 'import json, sys; sys.exit(0 if json.load(sys.stdin).get("anchor") else 1)'; then covered=yes; break; fi
  sleep 1
done
[ -n "$covered" ] || { echo "no anchor covered the demo's records within 90s" >&2; exit 1; }

cd "$root/web"
# The browser-facing URLs are baked in at build time.
export NEXT_PUBLIC_API_URL="$API_URL" NEXT_PUBLIC_LOG_URL="$LOG_URL" NEXT_PUBLIC_ANCHOR_URL="http://localhost:${ANCHOR_ADDR##*:}"
npm run build
# The production build is served over plain http://localhost here, where WebKit refuses to store the Secure staff cookies.
export STAFF_COOKIE_SECURE=0
# Launch next directly: going through npx would leave the server running when the wrapper is killed.
"$root/web/node_modules/.bin/next" start -p "$web_port" >"$work/web.out" 2>&1 &
web=$!
for _ in $(seq 1 60); do curl -fs "http://localhost:$web_port/" >/dev/null 2>&1 && break; sleep 1; done
curl -fs "http://localhost:$web_port/" >/dev/null || { tail -20 "$work/web.out" >&2; echo "web did not start" >&2; exit 1; }

E2E_WEB_URL="http://localhost:$web_port" E2E_STAFF_TOKEN="${STAFF_TOKEN:-dev-staff-token}" npx playwright test "$@"
