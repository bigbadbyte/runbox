#!/usr/bin/env bash
# Smoke test of the one-command installer (RFC 012) against a built tarball.
#
#   scripts/test-install.sh dry  [dist dir]   no root: install.sh --dry-run under a temp prefix
#   scripts/test-install.sh full [dist dir]   a throwaway sysbox container (systemd + docker,
#                                             needs sudo docker with sysbox-runc): install,
#                                             check users, files, network, firewall and the
#                                             DNS unit, then uninstall and check it is all gone
#
# The dist dir (default: a fresh scripts/build.sh for this host's arch) must hold
# runbox-<v>-linux-<arch>.tar.gz and install.sh. No GitHub: the adapter itself is not started
# (--no-start); its config, credentials and root phase (-setup-network) are.
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
mode="${1:-dry}"
dist="${2:-}"
case "$(uname -m)" in x86_64) arch=amd64 ;; *) arch=arm64 ;; esac

if [ -z "$dist" ]; then
  dist="$(mktemp -d)"
  trap 'rm -rf "$dist"' EXIT
  PLATFORMS="linux/$arch" "$repo/scripts/build.sh" 0.0.1-installtest-1 "$dist" >/dev/null
fi
tarball="$(ls "$dist"/runbox-*-linux-"$arch".tar.gz)"
fail() { echo "test-install: FAIL: $*" >&2; exit 1; }

dry() {
  local root out tok
  root="$(mktemp -d)"
  tok="$root/token"
  echo fake-token >"$tok"
  out="$(RUNBOX_PREFIX="$root" sh "$dist/install.sh" --dry-run --tarball "$tarball" \
    --github-url https://github.com/acme --token-file "$tok" --registry-cache --server)"
  rm -rf "$root"
  for want in "usermod -aG docker" "runbox-host-runners:1879048192:4194304" "url: https://github.com/acme" \
    "registryCache:" "-instance runbox1" "systemctl enable runbox.service" "systemctl enable runbox-server.service" \
    "uninstall.sh"; do
    grep -qF -- "$want" <<<"$out" || { echo "$out"; fail "dry run lacks: $want"; }
  done
  sh "$dist/install.sh" --bogus >/dev/null 2>&1 && fail "unknown option accepted"
  echo "test-install: dry ok"
}

# inc <cmd>: run cmd in the test container.
inc() { sudo -n docker exec "$name" bash -c "$1"; }

full() {
  name="installtest-$$"
  sudo -n docker run -d --rm --runtime sysbox-runc --name "$name" --hostname installtest \
    nestybox/ubuntu-noble-systemd-docker:latest >/dev/null
  trap 'sudo -n docker rm -f "$name" >/dev/null 2>&1 || true' EXIT
  sudo -n docker cp "$tarball" "$name:/tmp/"
  sudo -n docker cp "$dist/install.sh" "$name:/tmp/install.sh"
  for _ in $(seq 60); do inc 'docker info >/dev/null 2>&1' && break; sleep 2; done
  inc 'echo fake-token >/tmp/token'
  inc "sh /tmp/install.sh --tarball /tmp/$(basename "$tarball") --github-url https://github.com/acme \
    --token-file /tmp/token --no-start" || fail "install"
  inc 'id runbox && id -nG runbox | grep -qw runbox-dns && grep -qx runbox-host-runners:1879048192:4194304 /etc/subuid' ||
    fail "users / subuid"
  inc 'test -x /usr/local/bin/sandbox-adapter-gha && test -f /etc/systemd/system/runbox.service &&
    grep -q "^user: runbox" /etc/runbox/config.yaml && grep -q GHA_SCALESET_TOKEN=fake-token /etc/runbox/github.env &&
    test "$(stat -c %a /etc/runbox/github.env)" = 600 && test -f /etc/runbox/dns.yaml' || fail "files"
  inc 'set -a; . /etc/runbox/github.env; /usr/local/bin/sandbox-adapter-gha -instance runbox1 -config /etc/runbox/config.yaml -setup-network' ||
    fail "-setup-network"
  inc 'docker network inspect runbox >/dev/null && iptables -S RUNBOX >/dev/null' || fail "network / firewall"
  # nested systemd in sysbox can't mount a /proc subset (real hosts can): test-only drop-in
  inc 'mkdir -p /etc/systemd/system/runbox-dns.service.d &&
    printf "[Service]\nProtectProc=default\nProcSubset=all\n" >/etc/systemd/system/runbox-dns.service.d/test.conf &&
    systemctl daemon-reload'
  inc 'systemctl start runbox-dns && sleep 2 && systemctl is-active runbox-dns' || {
    inc 'journalctl -u runbox-dns -n 30 --no-pager'
    fail "runbox-dns"
  }
  # a second run upgrades in place and keeps the config
  inc 'echo "# edited" >>/etc/runbox/config.yaml'
  inc "sh /tmp/install.sh --tarball /tmp/$(basename "$tarball") --no-start >/dev/null" || fail "re-install"
  inc 'grep -q "# edited" /etc/runbox/config.yaml' || fail "config not kept"
  inc '/usr/local/share/runbox/uninstall.sh --keep-scaleset' || fail "uninstall"
  inc '! id runbox 2>/dev/null && ! test -e /etc/runbox && ! test -e /usr/local/bin/sandbox-adapter-gha &&
    ! docker network inspect runbox >/dev/null 2>&1 && ! iptables -S RUNBOX >/dev/null 2>&1 &&
    ! grep -q runbox-host-runners /etc/subuid && ! test -e /etc/systemd/system/runbox.service' || fail "leftovers"
  # refuses a runbox 1.0 unit
  inc 'printf "[Service]\nExecStart=/usr/local/bin/runbox -config /x\n" >/etc/systemd/system/runbox.service'
  inc "sh /tmp/install.sh --tarball /tmp/$(basename "$tarball") --github-url https://github.com/acme \
    --token-file /tmp/token --no-start" 2>/dev/null && fail "installed over runbox 1.0"
  echo "test-install: full ok"
}

case "$mode" in
  dry) dry ;;
  full) full ;;
  *) echo "usage: $0 dry|full [dist dir]" >&2; exit 2 ;;
esac
