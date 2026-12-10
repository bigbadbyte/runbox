#!/usr/bin/env bash
# Root-only tests (mounts, loop devices, jails), each package in its own
# throwaway container: never as root on the host. The test binaries are built
# here as the invoking user and mounted read-only; the container has no
# network, a private cgroup namespace, SYS_ADMIN, and
# WISP_DISPOSABLE_TEST_ENV=1, which the tests require before they touch mounts.
#
#   scripts/test-root.sh                      # every package with root tests
#   scripts/test-root.sh adapters/gha/jobvol  # one package (dir from the repo root)
#
# Needs sudo for docker. Containers are named sandbox-live-root-*.
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
# util-linux (unshare --kill-child, losetup), mkfs.ext4 and mkfs.btrfs: built
# once from scripts/root-test.Dockerfile (busybox's unshare is too small for
# the jail; the runner image has no btrfs-progs).
image="${RUNBOX_ROOT_TEST_IMAGE:-runbox-root-test:1}"
if [ "$image" = runbox-root-test:1 ] && ! sudo -n docker image inspect "$image" >/dev/null 2>&1; then
  sudo -n docker build -q -t "$image" -f "$repo/scripts/root-test.Dockerfile" "$repo/scripts" >/dev/null
fi
pkgs=("$@")
if [ ${#pkgs[@]} -eq 0 ]; then
  pkgs=(host hostrun oci/runc safefs adapters/ci/stage adapters/gha/jobvol adapters/gha/rundisk adapters/gha/clonemgr)
fi

bin="$(mktemp -d "${TMPDIR:-/tmp}/runbox-root.XXXXXX")"
trap 'rm -rf "$bin"' EXIT
chmod 0755 "$bin"

for p in "${pkgs[@]}"; do
  mod="$repo"
  rel="./$p"
  case "$p" in
  adapters/gha/*) mod="$repo/adapters/gha" rel="./${p#adapters/gha/}" ;;
  adapters/ci/*) mod="$repo/adapters/ci" rel="./${p#adapters/ci/}" ;;
  engine/docker*) mod="$repo/engine/docker" rel="./${p#engine/docker}" ;;
  esac
  name="$(echo "$p" | tr '/' '-')"
  (cd "$mod" && CGO_ENABLED=0 go test -c -o "$bin/$name.test" "$rel")
  [ -f "$bin/$name.test" ] || { echo "$p: no tests" >&2; continue; }
  chmod 0755 "$bin/$name.test"
  echo "== $p"
  # Loop devices (runner disks, managed clone images) need /dev/loop* and the
  # device cgroup: those packages alone run privileged (still no network,
  # throwaway, and the tests detach every loop device they attach).
  priv=(--cap-add SYS_ADMIN --security-opt seccomp=unconfined --security-opt apparmor=unconfined)
  case "$p" in
  adapters/gha/rundisk | adapters/gha/clonemgr) priv=(--privileged) ;;
  esac
  sudo -n docker run --rm --name "sandbox-live-root-$name-$$" --runtime runc --user 0 --network none \
    --cgroupns private "${priv[@]}" \
    -e WISP_DISPOSABLE_TEST_ENV=1 -v "$bin/$name.test":/x.test:ro --entrypoint /x.test "$image" -test.count=1
done
