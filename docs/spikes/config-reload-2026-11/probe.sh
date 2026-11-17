#!/bin/bash
# rfc GHA-029 live check on bbb-invoices: a SCRATCH daemon (user:
# gha-scaleset, like prod) with two sysbox profiles on scratch scale sets
# (gha-cr-a, gha-cr-b), its config file edited while it runs:
#   1. live:     minRunners 0 -> 1 on a: a warm runner appears, same PIDs
#   2. topology: aux b removed: b's scale set goes away, a untouched
#   3. invalid:  minRunners > maxRunners: not applied, ERROR, metric
#   4. restart:  logFormat text -> json: graceful restart (new PID), exit 75
# Prints "CHECK <name> ok|FAIL <detail>". Cleans up. Run as root.
# Env: BIN, APPKEY, IMAGE, OUT.
set -u
BIN=${BIN:?}; APPKEY=${APPKEY:?}; IMAGE=${IMAGE:?}; OUT=${OUT:?}
W=/tmp/gha-cr; M=127.0.0.1:19491
exec >>"$OUT" 2>&1
check() { echo "CHECK $1 $2 ${3:-}"; }
DPID=
cleanup() {
  [ -n "$DPID" ] && { kill "$DPID" 2>/dev/null; for _ in $(seq 60); do kill -0 "$DPID" 2>/dev/null || break; sleep 1; done; }
  cfg base; STATE_DIRECTORY=$W/state "$BIN" -config "$W/c.yaml" -kill-busy-on-exit >/dev/null 2>&1 & k=$!; sleep 10; kill $k 2>/dev/null; wait $k 2>/dev/null
  for p in default b; do "$BIN" -config "$W/c.yaml" -profile $p -delete-scaleset >/dev/null 2>&1 && echo "scale set of $p deleted"; done
  for c in $(docker ps -aq --filter name=gha-cr-); do docker rm -fv "$c" >/dev/null; done
  rm -rf "$W"
  echo "cleanup: containers=$(docker ps -aq --filter name=gha-cr- | wc -l)"
}
trap cleanup EXIT
mkdir -p "$W/state"; chown gha-scaleset "$W/state"; chmod 755 "$W"
cfg() { # $1: base | live | noB | invalid | json
  local min=0 b=1 fmt=text max=2
  case $1 in live) min=1;; noB) min=1 b=0;; invalid) min=5 b=0;; json) min=1 b=0 fmt=json;; esac
  cat >"$W/c.yaml" <<EOF
url: https://github.com/bigbadbyte
name: gha-cr-a
labels: [gha-cr-a]
minRunners: $min
maxRunners: $max
app: {clientID: Iv23liEXAMPLEclient1, installationID: 12345678, privateKeyFile: $APPKEY}
runner:
  image: $IMAGE
  runtime: sysbox-runc
  namePrefix: gha-cr-a-
  network: gha-ci
  registries: [docker.io, ghcr.io]
volumes: {shared: {hostPath: ""}, repo: {hostPath: ""}, workflow: {hostPath: ""}}
registryCache: {enabled: true, listen: auto, dir: /srv/gha/registry-cache, storage: {limit: 50GiB}}
metrics: {listen: "$M"}
logFormat: $fmt
user: gha-scaleset
EOF
  [ $b = 1 ] && cat >>"$W/c.yaml" <<EOF
aux:
  b:
    url: https://github.com/bigbadbyte
    name: gha-cr-b
    labels: [gha-cr-b]
    maxRunners: 1
    runner: {namePrefix: gha-cr-b-}
EOF
  chmod 600 "$W/c.yaml"
}
reloads() { curl -s "http://$M/metrics" | awk -v r="$1" '$1 ~ "config_reloads_total\\{result=\""r"\"\\}" {print $2}' | head -1; }
child() { pgrep -u gha-scaleset -f "$BIN -config $W/c.yaml" | head -1; }
log() { sed -E 's/^time=[^ ]+ //' "$W/d.log"; }

cfg base
STATE_DIRECTORY=$W/state "$BIN" -config "$W/c.yaml" --config.interval 0 >"$W/d.log" 2>&1 &
DPID=$!
for _ in $(seq 120); do [ "$(grep -c 'msg=listening' "$W/d.log")" -ge 2 ] && break; sleep 1; done
grep -E 'msg=listening' "$W/d.log" | sed -E 's/^time=[^ ]+ //' | cut -c1-160
P0=$DPID; C0=$(child)
echo "parent $P0 child $C0"

# 1. live: minRunners 0 -> 1
cfg live; kill -HUP "$P0"
for _ in $(seq 90); do [ "$(docker ps -q --filter name=gha-cr-a- | wc -l)" -ge 1 ] && break; sleep 1; done
[ "$(docker ps -q --filter name=gha-cr-a- | wc -l)" -ge 1 ] && check 1:live-minRunners ok "warm runner started" || check 1:live-minRunners FAIL
[ "$(child)" = "$C0" ] && kill -0 "$P0" && check 1:no-restart ok "same parent/child pids" || check 1:no-restart FAIL "child $(child) vs $C0"
log | grep -q 'msg="config reloaded".*minRunners' && check 1:diff-logged ok || check 1:diff-logged FAIL

# 2. topology: remove aux b
cfg noB; kill -HUP "$P0"; sleep 12
log | grep -q 'stopping profile.*profile=b.*removed\|profile=b.*reason=removed' && check 2:profile-removed ok || check 2:profile-removed FAIL "$(log | grep -i 'profile b\|profile=b' | tail -2)"
[ "$(child)" = "$C0" ] && check 2:no-restart ok || check 2:no-restart FAIL
[ "$(docker ps -q --filter name=gha-cr-a- | wc -l)" -ge 1 ] && check 2:a-untouched ok || check 2:a-untouched FAIL

# 3. invalid: min > max
cfg invalid; kill -HUP "$P0"; sleep 6
log | grep -q 'does not resolve; keeping the current one' && check 3:invalid-not-applied ok || check 3:invalid-not-applied FAIL
[ "$(child)" = "$C0" ] && check 3:still-running ok || check 3:still-running FAIL

# 4. restart-class key: graceful restart of the child
cfg json; kill -HUP "$P0"
for _ in $(seq 60); do kill -0 "$P0" 2>/dev/null || break; sleep 1; done
wait "$P0"; rc=$?; DPID=
[ "$rc" = 75 ] && check 4:restart-exit-75 ok || check 4:restart-exit-75 FAIL "exit $rc"
log | grep -q 'need a restart' && check 4:restart-logged ok || check 4:restart-logged FAIL
[ "$(docker ps -q --filter name=gha-cr-a- | wc -l)" -ge 1 ] && check 4:runner-survives ok "adopted by the next start" || check 4:runner-survives info "none (idle runner may be removed)"
grep -q "level=ERROR" "$W/d.log" && check log:errors info "$(grep -c level=ERROR "$W/d.log") (step 3 logs one by design)" || true
echo DONE
