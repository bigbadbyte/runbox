#!/bin/sh
# 07 - No config file: everything via flags and environment.
#
# Every key is a --<dotted.key> flag and a GHA_SCALESET_<KEY> env variable
# (dots -> underscores, upper-case). Precedence: defaults < file < env < flags.
# Lists are comma-separated; an empty value clears the list (--labels '').
#
# Handy for containers/systemd drop-ins and for overriding one value of a file:
#   gha-scaleset -config /etc/gha-scaleset/config.yaml --maxRunners 1
#
# Inspect the merged result without starting:  ... -print-config
# Validate config + docker + GitHub credentials: ... -check

export GHA_SCALESET_APP_PRIVATEKEYFILE=/etc/gha-scaleset/app.pem

exec gha-scaleset \
  --url https://github.com/bigbadbyte \
  --name bbb-ci \
  --labels self-hosted,linux,x64 \
  --maxRunners 4 \
  --app.clientID Iv23liEXAMPLEclient1 \
  --app.installationID 12345678 \
  --runner.cpus 4 \
  --runner.memoryMB 10240 \
  --volumes.shared.hostPath /srv/gha/shared \
  --volumes.repo.hostPath /srv/gha/repos \
  --volumes.repo.mountPath /mnt/repo \
  --volumes.workflow.hostPath /srv/gha/workflows \
  --logFormat json \
  "$@"
