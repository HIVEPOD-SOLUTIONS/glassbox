#!/usr/bin/env bash
# CodeDeploy ApplicationStart (runs as ubuntu): log in to ECR with the instance role, pull this bundle's images, recreate.
set -euo pipefail

export HOME=/home/ubuntu
cd "$HOME/glassbox"

# IMAGE_PREFIX (the ECR registry), TAG (the commit) and AWS_REGION, written by the build.
set -a
# shellcheck disable=SC1091
. ./deploy.env
set +a

DOMAIN="$(grep -E '^DOMAIN=' .env.vm | head -1 | cut -d= -f2-)"
export DOMAIN
COMPOSE="docker compose -f docker-compose.cd.yml --env-file .env.vm"

echo "Deploying tag $TAG from $IMAGE_PREFIX"
aws ecr get-login-password --region "$AWS_REGION" | docker login --username AWS --password-stdin "$IMAGE_PREFIX"
$COMPOSE pull
$COMPOSE up -d --remove-orphans
docker image prune -f >/dev/null
$COMPOSE ps
