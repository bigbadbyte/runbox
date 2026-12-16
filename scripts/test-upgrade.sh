#!/usr/bin/env bash
# Upgrade test (RFC 012): runbox 1.0 -> this release -> back, in a throwaway
# sysbox container with systemd and docker (needs sudo docker with
# sysbox-runc; runners can't nest that, so it runs on a host, not in CI).
#
#   scripts/test-upgrade.sh [dist dir] [runbox 1.0 binary]
#
# 1.0 is installed from origin/main's units and the given 1.0 binary
# (default /usr/local/bin/runbox when it reports 1.x). No GitHub: neither
# daemon reaches it, so the "listening" wait is exercised by its failure
# (automatic rollback) and the rest runs with --no-wait. Checked: dry run
# changes nothing; drain timeout restores 1.0; --force removes a busy 1.0
# runner; the drop-ins carry each unit's -config and subcommand; the adapter
# reads the 1.0 config, RUNBOX_* env and its DNS unit runs; --rollback
# restores 1.0's binaries and units exactly.
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
dist="${1:-}"
old="${2:-/usr/local/bin/runbox}"
case "$(uname -m)" in x86_64) arch=amd64 ;; *) arch=arm64 ;; esac
grep -q '^1\.' <<<"$("$old" -version 2>/dev/null)" || { echo "test-upgrade: $old is not runbox 1.x" >&2; exit 2; }

tmp="$(mktemp -d)"
name="upgradetest-$$"
cleanup() {
  sudo -n docker rm -f "$name" >/dev/null 2>&1 || true
  rm -rf "$tmp"
}
trap cleanup EXIT
if [ -z "$dist" ]; then
  dist="$tmp/dist"
  PLATFORMS="linux/$arch" "$repo/scripts/build.sh" 0.0.1-upgradetest-1 "$dist" >/dev/null
fi
tarball="$(ls "$dist"/runbox-*-linux-"$arch".tar.gz)"
for u in runbox runbox-dns; do git -C "$repo" show "origin/main:deploy/$u.service" >"$tmp/$u.service"; done
fail() { echo "test-upgrade: FAIL: $*" >&2; exit 1; }
inc() { sudo -n docker exec "$name" bash -c "$1"; }
up() { inc "/root/rb/deploy/upgrade-from-1.0.sh $1"; }

setup10() {
  sudo -n docker run -d --rm --runtime sysbox-runc --name "$name" --hostname upgradetest \
    nestybox/ubuntu-noble-systemd-docker:latest >/dev/null
  for _ in $(seq 60); do inc 'docker info >/dev/null 2>&1' && break; sleep 2; done
  mkdir "$tmp/in"
  cp "$old" "$tmp/in/runbox"
  cp "$tmp/runbox.service" "$tmp/runbox-dns.service" "$tmp/in/"
  cp "$tarball" "$tmp/in/rb.tar.gz"
  tar -C "$tmp" -cf - in | sudo -n docker exec -i "$name" tar -C /root -xf -
  inc 'set -e; install -m 0755 /root/in/runbox /usr/local/bin/runbox
    install -m 0644 /root/in/runbox.service /root/in/runbox-dns.service /etc/systemd/system/
    mkdir /root/rb && tar -C /root/rb --strip-components=1 -xzf /root/in/rb.tar.gz'
  # 1.0 as its install.sh leaves it (no sysbox in here: the unit's Requires drops it;
  # nested systemd can't mount a /proc subset: test-only drop-in, as in test-install.sh)
  inc 'set -e; ln -s runbox /usr/local/bin/gha-scaleset
    sed -i "s/^Requires=.*/Requires=docker.service/" /etc/systemd/system/runbox.service
    for u in runbox runbox-dns; do useradd --system --no-create-home --shell /usr/sbin/nologin $u; done
    usermod -aG docker,runbox-dns runbox
    mkdir -p /etc/runbox /etc/systemd/system/runbox.service.d /etc/systemd/system/runbox-dns.service.d
    printf "url: https://github.com/acme\nname: upgradetest\nlabels: [upgradetest]\nuser: runbox\ndns:\n  enabled: true\n" >/etc/runbox/config.yaml
    install -m 0640 -g runbox-dns /etc/runbox/config.yaml /etc/runbox/dns.yaml
    echo RUNBOX_TOKEN=fake-token >/etc/runbox/github.env
    printf "[Service]\nEnvironmentFile=/etc/runbox/github.env\n" >/etc/systemd/system/runbox.service.d/env.conf
    printf "[Service]\nProtectProc=default\nProcSubset=all\n" >/etc/systemd/system/runbox-dns.service.d/test.conf
    systemctl daemon-reload
    runbox -config /etc/runbox/config.yaml -setup-network 2>&1 | tail -3
    systemctl enable -q --now runbox-dns runbox'
  inc 'sleep 2; systemctl is-active runbox-dns' >/dev/null || fail "1.0 runbox-dns did not start"
  inc 'sha256sum /usr/local/bin/runbox /etc/systemd/system/runbox.service /etc/systemd/system/runbox-dns.service' >"$tmp/sums10"
}

