#!/usr/bin/env bash
# Remove the soak's GitHub side: unit, runner containers (rbxgh-*), the
# scale set is deleted by the adapter's -delete-scaleset first, then the
# firewall chains RBXGH-CI / RBXGH-CI-IN with their jumps, network rbxgh-ci
# and state. Leaves runbox 1.0 and the rbxsoak server alone.
#
#   sudo ./gh-uninstall.sh
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo "run as root" >&2; exit 1; }
systemctl disable --now rbxgh.service 2>/dev/null || true
if [[ -x /opt/rbxsoak/bin/sandbox-adapter-gha && -f /etc/rbxgh/github.env ]]; then
  # shellcheck disable=SC1091
  (set -a && . /etc/rbxgh/github.env && /opt/rbxsoak/bin/sandbox-adapter-gha -instance rbxgh \
    -config /etc/rbxgh/config.yaml -delete-scaleset -profile default) || true
fi
rm -f /etc/systemd/system/rbxgh.service
systemctl daemon-reload
ids="$(docker ps -aq --filter name='^rbxgh-')"
# shellcheck disable=SC2086
[[ -z "$ids" ]] || docker rm -f $ids >/dev/null
br='br-rbxgh-ci'
for j in "DOCKER-USER -i $br -j RBXGH-CI" "INPUT -i $br -j RBXGH-CI-IN"; do
  # shellcheck disable=SC2086
  while iptables -D $j 2>/dev/null; do :; done
done
for c in RBXGH-CI RBXGH-CI-IN; do
  iptables -F "$c" 2>/dev/null || true
  iptables -X "$c" 2>/dev/null || true
done
docker network rm rbxgh-ci >/dev/null 2>&1 || true
rm -rf /opt/rbxsoak/bin/sandbox-adapter-gha /etc/rbxgh /var/lib/rbxgh /var/lib/rbxgh-host-runners /run/rbxgh
echo "rbxgh removed"
