#!/usr/bin/env bash
# Install and start the soak's GitHub side (RFC 011 goal 5) from an unpacked
# bundle: sandbox-adapter-gha as instance rbxgh, a test scale set "rbxsoak"
# on bigbadbyte/lib-devops (label rbxsoak only). Needs install.sh first
# (binaries in /opt/rbxsoak) and a token with Administration: Read and
# write on the repo in /etc/rbxsoak/github.token (root, 0600).
#
#   sudo ./gh-install.sh
#
# Host changes: unit rbxgh.service, /etc/rbxgh, /var/lib/rbxgh,
# /var/lib/rbxgh-host-runners, network rbxgh-ci and its firewall chains
# RBXGH-CI / RBXGH-CI-IN. gh-uninstall.sh removes them all.
set -euo pipefail
cd "$(dirname "$0")"

[[ $EUID -eq 0 ]] || { echo "run as root" >&2; exit 1; }
tok=/etc/rbxsoak/github.token etc=/etc/rbxgh
[[ -s "$tok" ]] || { echo "missing $tok" >&2; exit 1; }
[[ -x /opt/rbxsoak/bin/runbox ]] || { echo "run install.sh first" >&2; exit 1; }

install -m 0755 bin/sandbox-adapter-gha /opt/rbxsoak/bin/
install -d -m 0700 "$etc"
install -m 0600 gh-config.yaml "$etc/config.yaml"
(umask 077 && printf 'GHA_SCALESET_TOKEN=%s\n' "$(cat "$tok")" >"$etc/github.env")
install -m 0644 rbxgh.service /etc/systemd/system/rbxgh.service
systemctl daemon-reload
systemctl enable rbxgh.service >/dev/null 2>&1
systemctl restart rbxgh.service
for _ in $(seq 120); do
  grep -q 'msg=listening\|INFO listening' <<<"$(journalctl -u rbxgh --since -5min -o cat)" && break
  systemctl is-active --quiet rbxgh.service || break
  sleep 2
done
grep -q 'listening' <<<"$(journalctl -u rbxgh --since -5min -o cat)" || { journalctl -u rbxgh -n 30 --no-pager >&2; exit 1; }
echo "rbxgh $(cat VERSION 2>/dev/null) listening for runs-on: rbxsoak"
