#!/usr/bin/env bash
# The runbox examples (examples/workflows) run for real on the soak host:
# `runbox run -runner hub` with examples/hub/01-two-profiles.yaml (its host
# volumes moved under /var/lib/rbxsoak), under the rbxsoak instance name,
# in a copy of a small Go/Node project (testdata/examples-ws).
#
#   sudo ./examples.sh        (from the bundle dir, after install.sh)
#
# RBXSOAK_BIN=<dir> runs other runbox and runbox-agent binaries (default
# /opt/rbxsoak/bin). Exit 0 only if every example ended as expected and,
# unless soak.sh is running (same container prefix), no sandbox is left.
set -uo pipefail
cd "$(dirname "$0")" || exit 1
here=$(pwd)

bin="${RBXSOAK_BIN:-/opt/rbxsoak/bin}"
rb="$bin/runbox"
export RUNBOX_INSTANCE=rbxsoak RUNBOX_AGENT="$bin/runbox-agent"
export RELEASE_TOKEN=soak-release DEPLOY_KEY=soak-deploy
vol=/var/lib/rbxsoak/volumes/examples
tmp=$(mktemp -d /tmp/rbxsoak-ex.XXXXXX)
mkdir -p "$vol/gomod" "$vol/fixtures" "$tmp/cache" "$tmp/art"
sed "s#/srv/runbox/#$vol/#" examples/hub/01-two-profiles.yaml >"$tmp/hub.yaml"
fails=0

# run NAME WANT ARGS...: one example in a fresh copy of the workspace;
# WANT is a line its log must hold
run() {
  local name="$1" want="$2" ws="$tmp/ws-$1"
  shift 2
  cp -R examples-ws "$ws"
  if (cd "$ws" && "$rb" run -runner hub -config "$tmp/hub.yaml" -cache-dir "$tmp/cache" -artifacts "$tmp/art" \
    "$@" "$here/examples/workflows/$name.yml") >"$tmp/$name.log" 2>&1 && grep -q -- "$want" "$tmp/$name.log"; then
    echo "  ok   $name"
  else
    fails=$((fails + 1))
    echo "  FAIL $name (log: $tmp/$name.log)"
    tail -20 "$tmp/$name.log"
  fi
}

run 01-go-ci "Artifact test-report has been successfully uploaded"
run 02-matrix-release "app-linux-arm64$" -input version=1.2.3 -secret-env RELEASE_TOKEN
run 03-deploy "deploy to https://example.com key=set" -var URL=https://example.com -secret-env DEPLOY_KEY
run 04-nightly "long ok"

if ! pgrep -f 'soak\.sh' >/dev/null; then
  left=$(docker ps -aq --filter name='^rbxsoak-' | wc -l)
  [ "$left" -eq 0 ] || { fails=$((fails + 1)); echo "  FAIL $left sandboxes left"; }
fi
echo "examples: $fails failed (logs: $tmp)"
[ "$fails" -eq 0 ]