# busy10: a running container labelled as 1.0's runner.
busy10() {
  inc 'docker image inspect busybox:1.36 >/dev/null 2>&1 || docker pull -q busybox:1.36 >/dev/null
    docker run -d --name rbx-upgradetest-busy --label io.bbb.gha-scaleset.managed=true busybox:1.36 sleep 600 >/dev/null'
}

same10() {
  inc 'sha256sum /usr/local/bin/runbox /etc/systemd/system/runbox.service /etc/systemd/system/runbox-dns.service' |
    diff - "$tmp/sums10" >/dev/null || fail "$1: 1.0's binary or units changed"
  inc '! ls /etc/systemd/system/*.service.d/50-upgrade-from-1.0.conf 2>/dev/null && ! test -e /usr/local/bin/sandbox-adapter-gha' ||
    fail "$1: upgrade left files behind"
}

main() {
  setup10
  out=$(up '' 2>&1) && grep -q 'dry run: nothing changed' <<<"$out" || { echo "$out"; fail "dry run"; }
  same10 "dry run"
  busy10
  out=$(up '--apply --timeout 6' 2>&1 || true)
  grep -q 'drain timed out' <<<"$out" || { echo "$out"; fail "drain timeout not reported"; }
  same10 "drain timeout"
  inc 'systemctl is-active runbox >/dev/null || systemctl is-failed runbox >/dev/null || systemctl status runbox | grep -q activating' ||
    fail "1.0 not started again after the timeout"
  # no GitHub: the new daemon never listens, so the upgrade rolls itself back
  out=$(up '--apply --force' 2>&1 || true)
  grep -q 'removing 1 busy runner' <<<"$out" || { echo "$out"; fail "--force"; }
  grep -q 'upgrade rolled back' <<<"$out" || { echo "$out"; fail "automatic rollback"; }
  same10 "automatic rollback"
  up '--apply --no-wait' >/dev/null || fail "apply"
  inc 'grep -qx "ExecStart=/usr/local/bin/sandbox-adapter-gha -instance runbox1 -config /etc/runbox/config.yaml" \
      /etc/systemd/system/runbox.service.d/50-upgrade-from-1.0.conf &&
    grep -qx "ExecStart=/usr/local/bin/sandbox-adapter-gha -instance runbox1 -config /etc/runbox/dns.yaml dns" \
      /etc/systemd/system/runbox-dns.service.d/50-upgrade-from-1.0.conf' || fail "drop-ins"
  inc 'test "$(readlink /usr/local/bin/gha-scaleset)" = sandbox-adapter-gha && runbox version | grep -qF "$(cat /root/rb/VERSION)"' ||
    fail "binaries"
  inc 'sleep 3; systemctl is-active runbox-dns >/dev/null && journalctl -u runbox | grep -q "sandbox-adapter-gha.*firewall set up.*network runbox (adopted)"' ||
    { inc 'journalctl -u runbox -u runbox-dns -n 30 --no-pager'; fail "new units"; }
  out=$(up '--apply' 2>&1) && grep -q 'upgraded before' <<<"$out" || { echo "$out"; fail "re-run on an upgraded host"; }
  inc 'sh /root/rb/deploy/install.sh --tarball /root/in/rb.tar.gz --no-start' 2>/dev/null && fail "install.sh over an upgraded host"
  inc '/usr/local/share/runbox/upgrade-from-1.0.sh --rollback' >/dev/null || fail "rollback"
  same10 "rollback"
  inc 'test "$(readlink /usr/local/bin/gha-scaleset)" = runbox && /usr/local/bin/runbox -version | grep -q "^1\." &&
    sleep 2 && systemctl is-active runbox-dns >/dev/null' || fail "1.0 after rollback"
  echo "test-upgrade: ok"
}

main
