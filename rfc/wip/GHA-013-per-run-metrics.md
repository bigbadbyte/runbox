---
id: GHA-013
title: Per-run metrics - workflow run id on job_info, optional per-run histograms with TTL
state: WIP
owner: "dit-darius"
priority: medium
depends: [GHA-008, GHA-012]
created: 2026-11-11
found-in: operator request - tell 5 simultaneous runs of the same workflow apart in metrics
---

# GHA-013 — Per-run metrics

## Context

- Per-runner series carry `runner` (one ephemeral runner = one job) and
  `repo, workflow, job`; `gha_scaleset_runner_job_info{run_id}` carries
  GitHub's **job id** (UUID), not the **workflow run id** from the run URL.
  The scale set messages also deliver `workflowRunId` and `eventName`; no run
  attempt.
- Job history (`gha_scaleset_job_*`, `gha_scaleset_job_container_*`) is per
  repo/workflow/job, not per run. Five runs of one workflow merge into one
  histogram; nothing tells which run used what after the runners are gone.
- A run label on those histograms is unbounded: measured ~480 exported
  series per run (4 jobs) at ~170 B each in the daemon, never dropped.

## Design

### Always on (no extra series)

`gha_scaleset_runner_job_info` gains `workflow_run_id` (the number in
`/actions/runs/<id>`), `event`, `job_id` (GitHub job id); `run_id` (the old
job id label) stays one release, then goes. One series per live runner, as
before. Join: `<runner series> * on(runner) group_left(workflow_run_id) gha_scaleset_runner_job_info`.

### Optional per-run histograms

```yaml
metrics:
  perRun:
    enabled: false   # default off: high cardinality, the admin opts in
    ttl: 24h         # a run's series are dropped this long after its job ended
    maxRuns: 2000    # cap on runs kept; oldest dropped first (logged)
```

- A separate family, so the existing histograms and everything built on
  them stay unchanged: `gha_scaleset_run_job_<name>` for every
  `gha_scaleset_job_<name>` (cpu_seconds, memory_peak_bytes, io_bytes,
  network_bytes, disk_used_bytes) and `gha_scaleset_run_job_container_<name>`
  (cpu_seconds, memory_peak_bytes), same buckets, labels of the original
  plus `workflow_run_id`, `event`.
- No run attempt label: the scale set messages don't carry one.
- Observed together with the existing ones (runner removal); one
  observation per job.
- Expiry: per job, `ttl` after its observation; `maxRuns` counts distinct
  `workflow_run_id`s, oldest (by last observation) evicted first.
- Persisted to `<state dir>/per-run-metrics.json` (observations, not buckets) and
  re-exported at start, so a restart doesn't drop runs inside their TTL.
- Not bounded by this: Prometheus keeps scraped series for its own
  retention. Documented with the cost formula
  (jobs within ttl x ~85 series; the daemon stores observations, ~2 KiB per job) and a
  relabel snippet to drop the family.

## Acceptance criteria

- [x] `job_info` with `workflow_run_id`, `event`, `job_id` (+ `run_id` kept).
- [x] `metrics.perRun.{enabled,ttl,maxRuns}`: config, schema, flags/env,
      `-print-config`, examples (99-advanced, 12), README.
- [x] `gha_scaleset_run_job_*` families, same buckets, expiry by TTL and cap,
      persisted across restarts; tests for all three.
- [x] Measured (TestPerRunCost): ~85 series, ~2 KiB daemon memory, ~18 KiB scrape per job; documented.
- [ ] Live check on bbb-invoices: two runs of the same workflow at once
      are distinguishable by `workflow_run_id`; series gone after a short TTL.

## Completion
- Commit/PR:
- Date:
- Notes:
