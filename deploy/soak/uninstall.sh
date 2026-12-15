#!/usr/bin/env bash
# Remove the soak instance: its unit, containers (rbxsoak-*, managed label
# only), network, binaries, config and state. Leaves runbox 1.0 alone.
#
#   sudo ./uninstall.sh
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo "run as root" >&2; exit 1; }
systemctl disable --now rbxsoak.service 2>/dev/null || true
rm -f /etc/systemd/system/rbxsoak.service
systemctl daemon-reload
ids="$(docker ps -aq --filter label=io.bbb.sandbox.managed=true --filter name='^rbxsoak-')"
# shellcheck disable=SC2086
[[ -z "$ids" ]] || docker rm -f $ids >/dev/null
docker network rm rbxsoak-ci >/dev/null 2>&1 || true
rm -rf /opt/rbxsoak /etc/rbxsoak /var/lib/rbxsoak /var/lib/rbxsoak-hub
echo "rbxsoak removed"
