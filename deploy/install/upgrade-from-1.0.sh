#!/bin/bash
# Upgrade a runbox 1.0 host to this release in place (RFC 012), and back.
#
#   sudo ./runbox-<v>/deploy/upgrade-from-1.0.sh                 # dry run: checks, prints every step
#   sudo ./runbox-<v>/deploy/upgrade-from-1.0.sh --apply         # upgrade
#   sudo /usr/local/share/runbox/upgrade-from-1.0.sh --rollback  # back to 1.0
#
# On a host this script upgraded before, --apply takes the newer release's
# binaries (and restarts the units); --rollback still returns to 1.0.
#
# Options: --timeout SEC  drain wait (default 3600)
#          --force        remove runners still busy instead of waiting (kills their jobs)
#          --no-wait      don't wait for the scale set to listen after the start
#
# What changes: each 1.0 unit (runbox, runbox-dns, runbox-registry-cache,
# runbox-registry-cache-storage) gets one drop-in, 50-upgrade-from-1.0.conf,
# whose ExecStart runs sandbox-adapter-gha -instance runbox1 with the unit's
# own -config and subcommand. New binaries: sandbox-adapter-gha, runbox-agent
# and runbox (1.0's daemon binary becomes the runbox CLI; the gha-scaleset
# link moves to the adapter).
# What stays: the unit files and their drop-ins (state dirs, environment),
# every config file, the runner network, the firewall chains RUNBOX/RUNBOX-IN,
# slices, DNS and cache sockets and data, the metric names (runbox_*, and
# gha_scaleset_* while metrics.legacyNames is on), env RUNBOX_<KEY>, and the
# scale set on GitHub (queued jobs wait during the switch).
#
# Runners: neither daemon adopts the other's. The switch stops runbox (idle
# runners go) and waits until the busy ones finish; on timeout it starts the
# old daemon again and changes nothing. Backup: /var/backups/runbox/
# upgrade-from-1.0-<time>. A start that fails rolls back by itself.
set -euo pipefail

SD=/etc/systemd/system BIN=/usr/local/bin SHARE=/usr/local/share/runbox
BACKUPS=/var/backups/runbox DROPIN=50-upgrade-from-1.0.conf
LAST=$BACKUPS/upgrade-from-1.0.last
UNITS="runbox-registry-cache-storage runbox-registry-cache runbox-dns runbox" # start order
BINS="runbox runbox-agent sandbox-adapter-gha"
OLD_RUNNERS="label=io.bbb.gha-scaleset.managed=true"          # 1.0's (also the adapter's switch guard)
NEW_RUNNERS="label=io.bbb.sandbox.managed=true name=^runbox-" # the adapter's under -instance runbox1
mode=dry timeout=3600 force=0 wait=1

log() { echo "[upgrade-from-1.0] $*"; }
die() { log "error: $*" >&2; exit 1; }
run() {
  if [[ $mode == dry ]]; then log "would: $*"; else log "+ $*"; "$@"; fi
}

parse() {
  while [[ $# -gt 0 ]]; do
    case $1 in
      --apply) mode=apply ;;
      --rollback) mode=rollback ;;
      --force) force=1 ;;
      --no-wait) wait=0 ;;
      --timeout) timeout=$2; shift ;;
      -h | --help) awk 'NR > 1 && !/^#/ { exit } NR > 1 { sub(/^# ?/, ""); print }' "$0"; exit 0 ;;
      *) die "unknown option $1 (see --help)" ;;
    esac
    shift
  done
}

# argv <unit>: the unit's effective ExecStart command line (drop-ins applied).
argv() { systemctl show -p ExecStart --value "$1.service" | sed -n 's/.*argv\[\]=\([^;]*\) ;.*/\1/p' | head -1; }

