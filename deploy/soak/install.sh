#!/usr/bin/env bash
# Install and start the soak instance from an unpacked bundle (bundle.sh).
# It lives beside runbox 1.0 without touching it: its own unit
# (rbxsoak.service), binaries (/opt/rbxsoak), config (/etc/rbxsoak), state
# (/var/lib/rbxsoak, /var/lib/rbxsoak-hub), Docker network (rbxsoak-ci,
# no host firewall rules) and loopback port 18740.
#
#   sudo ./install.sh          (from the unpacked rbxsoak directory)
#
# Re-running it upgrades the binaries and config and restarts the unit; the
# tokens, key, hooks secret and state are kept. uninstall.sh removes it all.
set -euo pipefail
cd "$(dirname "$0")"

[[ $EUID -eq 0 ]] || { echo "run as root" >&2; exit 1; }
docker info >/dev/null || { echo "docker is not reachable" >&2; exit 1; }

etc=/etc/rbxsoak state=/var/lib/rbxsoak net=rbxsoak-ci

install -d -m 0755 /opt/rbxsoak/bin
install -m 0755 bin/runbox bin/runbox-agent /opt/rbxsoak/bin/
install -d -m 0700 "$etc" "$state"
install -d -m 0755 "$state/volumes/data"
install -m 0600 config.yaml "$etc/config.yaml"

if [[ ! -f "$etc/admin.token" ]]; then
  out="$(/opt/rbxsoak/bin/runbox server token soak admin runs:read runs:write vars:read vars:write secrets:write)"
  (umask 077 && sed -n 1p <<<"$out" >"$etc/admin.token" && sed -n 2p <<<"$out" >"$etc/tokens")
fi
[[ -f "$etc/secrets.key" ]] || (umask 077 && /opt/rbxsoak/bin/runbox server key >"$etc/secrets.key")
[[ -f "$etc/hooks.secret" ]] || (umask 077 && openssl rand -hex 24 >"$etc/hooks.secret")
(umask 077 && printf '{"gh": {"forge": "github", "secret": "%s", "workflows": ["triggers", "approval"]}}\n' \
  "$(cat "$etc/hooks.secret")" >"$etc/hooks.json")
# staging: any ref, no review; prod: only main, held for the reviewer soak
(umask 077 && echo '{"staging": {}, "prod": {"branches": ["main"], "reviewers": ["soak"]}}' >"$etc/environments.json")

docker network inspect "$net" >/dev/null 2>&1 || docker network create "$net" >/dev/null
install -m 0644 rbxsoak.service /etc/systemd/system/rbxsoak.service
systemctl daemon-reload
systemctl enable rbxsoak.service >/dev/null 2>&1
systemctl restart rbxsoak.service
for _ in $(seq 30); do
  curl -fsS -o /dev/null http://127.0.0.1:18740/api/v1/openapi.json 2>/dev/null && break
  sleep 1
done
systemctl is-active --quiet rbxsoak.service || { journalctl -u rbxsoak -n 30 --no-pager >&2; exit 1; }
echo "rbxsoak $(cat VERSION 2>/dev/null) running on 127.0.0.1:18740 (token: $etc/admin.token)"
