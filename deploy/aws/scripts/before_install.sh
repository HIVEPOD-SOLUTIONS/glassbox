#!/usr/bin/env bash
# CodeDeploy BeforeInstall (runs as root, on the server). Refuse early, and say what is wrong, when the server is not ready
# for a deployment: the same checks the GitHub workflow makes before it touches anything.
set -euo pipefail

DIR=/home/ubuntu/glassbox
ENVF="$DIR/.env.vm"
echo "=== Deployment started: $(date -u '+%Y-%m-%d %H:%M:%S UTC') ==="

mkdir -p "$DIR"
chown ubuntu:ubuntu "$DIR"

if [ ! -f "$ENVF" ]; then
  echo "ERROR: missing $ENVF (copy deploy/vm.env.example there and fill it in)"
  exit 1
fi

# An empty DOMAIN makes Caddy crash-loop; missing WebAuthn settings make the API crash-loop.
missing=""
for k in DOMAIN DATABASE_URL INTERNAL_TOKEN CORS_ORIGIN STAFF_AUTH; do
  grep -qE "^$k=.+" "$ENVF" || missing="$missing $k"
done
if grep -qE '^STAFF_AUTH=(passkey|both)' "$ENVF"; then
  for k in WEBAUTHN_RP_ID WEBAUTHN_ORIGINS; do
    grep -qE "^$k=.+" "$ENVF" || missing="$missing $k"
  done
fi
# Every service needs a signing key: either the demo switch or real keys.
if ! grep -qE '^GLASSBOX_DEV_KEYS=1$' "$ENVF" && ! grep -qE '^GLASSBOX_(KEY_PROVIDER|LOG_KEY)=.+' "$ENVF"; then
  missing="$missing GLASSBOX_DEV_KEYS(=1, exactly)"
fi
if grep -q $'\r' "$ENVF"; then
  missing="$missing (the file has Windows line endings: run sed -i 's/\\r\$//' $ENVF)"
fi
if [ -n "$missing" ]; then
  echo "ERROR: $ENVF has no value for:$missing"
  echo "Rebuild it from deploy/vm.env.example, not from a local .env."
  exit 1
fi

if ! command -v docker >/dev/null 2>&1 || ! docker compose version >/dev/null 2>&1; then
  echo "ERROR: Docker with the compose plugin is not installed on this server"
  exit 1
fi

# The server pulls its images from ECR with the instance role, so it needs the AWS CLI. Ubuntu images do not ship it.
if ! command -v aws >/dev/null 2>&1; then
  echo "Installing the AWS CLI..."
  apt-get update -y >/dev/null
  apt-get install -y unzip curl >/dev/null
  arch="$(uname -m)"
  tmp="$(mktemp -d)"
  curl -fsSL "https://awscli.amazonaws.com/awscli-exe-linux-$arch.zip" -o "$tmp/awscliv2.zip"
  unzip -q "$tmp/awscliv2.zip" -d "$tmp"
  "$tmp/aws/install" --update
  rm -rf "$tmp"
fi
aws --version
