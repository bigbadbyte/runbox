#!/usr/bin/env bash
# Live end-to-end test of the control plane (RFC 005): a runbox server and
# the host daemon's loop (driver runbox, scaler, hub) running submitted
# workflows in single-use sysbox sandboxes on the HOST daemon.
#
# The test binary and a static runbox binary are built on the host as the
# invoking user. The test runs inside a throwaway sysbox container (--rm)
# that gets the host Docker socket and serves the runbox API on a throwaway
# bridge network, sandbox-live-rb; the runner sandboxes (image ubuntu:noble,
# already on the host, with the runbox binary bind-mounted read-only at
# /usr/local/bin/runbox: a runbox/v1 image) join that network and lease
# from it. Nothing touches gha-ci or the host firewall. A cleanup removes
# the runner containers (managed label AND name prefix sandbox-live-rb-live.)
# and the network, also after a failure.
#
# Needs sudo for docker (the agent user is not in the docker group).
#
#   scripts/test-runbox-live.sh [test pattern]
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
image="${SANDBOX_RUNBOX_LIVE_IMAGE:-ubuntu:noble}"
net=sandbox-live-rb

bin="$(mktemp -d "${TMPDIR:-/tmp}/runbox-live.XXXXXX")"
cleanup() {
  local ids
  ids="$(sudo -n docker ps -aq --filter label=io.bbb.sandbox.managed=true --filter name='^sandbox-live-rb-live\.')"
  if [ -n "$ids" ]; then
    echo "removing leftovers: $ids" >&2
    # shellcheck disable=SC2086
    sudo -n docker rm -f $ids >/dev/null
  fi
  sudo -n docker network rm "$net" >/dev/null 2>&1 || true
  rm -rf "$bin"
}
trap cleanup EXIT

(cd "$repo" && CGO_ENABLED=0 go build -o "$bin/runbox" ./cmd/runbox)
(cd "$repo/adapters/ci" && CGO_ENABLED=0 go test -c -o "$bin/app.test" ./app)
chmod 0755 "$bin" "$bin/runbox" "$bin/app.test"

sudo -n docker network inspect "$net" >/dev/null 2>&1 || sudo -n docker network create "$net" >/dev/null

sudo -n docker run --rm --name "sandbox-live-rb-test-$$" --runtime=sysbox-runc --network "$net" \
  -e SANDBOX_RUNBOX_LIVE_BIN="$bin/runbox" \
  -v /var/run/docker.sock:/var/run/docker.sock -v "$bin":/t:ro \
  --entrypoint /t/app.test "$image" -test.v -test.count=1 -test.run "${1:-TestLiveRunboxEndToEnd}"
