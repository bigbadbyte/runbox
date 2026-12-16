#!/bin/sh
# Verify the shipped systemd units (systemd-analyze verify). The binaries
# are replaced by /bin/true and unknown users/groups or units outside the
# set (docker, sysbox) are ignored: they exist only on a real host.
#
#   scripts/check-units.sh [unit dir]    # default adapters/gha/deploy
set -eu
dir=${1:-"$(dirname "$0")/../adapters/gha/deploy"}
if ! command -v systemd-analyze >/dev/null 2>&1; then
  echo "check-units: systemd-analyze not found, skipped"
  exit 0
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp "$dir"/*.service "$tmp"/
sed -i -E 's#/usr/local/bin/(sandbox-adapter-gha|runbox)( |$)#/bin/true\2#' "$tmp"/*.service
out=$(systemd-analyze verify "$tmp"/*.service 2>&1 |
  grep -v -e 'Unknown user' -e 'Unknown group' -e 'docker\.service' -e 'sysbox\.service' -e 'Failed to prepare filename' || true)
if [ -n "$out" ]; then
  echo "$out"
  exit 1
fi
echo "check-units: $(ls "$dir"/*.service | wc -l) units ok"
