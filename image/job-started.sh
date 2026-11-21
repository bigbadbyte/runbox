#!/bin/bash
# ACTIONS_RUNNER_HOOK_JOB_STARTED: runs before the job's first step.
#
# Per-job volumes (repo, workflow) are attached by gha-scaleset from the host
# when GitHub reports the job as started, which races with this hook. Wait until
# every one shows up, so no step ever writes into an empty placeholder.
# GHA_SCALESET_JOB_MOUNTS is a ':'-separated list of their mount points.
set -euo pipefail

# prep metrics (see gha-entrypoint): the job reached its runner. Best effort
# and silent: the file is prepared by the entrypoint; when it isn't there or
# writable the job must not see an error about it. The braces matter: a
# failing redirect reports its error before `2>/dev/null` of the same
# command applies.
phases=${GHA_PHASES_TEST:-/run/gha-phases} # tests: elsewhere
mark() { { printf '%s %s\n' "$1" "$(date +%s.%N)" >>"$phases"; } 2>/dev/null || true; }
mark job_hook

[[ -n "${GHA_SCALESET_JOB_MOUNTS:-}" ]] || { mark job_ready; exit 0; }
timeout=${RUNNER_VOLUME_WAIT_SECONDS:-${RUNNER_REPO_WAIT_SECONDS:-60}}
IFS=: read -r -a mounts <<<"$GHA_SCALESET_JOB_MOUNTS"

mountinfo=${GHA_MOUNTINFO_TEST:-/proc/self/mountinfo} # tests: a fake

attached() {
  # The placeholder is itself a bind mount; the volume is mounted on top of it,
  # so the mountpoint count rises from 1 to 2.
  [[ $(awk -v p="$1" '$5 == p' "$mountinfo" | wc -l) -ge 2 ]]
}

# Poll fast at first (the daemon usually attaches within a second once it
# processes the job's start) then back off, so the hook notices within tens
# of ms instead of rounding up to the slow poll (rfc GHA-035).
deadline=$((SECONDS + timeout))
i=0
while ((SECONDS <= deadline)); do
  missing=()
  for m in "${mounts[@]}"; do
    attached "$m" || missing+=("$m")
  done
  if ((${#missing[@]} == 0)); then
    echo "job volumes ready: ${mounts[*]}"
    mark job_ready
    exit 0
  fi
  if ((i < 40)); then
    sleep 0.05 # first ~2s: tight spin
  else
    sleep 0.5
  fi
  i=$((i + 1)) # not ((i++)): it is false when i is 0, and set -e then exits 1
done

echo "::error title=gha-scaleset::job volume(s) not attached within ${timeout}s: ${missing[*]}; failing the job instead of running without them (see gha-scaleset logs on the runner host)"
exit 1
