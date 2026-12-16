#!/bin/sh
# Remove what deploy/install.sh installed (RFC 012): units, binaries, users,
# config, state, the runner network and its firewall chains, runner
# containers. The scale set is deleted from GitHub first (--keep-scaleset:
# leave it; queued jobs then wait for the next install).
#
#   sudo /usr/local/share/runbox/uninstall.sh [--keep-scaleset] [--keep-config] [--dry-run]
#
# Refuses a runbox 1.0 host (its runbox.service runs /usr/local/bin/runbox
# as the daemon): 1.0 is removed or rolled back with its own tools.
set -eu

PREFIX="${RUNBOX_PREFIX:-}"
ETC="$PREFIX/etc/runbox" BIN="$PREFIX/usr/local/bin" UNITS="$PREFIX/etc/systemd/system"
SHARE="$PREFIX/usr/local/share/runbox"
keepset=0 keepcfg=0 dry=0

die() { echo "uninstall: $*" >&2; exit 1; }
say() { echo "==> $*"; }
run() {
  if [ "$dry" = 1 ]; then echo "  + $*"; else "$@"; fi
}
# try: run, ignoring failure (the thing may already be gone).
try() {
  if [ "$dry" = 1 ]; then echo "  + $*"; else "$@" >/dev/null 2>&1 || true; fi
}

parse() {
  while [ $# -gt 0 ]; do
    case "$1" in
      --keep-scaleset) keepset=1 ;;
      --keep-config) keepcfg=1 ;;
      --dry-run) dry=1 ;;
      -h | --help) sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
      *) die "unknown option $1" ;;
    esac
    shift
  done
}

# ours: runbox.service is absent or this release's (runs sandbox-adapter-gha).
guard() {
  [ "$dry" = 1 ] || [ "$(id -u)" = 0 ] || die "run as root (sudo)"
  u="$UNITS/runbox.service"
  if [ -f "$UNITS/runbox.service.d/50-upgrade-from-1.0.conf" ]; then
    die "upgraded from runbox 1.0: $SHARE/upgrade-from-1.0.sh --rollback first, then remove 1.0 with its own tools"
  fi
  if [ -f "$u" ] && ! grep -q '^ExecStart=.*sandbox-adapter-gha' "$u"; then
    die "$u is runbox 1.0's (not installed by deploy/install.sh): refusing"
  fi
  [ -f "$SHARE/VERSION" ] || [ -f "$u" ] || die "runbox is not installed here ($SHARE/VERSION missing)"
}

stop_units() {
  for s in runbox-server runbox runbox-registry-cache runbox-registry-cache-storage runbox-dns; do
    try systemctl disable --now "$s.service"
  done
  if [ "$keepset" = 0 ] && [ -f "$ETC/config.yaml" ]; then
    say "delete the scale set from GitHub"
    # shellcheck disable=SC2016 # expanded by the inner shell
    run sh -c 'set -a; [ ! -r "$1/github.env" ] || . "$1/github.env"; exec "$2" -instance runbox1 -config "$1/config.yaml" -delete-scaleset -profile default' \
      sh "$ETC" "$BIN/sandbox-adapter-gha" || echo "uninstall: scale set not deleted (delete it on GitHub)" >&2
  fi
}

# host_state: runner containers, network, firewall chains (runbox1's names).
host_state() {
  if command -v docker >/dev/null 2>&1; then
    ids=$(docker ps -aq --filter label=io.github.bigbadbyte.runbox.managed=true --filter name=rbx- 2>/dev/null || true)
    for n in runbox- rbxserver-; do ids="$ids $(docker ps -aq --filter "name=^$n" 2>/dev/null || true)"; done
    for id in $ids; do try docker rm -f "$id"; done
    try docker network rm runbox rbxserver-ci
  fi
  for ipt in iptables ip6tables; do
    command -v "$ipt" >/dev/null 2>&1 || continue
    # the jumps carry -i <bridge>: delete each rule as -S lists it
    "$ipt" -S 2>/dev/null | grep -E -- '^-A (DOCKER-USER|INPUT) .*-j RUNBOX(-IN)?$' | sed 's/^-A /-D /' |
      while read -r rule; do
        # shellcheck disable=SC2086 # the rule's words
        try "$ipt" $rule
      done
    for c in RUNBOX RUNBOX-IN; do
      try "$ipt" -F "$c"
      try "$ipt" -X "$c"
    done
  done
}

files() {
  for s in runbox runbox-dns runbox-registry-cache runbox-registry-cache-storage runbox-server; do
    run rm -f "$UNITS/$s.service"
  done
  try systemctl daemon-reload
  run rm -f "$BIN/runbox" "$BIN/runbox-agent" "$BIN/sandbox-adapter-gha"
  cache="$PREFIX/srv/runbox/registry-cache"
  ! mountpoint -q "$cache" 2>/dev/null || try umount "$cache"
  run rm -rf "$PREFIX/var/lib/runbox" "$PREFIX/var/lib/runbox-server" "$PREFIX/var/lib/runbox-host-runners" \
    "$PREFIX/var/lib/runbox-dns" "$cache" "$cache.img"
  for f in "$PREFIX/etc/subuid" "$PREFIX/etc/subgid"; do
    [ ! -f "$f" ] || run sed -i '/^runbox-host-runners:1879048192:4194304$/d' "$f"
  done
  [ "$keepcfg" = 1 ] || run rm -rf "$ETC"
  for u in runbox runbox-dns runbox-registry-cache; do
    ! id "$u" >/dev/null 2>&1 || try userdel "$u"
  done
  run rm -rf "$SHARE"
}

main() {
  parse "$@"
  guard
  [ "$dry" = 0 ] || say "dry run: nothing is changed"
  stop_units
  host_state
  files
  say "runbox removed"
}

main "$@"
