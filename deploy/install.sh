#!/bin/bash
# Install runbox (formerly gha-scaleset) on the host. Does NOT start it and does NOT restart docker.
# Run from the unpacked release dir:  sudo ./deploy/install.sh
set -euo pipefail
cd "$(dirname "$0")/.."

[[ $EUID -eq 0 ]] || { echo "run as root"; exit 1; }
docker info --format '{{json .Runtimes}}' | grep -q sysbox-runc || { echo "sysbox-runc not registered in docker"; exit 1; }
systemctl is-active --quiet sysbox || { echo "sysbox service not active"; exit 1; }

install -m 0755 bin/runbox /usr/local/bin/runbox
# The 0.2x name keeps working through 1.x (scripts, units of older installs).
ln -sfn runbox /usr/local/bin/gha-scaleset
install -d -m 0755 /opt/gha-scaleset
install -m 0755 deploy/setup-network.sh /opt/gha-scaleset/setup-network.sh   # legacy fallback only
install -m 0644 README.md /opt/gha-scaleset/README.md
install -m 0644 deploy/gha-scaleset.service /etc/systemd/system/gha-scaleset.service
install -d -m 0700 /etc/gha-scaleset
[[ -f /etc/gha-scaleset/config.yaml ]] || install -m 0600 examples/01-minimal.yaml /etc/gha-scaleset/config.yaml
install -m 0644 config.schema.json /opt/gha-scaleset/config.schema.json

# Volume dirs (only used if configured): owned by the in-container runner uid
# 1001. Sysbox/idmapped mounts make host uid 1001 == container uid 1001.
install -d -m 0750 -o 1001 -g 1001 /srv/gha/shared /srv/gha/repos /srv/gha/workflows

# Unprivileged daemon user (config `user: gha-scaleset`, rfc GHA-009):
# Docker access through the docker group, no login, no home.
id gha-scaleset >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin gha-scaleset
usermod -aG docker gha-scaleset
# registry cache / DNS forwarder control sockets (if used)
getent group gha-registry-cache >/dev/null && usermod -aG gha-registry-cache gha-scaleset
getent group gha-dns >/dev/null && usermod -aG gha-dns gha-scaleset

# Host runners with runner.sandbox.host.userns (rfc GHA-026 §5): reserve
# their uid/gid block (64 ranges of 65536 from 0x70000000) so useradd and
# other tools never hand it out. The daemon's preflight checks this exact
# line. No user is needed: the root helper writes the maps itself.
for f in /etc/subuid /etc/subgid; do
  touch "$f"
  # a host set up by 0.2x reserves it as gha-host-runners: the same block, kept
  grep -qxE '(runbox|gha)-host-runners:1879048192:4194304' "$f" || echo 'runbox-host-runners:1879048192:4194304' >>"$f"
done

# Runner image (builds locally; nothing is pushed anywhere).
RV=$(grep -oP '^ARG RUNNER_VERSION=\K.*' image/Dockerfile)
docker build -f image/Dockerfile -t "bbb-gha-runner:${RV}" .

systemctl daemon-reload
echo
echo "Installed. Next:"
echo "  1. put the GitHub App key in /etc/gha-scaleset/app.pem (0600) and edit /etc/gha-scaleset/config.yaml"
echo "  2. runbox -config /etc/gha-scaleset/config.yaml -check   (also checks network + firewall)"
echo "  3. sudo ./deploy/install-dns.sh /etc/gha-scaleset/config.yaml && systemctl enable --now gha-dns   (runner DNS forwarder, on by default)"
echo "  4. systemctl enable --now gha-scaleset && journalctl -fu gha-scaleset"
