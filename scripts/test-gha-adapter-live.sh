#!/usr/bin/env bash
# Live test of the GHA adapter (adapters/gha): one
# runner from the real runner image under sysbox on the HOST daemon, through
# the sandbox hub and the scaler, with a fake CI pool (no GitHub).
#
# The test binary is built on the host as the invoking user and run inside a
# throwaway sysbox container (--rm) that gets the host Docker socket, as in
# scripts/test-docker-live.sh sysbox. Runner containers
# are named sandbox-live-gha-live.gha.*; a cleanup removes those (managed
# label AND name prefix) after the run, also after a failure. The runner
# image is already on the host (no pull on the production daemon), and the
# network gha-ci must exist (the adapter never creates it).
#
# "firewall" mode instead runs the netsetup iptables test in a throwaway
# runc container with its OWN network namespace (default bridge network,
# never --network host) and only NET_ADMIN + NET_RAW: its rules exist only in
# that namespace and vanish with the container; the host firewall is never
# touched.
#
# Needs sudo for docker (the agent user is not in the docker group).
#
#   scripts/test-gha-adapter-live.sh [test pattern]   # runner lifecycle (sysbox)
#   scripts/test-gha-adapter-live.sh firewall         # iptables apply/check
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
image="${SANDBOX_GHA_LIVE_IMAGE:-ghcr.io/bigbadbyte/lib-devops/gha-runner:0.21.1}"

bin="$(mktemp -d "${TMPDIR:-/tmp}/gha-live.XXXXXX")"
cleanup() {
  local ids
  ids="$(sudo -n docker ps -aq --filter label=io.bbb.sandbox.managed=true --filter name='^sandbox-live-gha-live\.')"
  if [ -n "$ids" ]; then
    echo "removing leftovers: $ids" >&2
    # shellcheck disable=SC2086
    sudo -n docker rm -f $ids >/dev/null
  fi
  rm -rf "$bin"
}
trap cleanup EXIT

if [ "${1:-}" = firewall ]; then
  (cd "$repo/adapters/gha" && CGO_ENABLED=0 go test -c -o "$bin/netsetup.test" ./netsetup)
  chmod 0755 "$bin" "$bin/netsetup.test"
  sudo -n docker run --rm --name "sandbox-live-gha-fw-$$" --user 0 --cap-drop ALL --cap-add NET_ADMIN --cap-add NET_RAW \
    -e SANDBOX_GHA_FW_LIVE=1 -v "$bin":/t:ro \
    --entrypoint /t/netsetup.test "$image" -test.v -test.count=1 -test.run TestLive
  exit 0
fi

(cd "$repo/adapters/gha" && CGO_ENABLED=0 go test -c -o "$bin/app.test" ./app)
chmod 0755 "$bin" "$bin/app.test"

sudo -n docker run --rm --name "sandbox-live-gha-driver-$$" --runtime=sysbox-runc \
  -e SANDBOX_GHA_LIVE=1 \
  -v /var/run/docker.sock:/var/run/docker.sock -v "$bin":/t:ro \
  --entrypoint /t/app.test "$image" -test.v -test.count=1 -test.run "${1:-TestLive}"
