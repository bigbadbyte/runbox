#!/bin/bash
# Root helper for gha-gateway.service (ExecStartPre=+): prepares the cache
# directory and, when gateway.storage.image is set, a hard-capped ext4 image of
# exactly the configured limit, loop-mounted at gateway.dir. Idempotent.
#
#   gateway-storage.sh <config.yaml>
#
# The limit must be set explicitly for the image (the default min(...) rule
# depends on free space and would change on every start; see rfc GHA-006 §5).
# Growing an existing image (larger limit) is done online with resize2fs;
# shrinking is refused (stop the gateway, move or delete the image).
set -euo pipefail
CFG=${1:?config}
BIN=${GHA_SCALESET_BIN:-/usr/local/bin/gha-scaleset}
USER_=${GHA_GATEWAY_USER:-gha-gateway}

val() { "$BIN" gateway-config -config "$CFG" -key "$1"; }
DIR=$(val gateway.dir)
IMG=$(val gateway.storage.image)
LIMIT=$(val gateway.storage.limitBytes)
PREALLOC=$(val gateway.storage.preallocate)

install -d -m 0750 -o "$USER_" -g "$USER_" "$DIR"
[[ -n "$IMG" ]] || exit 0

[[ "$LIMIT" -gt 0 ]] || { echo "gateway.storage.image needs an explicit gateway.storage.limit" >&2; exit 1; }
if [[ ! -e "$IMG" ]]; then
  install -d -m 0750 "$(dirname "$IMG")"
  if [[ "$PREALLOC" == true ]]; then
    fallocate -l "$LIMIT" "$IMG"
  else
    truncate -s "$LIMIT" "$IMG"
  fi
  chmod 0600 "$IMG"
  mkfs.ext4 -q -F -L gha-cache -m 0 "$IMG"
  echo "created $IMG ($LIMIT bytes, preallocate=$PREALLOC)"
fi
size=$(stat -c %s "$IMG")
if [[ "$LIMIT" -gt "$size" ]]; then
  if [[ "$PREALLOC" == true ]]; then fallocate -l "$LIMIT" "$IMG"; else truncate -s "$LIMIT" "$IMG"; fi
  grew=1
elif [[ "$LIMIT" -lt "$size" ]]; then
  echo "refusing to shrink $IMG ($size -> $LIMIT bytes); stop the gateway and recreate it" >&2
  exit 1
fi
if ! mountpoint -q "$DIR"; then
  mount -o loop,nodev,nosuid,noexec "$IMG" "$DIR"
fi
if [[ "${grew:-0}" == 1 ]]; then
  loop=$(findmnt -n -o SOURCE --target "$DIR")
  losetup -c "$loop" && resize2fs "$loop" >/dev/null && echo "grew $IMG to $LIMIT bytes"
fi
chown "$USER_:$USER_" "$DIR"
chmod 0750 "$DIR"
