#!/bin/sh
# 18 - Config from git, reloaded in-process (rfc GHA-029).
#
# Bootstrap a host with only the binary, its secrets in env, and this
# command. The config document lives in a repository; gha-scaleset fetches
# it at start and every config.interval (and on SIGHUP: systemctl reload),
# writes it to -config (0600, the fallback when git is unreachable) and
# applies changes without a restart where possible (see -h "Config reload").
#
# config.* is command line / env only: a config file can't set it.
# Never put secrets in the repository: reference host files, or set them in
# env (the App key, runner image password, the source token below).
#
# As a systemd drop-in (systemctl edit gha-scaleset):
#   [Service]
#   Environment=GHA_SCALESET_CONFIG_SRC_TYPE=git
#   Environment=GHA_SCALESET_CONFIG_SRC_URL=https://github.com/bigbadbyte/infra
#   Environment=GHA_SCALESET_CONFIG_SRC_PATH=hosts/bbb-invoices/gha-scaleset.yaml
#   EnvironmentFile=/etc/gha-scaleset/secrets.env   # GHA_SCALESET_CONFIG_SRC_SECRET=..., 0600

# Fine-grained GitHub token, Contents: read on that one repository.
export GHA_SCALESET_CONFIG_SRC_SECRET="${GHA_SCALESET_CONFIG_SRC_SECRET:?}"
# The App key in env too, so the repository can say nothing about it.
export GHA_SCALESET_APP_PRIVATEKEY="${GHA_SCALESET_APP_PRIVATEKEY:?}"

exec gha-scaleset \
  -config /etc/gha-scaleset/config.yaml \
  --config.src.type git \
  --config.src.url https://github.com/bigbadbyte/infra \
  --config.src.ref main \
  --config.src.path hosts/bbb-invoices/gha-scaleset.yaml \
  --config.src.origins 'https://github\.com/bigbadbyte/infra' \
  --config.interval 5m \
  --config.timeout 30s \
  "$@"

# SSH instead of HTTPS (deploy key, read-only):
#   --config.src.url git@github.com:bigbadbyte/infra.git
#   --config.src.secretFile /etc/gha-scaleset/deploy-key   (or GHA_SCALESET_CONFIG_SRC_SECRET)
#   --config.src.knownHosts /etc/gha-scaleset/known_hosts  (ssh-keyscan github.com, verified)
#   --config.src.identity git
