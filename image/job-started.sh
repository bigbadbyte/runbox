#!/bin/bash
# ACTIONS_RUNNER_HOOK_JOB_STARTED: runs before the job's first step.
#
# Per-job volumes (repo, workflow) are attached by gha-scaleset from the host
# when GitHub reports the job as started, which races with this hook. Wait until
# every one shows up, so no step ever writes into an empty placeholder.
# GHA_SCALESET_JOB_MOUNTS is a ':'-separated list of their mount points.
set -euo pipefail

# prep metrics (see gha-entrypoint): the job reached its runner
mark() { printf '%s %s\n' "$1" "$(date +%s.%N)" >>/run/gha-phases 2>/dev/null || true; }
mark job_hook

[[ -n "${GHA_SCALESET_JOB_MOUNTS:-}" ]] || { mark job_ready; exit 0; }
timeout=${RUNNER_VOLUME_WAIT_SECONDS:-${RUNNER_REPO_WAIT_SECONDS:-60}}
IFS=: read -r -a mounts <<<"$GHA_SCALESET_JOB_MOUNTS"

attached() {
  # The placeholder is itself a bind mount; the volume is mounted on top of it,
  # so the mountpoint count rises from 1 to 2.
  [[ $(awk -v p="$1" '$5 == p' /proc/self/mountinfo | wc -l) -ge 2 ]]
}

for ((i = 0; i < timeout * 2; i++)); do
  missing=()
  for m in "${mounts[@]}"; do
    attached "$m" || missing+=("$m")
  done
  if ((${#missing[@]} == 0)); then
    echo "job volumes ready: ${mounts[*]}"
    mark job_ready
    exit 0
  fi
  sleep 0.5
done

echo "::error title=gha-scaleset::job volume(s) not attached within ${timeout}s: ${missing[*]}; failing the job instead of running without them (see gha-scaleset logs on the runner host)"
exit 1
