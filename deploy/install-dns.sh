#!/bin/bash
# Install the runner DNS forwarder service (rfc GHA-018). Does NOT start it.
# Run from the unpacked release dir after deploy/install.sh:
#   sudo ./deploy/install-dns.sh [/etc/gha-scaleset/config.yaml]
#
# Creates the unprivileged gha-dns user, installs the unit and a copy of the
# config readable by that user (the forwarder never reads the GitHub App
# key; the copy keeps the original config root-only). Re-run after config
# changes to dns.* (it copies the config again).
set -euo pipefail
cd "$(dirname "$0")/.."
CFG=${1:-/etc/gha-scaleset/config.yaml}
[[ $EUID -eq 0 ]] || { echo "run as root"; exit 1; }
[[ -f "$CFG" ]] || { echo "config $CFG not found"; exit 1; }

id gha-dns >/dev/null 2>&1 || useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin gha-dns
install -m 0644 deploy/gha-dns.service /etc/systemd/system/gha-dns.service
install -d -m 0711 /etc/gha-scaleset
install -m 0640 -o root -g gha-dns "$CFG" /etc/gha-scaleset/dns.yaml
enabled=$(/usr/local/bin/gha-scaleset dns-config -config /etc/gha-scaleset/dns.yaml -key dns.enabled)
listen=$(/usr/local/bin/gha-scaleset dns-config -config /etc/gha-scaleset/dns.yaml -key dns.listen)
# the daemon registers runners over the control socket
id gha-scaleset >/dev/null 2>&1 && usermod -aG gha-dns gha-scaleset
systemctl daemon-reload
echo
echo "Installed (dns.enabled + a runner config using it: $enabled; listen $listen)."
echo "Next:"
echo "  1. systemctl enable --now gha-dns && journalctl -fu gha-dns"
echo "  2. systemctl restart gha-scaleset   (opens $listen udp+tcp for runners; new runners use the forwarder)"
echo "  Rollback: runner.dns.use: host (or dns.enabled: false) in $CFG, restart gha-scaleset; systemctl disable --now gha-dns"
