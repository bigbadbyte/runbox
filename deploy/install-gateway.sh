#!/bin/bash
# Install the registry gateway service (rfc GHA-006). Does NOT start it, does
# NOT restart docker. Run from the unpacked release dir after deploy/install.sh:
#   sudo ./deploy/install-gateway.sh [/etc/gha-scaleset/config.yaml]
#
# Creates the unprivileged gha-gateway user, installs the unit and the storage
# helper, and a gateway copy of the config (readable by gha-gateway; the
# gateway never reads the GitHub App key, but the copy keeps the original
# config root-only).
set -euo pipefail
cd "$(dirname "$0")/.."
CFG=${1:-/etc/gha-scaleset/config.yaml}
[[ $EUID -eq 0 ]] || { echo "run as root"; exit 1; }
[[ -f "$CFG" ]] || { echo "config $CFG not found"; exit 1; }

id gha-gateway >/dev/null 2>&1 || useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin gha-gateway
install -d -m 0755 /opt/gha-scaleset
install -m 0755 deploy/gateway-storage.sh /opt/gha-scaleset/gateway-storage.sh
install -m 0644 deploy/gha-gateway.service /etc/systemd/system/gha-gateway.service
install -m 0640 -o root -g gha-gateway "$CFG" /etc/gha-scaleset/gateway.yaml
# /etc/gha-scaleset is 0700 for the App key; let gha-gateway traverse to its file only
chmod 0711 /etc/gha-scaleset
dir=$(/usr/local/bin/gha-scaleset gateway-config -config /etc/gha-scaleset/gateway.yaml -key gateway.dir)
port=$(/usr/local/bin/gha-scaleset gateway-config -config /etc/gha-scaleset/gateway.yaml -key gateway.port)
if [[ "$dir" != /srv/gha/cache ]]; then
  sed -i "s#^ReadWritePaths=.*#ReadWritePaths=-$dir#" /etc/systemd/system/gha-gateway.service
fi
# must exist before the unit starts (systemd builds the sandbox first)
install -d -m 0750 -o gha-gateway -g gha-gateway "$dir"
mkdir -p /etc/systemd/system/gha-scaleset.service.d
cat >/etc/systemd/system/gha-scaleset.service.d/gateway.conf <<EOF
# written by install-gateway.sh: open the gateway port for runners
[Service]
Environment=GHA_GATEWAY_PORT=$port
EOF
systemctl daemon-reload
echo
echo "Installed. Next:"
echo "  1. set gateway.enabled: true and runner.registries in $CFG, then re-run this script (copies it)"
echo "  2. systemctl enable --now gha-gateway && journalctl -fu gha-gateway"
echo "  3. systemctl restart gha-scaleset   (opens port $port for runners; -check probes the gateway)"
