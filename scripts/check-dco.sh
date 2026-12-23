#!/bin/sh
# Every commit in the range needs a Signed-off-by line: scripts/check-dco.sh origin/main..HEAD
set -eu
missing=0
for commit in $(git rev-list --no-merges "$1"); do
  if ! git log -1 --format=%B "$commit" | grep -q '^Signed-off-by: .* <.*@.*>$'; then
    echo "not signed off: $(git log -1 --format='%h %s' "$commit")"
    missing=1
  fi
done
[ "$missing" = 0 ] || { echo "Sign off with: git commit -s (see CONTRIBUTING.md)"; exit 1; }
