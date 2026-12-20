#!/usr/bin/env bash
# Takes the screenshots in docs/screenshots of the PUBLIC pages of a running Glassbox web app, with headless Chrome.
#
#   scripts/screenshots.sh                                  # every page, from the live site
#   scripts/screenshots.sh http://localhost:3000            # every page, from a local stack (make dev)
#   scripts/screenshots.sh https://glassbox.example.org network ledger   # only these
#
# Public pages only: nothing here signs in, so no staff page, donor account or case is captured. The ledger and network pages show what the log and the
# chain hold at that moment, which is public by design. Needs google-chrome, chromium or brave on the PATH.
# Each page is checked first (it must answer 200, tried three times, so a deploy in progress is not photographed) and each capture has a time limit; a page
# that still fails is reported at the end and the others are kept.
set -uo pipefail
base="${1:-https://glassbox.hivepoddigitalsolutions.tech}"
shift || true
only=("$@")
out="$(cd "$(dirname "$0")/.." && pwd)/docs/screenshots"
chrome="$(command -v google-chrome || command -v chromium || command -v chromium-browser || command -v brave-browser || true)"
[ -n "$chrome" ] || { echo "no Chrome-compatible browser found" >&2; exit 1; }
mkdir -p "$out"
failed=()
shoot() { # name path height budget_ms
  local name="$1" path="$2" h="$3" budget="$4" ok=0
  if [ "${#only[@]}" -gt 0 ] && [[ ! " ${only[*]} " =~ " $name " ]]; then return; fi
  for try in 1 2 3; do
    if [ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 30 "$base$path")" = "200" ]; then ok=1; break; fi
    sleep 8
  done
  if [ "$ok" = 0 ]; then echo "  SKIP  $name ($base$path does not answer 200)"; failed+=("$name"); return; fi
  local tmp="$out/.$name.tmp.png"; rm -f "$tmp"
  # A throwaway profile per capture: with the default one, a headless Chrome left running by an earlier run holds the profile and every later run hands its
  # work to it and fails. -k makes sure a hung browser is killed, not waited for. A file under 40 KB is Chrome's own error page, not the app.
  # The link from some machines to the site drops now and then (SSL handshake failures), so a capture is tried up to three times.
  local captured=0 profile
  for try in 1 2 3; do
    profile="$(mktemp -d)"
    if timeout -k 10 150 "$chrome" --headless=new --disable-gpu --no-sandbox --hide-scrollbars --force-device-scale-factor=1 --user-data-dir="$profile" \
         --window-size="1440,$h" --virtual-time-budget="$budget" --screenshot="$tmp" "$base$path" >/dev/null 2>&1 \
       && [ "$(stat -c %s "$tmp" 2>/dev/null || echo 0)" -gt 40000 ]; then
      captured=1
    fi
    rm -rf "$profile"
    [ "$captured" = 1 ] && break
    rm -f "$tmp"; sleep 5
  done
  if [ "$captured" = 1 ]; then
    mv "$tmp" "$out/$name.png"; echo "  ok    $name.png  $path"
  else
    echo "  FAIL  $name ($path)"; failed+=("$name")
  fi
}
echo "Capturing $base into $out"
shoot home        /                                1000  8000
shoot donate      /donate                          1100  8000
shoot find-help   /find-help                       1000  8000
shoot apply       "/apply?program=emergency-rent"  1100  8000
shoot rules       /rules                           1000  15000
shoot fairness    /fairness                        1000  15000
shoot ledger      /explorer                        1200  20000
shoot verify      /verify                          1000  12000
shoot models      /models                          1000  8000
shoot network     /network                         1400  12000
shoot developers  /developers                      1000  8000
if [ "${#failed[@]}" -gt 0 ]; then echo "Not captured: ${failed[*]}"; exit 1; fi
