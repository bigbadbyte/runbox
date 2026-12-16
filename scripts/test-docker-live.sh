#!/usr/bin/env bash
# Live tests of the Docker adapter (engine/docker). The test binary is built on the host as the invoking
# user and run inside a throwaway sysbox container (--rm).
#
#   scripts/test-docker-live.sh            runc backend, against a private
#                                          dockerd started inside that container
#   scripts/test-docker-live.sh confined   confined backend (runc, relaxed), also
#                                          against that private dockerd: never
#                                          the host's (it is near-root there)
#   scripts/test-docker-live.sh sysbox     sysbox backend, against the HOST's
#                                          system daemon (only it has sysbox-runc)
#   scripts/test-docker-live.sh gvisor     gvisor backend (runtime runsc), host
#                                          daemon too (registered 2026-11-28)
#   scripts/test-docker-live.sh sysbox TestLiveHubRun
#                                          a workflow through run/hubrun and the
#                                          in-box agent (RFC 004), sysbox boxes
#   scripts/test-docker-live.sh runc TestLiveHubActions
#                                          GitHub actions (checkout, setup-go, a
#                                          composite) in boxes of the outer image
#                                          (git, Node) on the private dockerd
#
# Host mode: the test container gets the
# host Docker socket. The driver only touches containers carrying its own
# labels, all named sandbox-live-*; a cleanup step removes those (managed
# label AND name prefix) after the run, also after a failure. The image is one
# already on the host (no pull on the production daemon).
#
# Needs sudo for docker (the agent user is not in the docker group).
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
mode="${1:-runc}"
run="${2:-TestLive}"
outer="${SANDBOX_LIVE_OUTER_IMAGE:-ghcr.io/bigbadbyte/lib-devops/gha-runner:0.21.1}"

bin="$(mktemp -d "${TMPDIR:-/tmp}/sandbox-live.XXXXXX")"
trap 'rm -rf "$bin"' EXIT
(cd "$repo/engine/docker" && CGO_ENABLED=0 go test -c -o "$bin/docker.test" .)
# The in-box agent for TestLiveHubRun (host modes: the daemon bind-mounts it from this host path).
(cd "$repo" && CGO_ENABLED=0 go build -o "$bin/runbox-agent" ./cmd/runbox-agent)
chmod 0755 "$bin" "$bin/docker.test" "$bin/runbox-agent"

case "$mode" in
runc | confined)
  # TestLiveHubActions: the private dockerd gets the outer image (git and
  # Node 20) from the host's image store; the agent is mounted from /t.
  actions=()
  if [[ "$run" == *Actions* ]]; then
    # shellcheck disable=SC2024 # the tarball belongs to the caller, not root
    sudo -n docker save "$outer" > "$bin/outer.tar"
    actions=(-e SANDBOX_DOCKER_LIVE_AGENT=/t/runbox-agent -e SANDBOX_DOCKER_LIVE_ACTIONS_IMAGE="$outer"
      -e SANDBOX_DOCKER_LIVE_NODE=/home/runner/externals/node20/bin/node -e SANDBOX_DOCKER_LIVE_OUTER_TAR=/t/outer.tar
      -e SANDBOX_DOCKER_LIVE_GITHUB_TOKEN)
  fi
  sudo -n docker run --rm --runtime=sysbox-runc \
    -e SANDBOX_DOCKER_LIVE=1 -e SANDBOX_DOCKER_LIVE_IMAGE="${SANDBOX_DOCKER_LIVE_IMAGE:-busybox:1}" \
    -e SANDBOX_DOCKER_LIVE_BACKEND="$mode" -e SANDBOX_DOCKER_LIVE_NESTED_IMAGE="${SANDBOX_DOCKER_LIVE_NESTED_IMAGE:-docker:28-dind}" \
    "${actions[@]}" -v "$bin":/t:ro --entrypoint bash "$outer" -c '
      set -e
      (dockerd >/tmp/dockerd.log 2>&1 &)
      for i in $(seq 60); do docker info >/dev/null 2>&1 && break; sleep 1; done
      docker info >/dev/null || { tail -20 /tmp/dockerd.log; exit 1; }
      [ -z "${SANDBOX_DOCKER_LIVE_OUTER_TAR:-}" ] || docker load -q < "$SANDBOX_DOCKER_LIVE_OUTER_TAR"
      /t/docker.test -test.v -test.count=1 -test.run "$0"
    ' "$run"
  ;;
sysbox | gvisor)
  cleanup() {
    local ids
    ids="$(sudo -n docker ps -aq --filter label=io.bbb.sandbox.managed=true --filter name='^sandbox-live-')"
    if [ -n "$ids" ]; then
      echo "removing leftovers: $ids" >&2
      # shellcheck disable=SC2086
      sudo -n docker rm -f $ids >/dev/null
    fi
    # kept state of TestLiveKeep (KeepPrefix sandbox-live-keep)
    ids="$(sudo -n docker images -q 'sandbox-live-keep/*')"
    # shellcheck disable=SC2086
    [ -z "$ids" ] || sudo -n docker rmi -f $ids >/dev/null
    ids="$(sudo -n docker volume ls -q --filter name='^sandbox-live-keep-')"
    # shellcheck disable=SC2086
    [ -z "$ids" ] || sudo -n docker volume rm -f $ids >/dev/null
    rm -rf "$bin"
  }
  trap cleanup EXIT
  # TestLiveHubVolumes: a host directory at the same path in the test
  # container, since the host daemon resolves bind-mount sources.
  mkdir -p "$bin/vol" && chmod 0777 "$bin/vol"
  sudo -n docker run --rm --runtime=sysbox-runc \
    -e SANDBOX_DOCKER_LIVE=1 -e SANDBOX_DOCKER_LIVE_BACKEND="$mode" \
    -e SANDBOX_DOCKER_LIVE_IMAGE="${SANDBOX_DOCKER_LIVE_IMAGE:-httpd:2-alpine}" \
    -e SANDBOX_DOCKER_LIVE_NESTED_IMAGE="$outer" -e SANDBOX_DOCKER_LIVE_AGENT="$bin/runbox-agent" \
    -e SANDBOX_DOCKER_LIVE_VOLUME_DIR="$bin/vol" -v "$bin/vol":"$bin/vol" \
    -v /var/run/docker.sock:/var/run/docker.sock -v "$bin":/t:ro \
    --entrypoint /t/docker.test "$outer" -test.v -test.count=1 -test.run "$run"
  ;;
*)
  echo "usage: $0 [runc|confined|sysbox|gvisor] [test pattern]" >&2
  exit 2
  ;;
esac
