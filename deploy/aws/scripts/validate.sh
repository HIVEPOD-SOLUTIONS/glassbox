#!/usr/bin/env bash
# CodeDeploy ValidateService (runs as ubuntu): the deployment only counts as good when the services answer through Caddy.
# A failure here fails the deployment, and CodeDeploy then rolls back to the previous bundle (and so the previous images).
set -euo pipefail

export HOME=/home/ubuntu
cd "$HOME/glassbox"
set -a
# shellcheck disable=SC1091
. ./deploy.env
set +a
DOMAIN="$(grep -E '^DOMAIN=' .env.vm | head -1 | cut -d= -f2-)"
export DOMAIN
COMPOSE="docker compose -f docker-compose.cd.yml --env-file .env.vm"

echo "Waiting for the API to answer through Caddy (max 2 min)..."
for i in $(seq 1 24); do
  if curl -fsS --connect-timeout 5 --max-time 8 "https://api.${DOMAIN}/healthz" >/dev/null 2>&1; then
    echo "API healthy after $((i * 5))s"
    break
  fi
  if [ "$i" -eq 24 ]; then
    echo "ERROR: API did not become healthy in 120s"
    # Caddy is left out: public scanners fill its log and hide the services' own errors.
    $COMPOSE ps
    $COMPOSE logs --no-color --tail 25 log api gateway anchor web
    exit 1
  fi
  sleep 5
done

for url in "https://${DOMAIN}/" "https://api.${DOMAIN}/healthz" "https://log.${DOMAIN}/healthz"; do
  if curl -fsS --connect-timeout 5 --max-time 10 "$url" >/dev/null; then
    echo "OK   $url"
  else
    echo "FAIL $url"
    $COMPOSE logs --no-color --tail 25 log api gateway anchor web
    exit 1
  fi
done
echo "All services healthy. Tag $TAG. $(date -u '+%Y-%m-%d %H:%M:%S UTC')"
