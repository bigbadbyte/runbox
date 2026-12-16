#!/usr/bin/env bash
# GitHub soak (RFC 011 goal 5): push an empty commit to the lib-devops test
# branch N times, wait for each run of suite-gh/rbxsoak-features.yml (on the
# branch as .github/workflows/), report every job's conclusion, then count
# leftover runner containers.
#
#   ./gh-soak.sh [rounds]     (as a user that may sudo; default 5)
#
# RBXGH_REPO: a clone of lib-devops checked out on the branch, owned by
# RBXGH_GIT_USER, who pushes with RBXGH_SSH_KEY. The token
# (/etc/rbxsoak/github.token) only reads the Actions API.
set -u
n=${1:-5}
R=${RBXGH_REPO:-/tmp/opencode/ld/repo}
U=${RBXGH_GIT_USER:-bbb}
K=${RBXGH_SSH_KEY:-/home/bbb/.ssh/id_rsa}
B=${RBXGH_BRANCH:-claude/rbxsoak}
A=https://api.github.com/repos/bigbadbyte/lib-devops/actions
T=$(sudo -n cat /etc/rbxsoak/github.token)
api() { curl -sS -H "Authorization: Bearer $T" "$@"; }
g() { sudo -n -u "$U" env GIT_SSH_COMMAND="ssh -i $K -o BatchMode=yes" git -C "$R" "$@"; }
fails=0
cd /tmp || exit 1
for r in $(seq "$n"); do
  g -c user.name='claude (wisp agent)' -c user.email=claude@localhost commit -q --allow-empty -m "rbxsoak: soak round $r"
  g push -q origin "$B"
  sha=$(g rev-parse HEAD)
  id=""
  for _ in $(seq 40); do
    id=$(api "$A/runs?branch=$B&head_sha=$sha" | jq -r '.workflow_runs[0].id // empty')
    [ -n "$id" ] && break
    sleep 5
  done
  for _ in $(seq 80); do
    [ "$(api "$A/runs/$id" | jq -r .status)" = completed ] && break
    sleep 15
  done
  c=$(api "$A/runs/$id" | jq -r .conclusion)
  jobs=$(api "$A/runs/$id/jobs" | jq -c '[.jobs[]|.name+":"+(.conclusion//.status)]')
  [ "$c" = success ] || fails=$((fails + 1))
  echo "round $r run $id: $c $jobs"
done
sleep 60
left=$(sudo -n docker ps -a --filter name=rbxgh- --format '{{.Names}}' | wc -l)
echo "done: $n rounds, $fails failed, $left runner containers left"
