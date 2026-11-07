#!/bin/bash
# Install the registry cache service (rfc GHA-006). Does NOT start it, does
# NOT restart docker. Run from the unpacked release dir after deploy/install.sh:
#   sudo ./deploy/install-registry-cache.sh [/etc/gha-scaleset/config.yaml]
#
# Creates the unprivileged gha-registry-cache user, installs the unit and a
# copy of the config readable by that user (the cache never reads the GitHub
# App key, but the copy keeps the original config root-only).
set -euo pipefail
cd "$(dirname "$0")/.."
CFG=${1:-/etc/gha-scaleset/config.yaml}
[[ $EUID -eq 0 ]] || { echo "run as root"; exit 1; }
[[ -f "$CFG" ]] || { echo "config $CFG not found"; exit 1; }

id gha-registry-cache >/dev/null 2>&1 || useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin gha-registry-cache
install -d -m 0755 /opt/gha-scaleset
install -m 0644 deploy/gha-registry-cache.service /etc/systemd/system/gha-registry-cache.service
install -m 0644 deploy/gha-registry-cache-storage.service /etc/systemd/system/gha-registry-cache-storage.service
install -m 0640 -o root -g gha-registry-cache "$CFG" /etc/gha-scaleset/registry-cache.yaml
# /etc/gha-scaleset is 0700 for the App key; let gha-registry-cache traverse to its file only
chmod 0711 /etc/gha-scaleset
dir=$(/usr/local/bin/gha-scaleset registry-cache-config -config /etc/gha-scaleset/registry-cache.yaml -key registryCache.dir)
port=$(/usr/local/bin/gha-scaleset registry-cache-config -config /etc/gha-scaleset/registry-cache.yaml -key registryCache.port)
if [[ "$dir" != /srv/gha/registry-cache ]]; then
  sed -i "s#^ReadWritePaths=.*#ReadWritePaths=-$dir#" /etc/systemd/system/gha-registry-cache.service
  sed -i "s#^ExecStop=-/bin/umount .*#ExecStop=-/bin/umount $dir#" /etc/systemd/system/gha-registry-cache-storage.service
fi
# must exist before the unit starts (systemd builds the sandbox first)
install -d -m 0750 -o gha-registry-cache -g gha-registry-cache "$dir"
# the daemon opens $port for runners itself (from registryCache.listen)
getent group gha-registry-cache >/dev/null && id gha-scaleset >/dev/null 2>&1 && usermod -aG gha-registry-cache gha-scaleset
systemctl daemon-reload
echo
echo "Installed. Next:"
echo "  1. set registryCache.enabled: true and runner.registries in $CFG, then re-run this script (copies it)"
echo "  2. systemctl enable --now gha-registry-cache-storage gha-registry-cache && journalctl -fu gha-registry-cache"
echo "  3. systemctl restart gha-scaleset   (opens port $port for runners; -check probes the registry cache)"
