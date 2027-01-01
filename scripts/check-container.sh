#!/bin/sh
# Runs the example bridge as its Compose file says, and the checker next to it.
set -eu
cd "$(dirname "$0")/.."
work=$(mktemp -d)
chmod 755 "$work"
env=bridges/example/bridge.env
[ ! -e "$env" ] || { echo "$env exists already"; exit 1; }
compose() { docker compose -p bridge-check -f bridges/example/compose.example.yml "$@"; }
trap 'compose down -t 1 >/dev/null 2>&1; rm -rf "$work" "$env"' EXIT
secret=$(openssl rand -hex 32)
(umask 077; { echo "BRIDGE_SECRET=$secret"; echo "BRIDGE_KEY=$(openssl rand -hex 32)"; } > "$env")
compose up -d --build
docker build -q -t bridge-checker -f checker/Dockerfile .
compose logs -f --no-color example-bridge > "$work/bridge.log" 2>&1 &
for _ in $(seq 60); do
  grep -q "bridge started" "$work/bridge.log" && break
  sleep 0.5
done
BRIDGE_SECRET=$secret docker run --rm --network bridge-check_bridges -e BRIDGE_SECRET \
  -v "$PWD/checker/answers.example.json:/answers.json:ro" -v "$work:/log:ro" \
  bridge-checker --url http://example-bridge:8192 --answers /answers.json --wrong-answers --log-file /log/bridge.log
grep -q "session finished" "$work/bridge.log" # the log was really there