# newexec <unit>: 1.0's ExecStart rewritten for the adapter: same -config,
# same subcommand and flags, runbox1's names.
newexec() {
  local a cfg="" prev="" rest=""
  # shellcheck disable=SC2046 # the argv words
  set -- $(argv "$1")
  shift
  for a in "$@"; do
    if [[ $prev == -config || $prev == --config ]]; then
      cfg=$a
    elif [[ $a == -config=* || $a == --config=* ]]; then
      cfg=${a#*=}
    elif [[ $a != -config && $a != --config ]]; then
      rest="$rest $a"
    fi
    prev=$a
  done
  [[ -n $cfg ]] || return 1
  echo "$BIN/sandbox-adapter-gha -instance runbox1 -config $cfg$rest"
}

# cfgof <unit>: the -config of the unit's (1.0) ExecStart.
cfgof() { newexec "$1" | sed -n 's/.* -config \([^ ]*\).*/\1/p'; }

present() { [[ -f $SD/$1.service ]]; }

# busy <filter words>: running containers matching every docker ps filter.
busy() {
  local f args=()
  for f in "$@"; do args+=(--filter "$f"); done
  docker ps -q "${args[@]}" --filter status=running 2>/dev/null | wc -l
}

# drain <filters>: wait until no matching runner runs (--force: remove
# them). On timeout restart runbox (the old daemon) and fail.
drain() {
  local filters=$1 n i=0
  # shellcheck disable=SC2086 # filter words
  while n=$(busy $filters) && [[ $n -gt 0 ]]; do
    if [[ $force == 1 ]]; then
      log "--force: removing $n busy runner(s)"
      local args=() f
      for f in $filters; do args+=(--filter "$f"); done
      docker ps -q "${args[@]}" --filter status=running | xargs -r docker rm -f >/dev/null
      continue
    fi
    if [[ $i -ge $timeout ]]; then
      log "runners still busy after ${timeout}s: starting runbox again, nothing changed"
      systemctl start runbox.service || true
      die "drain timed out (--timeout SEC, or --force to kill the jobs)"
    fi
    [[ $((i % 60)) -ne 0 ]] || log "waiting for $n busy runner(s) to finish ($filters)"
    sleep 5
    i=$((i + 5))
  done
}

# envrun <cmd...>: cmd with runbox.service's Environment and EnvironmentFiles.
envrun() {
  local envs files f
  envs=$(systemctl show -p Environment --value runbox.service)
  files=$(systemctl show -p EnvironmentFiles --value runbox.service | sed 's/ (ignore_errors=[a-z]*)//g')
  (
    set -a
    for f in $files; do
      # shellcheck disable=SC1090 # the unit's own files
      [[ ! -r $f ]] || . "$f"
    done
    # shellcheck disable=SC2086 # KEY=VALUE words, as systemd lists them
    exec env $envs "$@"
  )
}

# check10: this is a 1.0 host this release can take over.
check10() {
  present runbox || die "no runbox.service: a fresh host installs with install.sh"
  [[ ! -f $SD/gha-scaleset.service ]] || die "gha-scaleset 0.2x units are here: upgrade to 1.0 first (its migrate-1.0.0.sh)"
  local v
  v=$("$BIN/runbox" -version 2>/dev/null || true)
  [[ $v == 1.* ]] || die "$BIN/runbox reports '$v', want runbox 1.x"
  [[ $(argv runbox) == "$BIN/runbox "* || $(argv runbox) == "$BIN/gha-scaleset "* ]] ||
    die "runbox.service doesn't run $BIN/runbox: $(argv runbox)"
  command -v docker >/dev/null || die "docker is not installed"
}

# validate <src>: the new binary loads every unit's config as 1.0 runs it
# (secret files and env included), before anything changes.
validate() {
  local src=$1 u cfg
  cfg=$(cfgof runbox) || die "runbox.service has no -config"
  log "check $cfg with the new adapter (-instance runbox1)"
  envrun "$src/bin/sandbox-adapter-gha" -instance runbox1 -config "$cfg" -print-config >/dev/null ||
    die "$cfg does not load in this release (above); nothing changed"
  local svc
  for u in runbox-dns:dns runbox-registry-cache:registryCache; do
    present "${u%:*}" || continue
    svc=${u%:*}
    svc=${svc#runbox-}
    cfg=$(cfgof "${u%:*}") || die "${u%:*}.service has no -config"
    "$src/bin/sandbox-adapter-gha" -instance runbox1 -config "$cfg" "$svc-config" -key "${u#*:}.enabled" >/dev/null ||
      die "$cfg (${u%:*}) does not load in this release; nothing changed"
  done
}

# backup: binaries, units and their drop-ins, unit states; prints the dir.
backup() {
  local b u s
  b=$BACKUPS/upgrade-from-1.0-$(date -u +%Y%m%dT%H%M%SZ)
  mkdir -p "$b/bin" "$b/units"
  for s in $BINS gha-scaleset; do [[ ! -e $BIN/$s && ! -L $BIN/$s ]] || cp -a "$BIN/$s" "$b/bin/"; done
  for u in $UNITS; do
    present "$u" || continue
    cp -a "$SD/$u.service" "$b/units/"
    [[ ! -d $SD/$u.service.d ]] || cp -a "$SD/$u.service.d" "$b/units/"
    echo "$u $(systemctl is-enabled "$u.service" 2>/dev/null || true) $(systemctl is-active "$u.service" 2>/dev/null || true)" >>"$b/states"
  done
  echo "$b"
}

dropins() {
  local u x
  for u in $UNITS; do
    present "$u" || continue
    x=$(newexec "$u") || die "$u.service: no -config in its ExecStart"
    run mkdir -p "$SD/$u.service.d"
    log "$u: ExecStart=$x"
    [[ $mode == dry ]] ||
      printf '# upgrade-from-1.0.sh (RFC 012); --rollback removes it\n[Service]\nExecStart=\nExecStart=%s\n' "$x" \
        >"$SD/$u.service.d/$DROPIN"
  done
}

install_bins() {
  local src=$1 b
  for b in $BINS; do run install -m 0755 "$src/bin/$b" "$BIN/$b"; done
  # 1.0's alias of its daemon: now the adapter (runbox is the CLI)
  [[ ! -L $BIN/gha-scaleset ]] || run ln -sfn sandbox-adapter-gha "$BIN/gha-scaleset"
  run install -d -m 0755 "$SHARE"
  run install -m 0755 "$src/deploy/upgrade-from-1.0.sh" "$src/deploy/uninstall.sh" "$SHARE/"
  run install -m 0644 "$src/config.schema.json" "$src/VERSION" "$SHARE/"
}

# was_running <unit> <states file>: it ran (or was restarting) before.
# The storage unit is a oneshot that mounted the cache image: never
# restarted (its ExecStop unmounts what the running cache uses); the new
# ExecStart applies at the next boot.
was_running() {
  [[ $1 != runbox-registry-cache-storage ]] && grep -Eq "^$1 [a-z-]+ (active|activating|reloading)$" "$2"
}

# start_units <states file>: start what was active before, in order.
start_units() {
  local u
  run systemctl daemon-reload
  for u in $UNITS; do
    if was_running "$u" "$1"; then run systemctl restart "$u.service"; fi
  done
}

# listening <since epoch>: the adapter's scale set listens (90 s).
listening() {
  local i
  for i in $(seq 45); do
    grep -q 'msg=listening' < <(journalctl -u runbox.service --since "@$1" -o cat 2>/dev/null) && return 0
    systemctl is-active --quiet runbox.service || [[ $i -lt 5 ]] || return 1
    sleep 2
  done
  return 1
}

upgrade() {
  local src b t0
  src=$(cd "$(dirname "$0")/.." && pwd)
  [[ -x $src/bin/sandbox-adapter-gha ]] || die "run from the unpacked release ($src/bin/sandbox-adapter-gha missing)"
  if [[ -f $SD/runbox.service.d/$DROPIN ]]; then
    refresh "$src"
    return
  fi
  check10
  validate "$src"
  log "runbox $($BIN/runbox -version) -> $(cat "$src/VERSION"); busy 1.0 runners: $(busy $OLD_RUNNERS)"
  if [[ $mode == dry ]]; then
    dropins
    install_bins "$src"
    log "dry run: nothing changed (--apply to upgrade)"
    return
  fi
  b=$(backup)
  log "backup: $b"
  systemctl stop runbox.service
  drain "$OLD_RUNNERS"
  install_bins "$src"
  dropins
  echo "$b" >"$LAST"
  t0=$(date +%s)
  start_units "$b/states"
  if [[ $wait == 1 ]] && was_running runbox "$b/states" && ! listening "$t0"; then
    journalctl -u runbox.service --since "@$t0" -n 40 --no-pager >&2 || true
    log "the new daemon did not start listening: rolling back"
    restore "$b"
    die "upgrade rolled back (journal above)"
  fi
  log "upgraded to $(cat "$src/VERSION"); rollback: $SHARE/upgrade-from-1.0.sh --rollback"
}

# refresh <src>: an upgraded host takes a newer release: binaries only (the
# adapter adopts its own runners on restart); the 1.0 backup stays for
# --rollback.
refresh() {
  local src=$1 u
  log "upgraded before: update $($BIN/sandbox-adapter-gha -version 2>/dev/null) -> $(cat "$src/VERSION")"
  install_bins "$src"
  run systemctl daemon-reload
  for u in $UNITS; do
    [[ $u != runbox-registry-cache-storage ]] || continue
    if systemctl is-active --quiet "$u.service"; then run systemctl restart "$u.service"; fi
  done
  [[ $mode == dry ]] && log "dry run: nothing changed (--apply to update)" || log "updated to $(cat "$src/VERSION")"
}

# restore <backup>: 1.0's binaries, units and states back.
restore() {
  local b=$1 u s
  systemctl stop runbox.service || true
  drain "$NEW_RUNNERS"
  for u in $UNITS; do rm -f "$SD/$u.service.d/$DROPIN"; done
  for s in $BINS gha-scaleset; do
    rm -f "$BIN/$s"
    [[ ! -e $b/bin/$s && ! -L $b/bin/$s ]] || cp -a "$b/bin/$s" "$BIN/"
  done
  for u in $UNITS; do
    [[ ! -f $b/units/$u.service ]] || cp -a "$b/units/$u.service" "$SD/"
  done
  systemctl daemon-reload
  for u in $UNITS; do
    if was_running "$u" "$b/states"; then systemctl restart "$u.service"; fi
  done
  mv "$LAST" "$LAST.rolledback" 2>/dev/null || true
}

rollback() {
  [[ -f $LAST ]] || die "no upgrade to roll back ($LAST missing)"
  local b
  b=$(cat "$LAST")
  [[ -d $b ]] || die "backup $b is gone"
  log "roll back to the 1.0 in $b; busy runners of the new daemon: $(busy $NEW_RUNNERS)"
  if [[ $mode == dry ]]; then
    log "would stop runbox, wait for its busy runners, restore $b/bin and $b/units, start: $(awk '$3 ~ /^(active|activating|reloading)$/ {print $1}' "$b/states" | xargs)"
    return
  fi
  restore "$b"
  log "rolled back: $("$BIN/runbox" -version 2>/dev/null)"
}

main() {
  parse "$@"
  [[ $EUID -eq 0 ]] || die "run as root"
  command -v systemctl >/dev/null || die "systemd is required"
  if [[ $mode == rollback ]]; then rollback; else upgrade; fi
}

main "$@"
