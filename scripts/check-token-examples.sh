#!/bin/sh
# Runs the checker against the token examples in both languages.
set -eu
cd "$(dirname "$0")/.."
work=$(mktemp -d)
pids=
trap 'kill $pids 2>/dev/null || true; rm -rf "$work"' EXIT
export BRIDGE_SECRET=ci-only-secret-0123456789-0123456789
export BRIDGE_KEY=ci-only-key-0123456789-0123456789-0123
go build -o "$work/checker" ./checker
go build -o "$work/token-go" ./examples/token-go
PORT=18301 "$work/token-go" 2> "$work/go.log" & pids="$pids $!"
PORT=18302 python3 -B examples/token-python/bridge.py 2> "$work/python.log" & pids="$pids $!"
for run in go:18301 python:18302; do
  echo "== $run"
  curl -s -o /dev/null --retry 40 --retry-delay 1 --retry-connrefused "http://127.0.0.1:$(echo $run | cut -d: -f2)/v1/services"
  "$work/checker" --url "http://127.0.0.1:$(echo $run | cut -d: -f2)" --answers checker/answers.example.json \
    --no-sessions --log-file "$work/$(echo $run | cut -d: -f1).log"
done
