#!/bin/bash
# Install sandbox-adapter-gha on the host. Does NOT start it, does NOT stop
# gha-scaleset and does NOT restart docker. See ../SWITCH.md for the switch.
#
#   sudo ./deploy/install-switch.sh <path to the sandbox-adapter-gha binary>
#
# Run from adapters/gha (or an unpacked release dir with the same layout).
set -euo pipefail
cd "$(dirname "$0")/.."

bin="${1:-}"
[[ -n "$bin" && -x "$bin" ]] || { echo "usage: $0 <sandbox-adapter-gha binary>" >&2; exit 2; }
[[ $EUID -eq 0 ]] || { echo "run as root" >&2; exit 1; }
grep -q sysbox-runc <<<"$(docker info --format '{{json .Runtimes}}')" || { echo "sysbox-runc not registered in docker" >&2; exit 1; }
systemctl is-active --quiet sysbox || { echo "sysbox service not active" >&2; exit 1; }

install -m 0755 "$bin" /usr/local/bin/sandbox-adapter-gha
install -d -m 0755 /opt/sandbox-adapter-gha
install -m 0644 README.md SWITCH.md PARITY.md config.schema.json /opt/sandbox-adapter-gha/
install -m 0644 deploy/sandbox-adapter-gha.service /etc/systemd/system/sandbox-adapter-gha.service
install -d -m 0700 /etc/sandbox-adapter-gha
[[ -f /etc/sandbox-adapter-gha/config.yaml ]] || install -m 0600 deploy/config.example.yaml /etc/sandbox-adapter-gha/config.yaml

# Unprivileged service user (config `user: sandbox-adapter-gha`): Docker
# through the docker group (root-equivalent), no login, no home. A host that
# already has gha-scaleset can keep `user: gha-scaleset` instead.
id sandbox-adapter-gha >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin sandbox-adapter-gha
usermod -aG docker sandbox-adapter-gha
getent group gha-registry-cache >/dev/null && usermod -aG gha-registry-cache sandbox-adapter-gha
getent group gha-dns >/dev/null && usermod -aG gha-dns sandbox-adapter-gha

# Host runners with runner.sandbox.host.userns: gha-scaleset's reserved id
# block (the preflight checks this exact line).
for f in /etc/subuid /etc/subgid; do
  touch "$f"
  grep -qxF 'gha-host-runners:1879048192:4194304' "$f" || echo 'gha-host-runners:1879048192:4194304' >>"$f"
done

systemctl daemon-reload
echo
echo "Installed. Next (SWITCH.md has the full switch from gha-scaleset):"
echo "  1. edit /etc/sandbox-adapter-gha/config.yaml (or copy /etc/gha-scaleset/config.yaml: same keys)"
echo "  2. sandbox-adapter-gha -config /etc/sandbox-adapter-gha/config.yaml -check   (as root: also network + firewall)"
echo "  3. systemctl enable --now sandbox-adapter-gha && journalctl -fu sandbox-adapter-gha"
