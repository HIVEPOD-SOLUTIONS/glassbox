#!/usr/bin/env bash
# Runs the NATS cluster from infra/k8s/nats.yaml in Docker and checks it with the real publisher: three
# servers joined with mutual TLS, clients over TLS with a password, a JetStream stream with three copies, and
# the same checks again with one server stopped and then started. It uses the configuration and the image
# straight from the manifest, so it tests what the cluster would run. Needs docker, openssl, python3 (with
# PyYAML) and Go. It makes only temporary containers, a network and volumes, all removed at the end.
#
#   scripts/nats-cluster-check.sh
set -euo pipefail

command -v go >/dev/null 2>&1 || export PATH="$HOME/sdk/go/bin:/usr/local/go/bin:$PATH"
command -v go >/dev/null 2>&1 || { echo "Go is not on the PATH" >&2; exit 1; }

root="$(cd "$(dirname "$0")/.." && pwd)"
work="$(mktemp -d)"
net="gbnats-$$"
pw="$(openssl rand -hex 16)"
stream="GBCLUSTER$$"
names=(nats-0 nats-1 nats-2)
ports=(42231 42232 42233)

cleanup() {
  for n in "${names[@]}"; do docker rm -f "gb-$n-$$" >/dev/null 2>&1 || true; docker volume rm "gb-$n-$$" >/dev/null 2>&1 || true; done
  docker network rm "$net" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

# The configuration and the image come from the manifest.
python3 - "$root/infra/k8s/nats.yaml" "$work" <<'PY'
import sys, yaml
docs = list(yaml.safe_load_all(open(sys.argv[1])))
conf = next(d for d in docs if d["kind"] == "ConfigMap")["data"]["nats.conf"]
sts = next(d for d in docs if d["kind"] == "StatefulSet")
open(sys.argv[2] + "/nats.conf", "w").write(conf)
open(sys.argv[2] + "/image", "w").write(sts["spec"]["template"]["spec"]["containers"][0]["image"])
PY
image="$(cat "$work/image")"

# One certificate for all three servers, for server and client use (the routes use mutual TLS).
mkdir "$work/tls"
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=glassbox-nats-test-ca" -keyout "$work/ca.key" -out "$work/tls/ca.crt" 2>/dev/null
openssl req -newkey rsa:2048 -nodes -subj "/CN=nats" -keyout "$work/tls/tls.key" -out "$work/server.csr" 2>/dev/null
cat > "$work/ext.cnf" <<'EXT'
extendedKeyUsage = serverAuth, clientAuth
subjectAltName = DNS:nats, DNS:nats.glassbox.svc, DNS:nats.glassbox.svc.cluster.local, DNS:nats-headless, DNS:*.nats-headless, DNS:*.nats-headless.glassbox.svc, DNS:*.nats-headless.glassbox.svc.cluster.local, DNS:localhost, IP:127.0.0.1
EXT
openssl x509 -req -in "$work/server.csr" -CA "$work/tls/ca.crt" -CAkey "$work/ca.key" -CAcreateserial -days 2 -extfile "$work/ext.cnf" -out "$work/tls/tls.crt" 2>/dev/null
chmod -R a+rX "$work/tls" "$work/nats.conf"

docker network create "$net" >/dev/null

start() { # index
  local i="$1" n="${names[$1]}"
  docker run -d --name "gb-$n-$$" --hostname "$n" --network "$net" --network-alias "$n.nats-headless" \
    --user 65532:65532 --read-only --cap-drop ALL \
    -e "SERVER_NAME=$n" -e "NATS_PASSWORD=$pw" \
    -v "$work/nats.conf:/etc/nats-config/nats.conf:ro" -v "$work/tls:/etc/nats-tls:ro" -v "gb-$n-$$:/data" \
    -p "127.0.0.1:${ports[$i]}:4222" "$image" --config /etc/nats-config/nats.conf >/dev/null
}
for i in 0 1 2; do
  docker volume create "gb-${names[$i]}-$$" >/dev/null
  docker run --rm -v "gb-${names[$i]}-$$:/data" busybox chown 65532:65532 /data
  start "$i"
done

echo "waiting for three servers to form a cluster..."
for _ in $(seq 1 40); do
  ready=0
  for n in "${names[@]}"; do docker logs "gb-$n-$$" 2>&1 | grep -q "Server is ready" && ready=$((ready+1)); done
  [ "$ready" -eq 3 ] && break
  sleep 1
done
[ "$ready" -eq 3 ] || { for n in "${names[@]}"; do docker logs "gb-$n-$$" 2>&1 | tail -5; done; echo "the servers did not start" >&2; exit 1; }
sleep 4 # let the routes and the JetStream meta group settle

export NATS_TEST_SECURE_URL="tls://glassbox:$pw@127.0.0.1:${ports[0]}" NATS_TEST_CA="$work/tls/ca.crt" NATS_TEST_STREAM="$stream" NATS_TEST_REPLICAS=3
run() {
  echo "== $1"
  local out status=0
  out="$(cd "$root/lib" && go test -count=1 -run TestSecuredClusterOnARealServer -v ./events/ 2>&1)" || status=$?
  echo "$out" | grep -E "^(---|ok|FAIL|panic)|_test.go|^#" || true
  [ "$status" -eq 0 ] || { echo "FAILED: $1" >&2; echo "$out" | tail -20 >&2; exit 1; }
}

run "all three servers up"
echo "stopping nats-1"; docker stop "gb-nats-1-$$" >/dev/null
sleep 3
export NATS_TEST_SECURE_URL="tls://glassbox:$pw@127.0.0.1:${ports[0]}"
run "one server stopped (two of three left)"
echo "starting nats-1 again"; docker start "gb-nats-1-$$" >/dev/null
sleep 8
run "the server is back"

# A server with a certificate from some other CA must not be able to join: the routes use mutual TLS.
echo "== a server with the wrong certificate tries to join"
mkdir "$work/rogue"
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=rogue" -keyout "$work/rogue/tls.key" -out "$work/rogue/tls.crt" -addext "subjectAltName=DNS:nats-9.nats-headless" 2>/dev/null
cp "$work/rogue/tls.crt" "$work/rogue/ca.crt"
chmod -R a+rX "$work/rogue"
docker volume create "gb-rogue-$$" >/dev/null
docker run --rm -v "gb-rogue-$$:/data" busybox chown 65532:65532 /data
docker run -d --name "gb-rogue-$$" --hostname nats-9 --network "$net" --network-alias nats-9.nats-headless --user 65532:65532 --read-only --cap-drop ALL \
  -e SERVER_NAME=nats-9 -e "NATS_PASSWORD=$pw" -v "$work/nats.conf:/etc/nats-config/nats.conf:ro" -v "$work/rogue:/etc/nats-tls:ro" -v "gb-rogue-$$:/data" "$image" --config /etc/nats-config/nats.conf >/dev/null
sleep 10
routes="$(docker run --rm --network "$net" busybox wget -qO- http://nats-0.nats-headless:8222/routez)"
peers="$(echo "$routes" | python3 -c 'import json,sys; print(",".join(sorted({r["remote_name"] for r in json.load(sys.stdin)["routes"]})))')"
docker rm -f "gb-rogue-$$" >/dev/null; docker volume rm "gb-rogue-$$" >/dev/null 2>&1 || true
[ "$peers" = "nats-1,nats-2" ] || { echo "FAILED: nats-0 is connected to [$peers], expected [nats-1,nats-2] (the rogue server joined)" >&2; exit 1; }
echo "nats-0 is connected to only nats-1 and nats-2: the server with the wrong certificate was not admitted"
echo "all checks passed"
