---
id: GHA-013
title: Per-run metrics - run ids on job_info and (opt-in) runner series, per-run histograms with TTL, exemplars, native histograms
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

### Run labels on runner series (`metrics.runLabels`, default off)

```yaml
metrics:
  runLabels: false   # true: workflow_run_id, job_id, event on every runner_* series
```

- `workflow_run_id`, `job_id`, `event` on every `gha_scaleset_runner_*` and
  `gha_scaleset_runner_container_*` series (not on `job_info`, which has
  them anyway), so no `job_info` join is needed.
- No extra series in the daemon: a runner runs one job, so the labels have
  the runner's lifetime. They are `""` while a runner is idle; an idle runner
  that picks up its job starts new series (the idle part keeps `""`).
- Off by default: it renames the label set of every runner series, which
  breaks recording rules / dashboards matching on exact label sets.

### Exemplars (`metrics.exemplars`, default on)

- Every observation of the label-free histograms carries an exemplar
  `{workflow_run_id, runner}` (+ `event` if it fits the 128-rune limit):
  `gha_scaleset_job_*`, `gha_scaleset_job_container_*`,
  `gha_scaleset_job_duration_seconds`, `gha_scaleset_job_queue_seconds`,
  `gha_scaleset_runner_startup_seconds`, `gha_scaleset_runner_prep_seconds`,
  `gha_scaleset_runner_prep_phase_seconds`. Not on `run_job_*` (the run is a
  label there).
- No series. Exposed only in the OpenMetrics format, so `/metrics` serves
  OpenMetrics when the scraper asks for it (Prometheus does by default;
  same sample names, all counters already end in `_total`). Stored only by
  Prometheus with `--enable-feature=exemplar-storage`; otherwise ignored.
- Off: no exemplars and plain text format only, exactly as before.
- Side effect of OpenMetrics: `le="16.0"` instead of `le="16"`. Prometheus 3
  normalises it; Prometheus 2 starts new `_bucket` series once (queries via
  `histogram_quantile` / `sum by (le)` unaffected). Documented; `false`
  restores the text format.

### Native histograms (`metrics.nativeHistograms`, default off)

- Off: classic histograms only (`_bucket{le}`, `_sum`, `_count`), as now.
- On: every histogram (the ones above plus `run_job_*`) also carries a
  native form (schema 3, ~9% bucket width; zero bucket for 0). The classic
  buckets stay in the same histogram, so nothing breaks: the native part
  exists only in the protobuf exposition, which only native-histogram
  aware scrapers request. Text scrapers (vmagent, Vector, curl) see no
  difference. Prometheus: `--enable-feature=native-histograms` (2.40+),
  keep `_bucket` with `always_scrape_classic_histograms: true`.
- Per job the native form is 1 series per label set instead of ~13 in a
  native-aware TSDB; daemon memory/scrape are about the same (both forms
  are exported).

### Job summary log line (always)

One `job summary` info line when a runner that ran a job is removed:
`run`, `event`, `repo`, `workflow`, `job`, `runner`, `job_mode`, `cpu_s`,
`mem_peak`, `io_read`, `io_write`, `net_rx`, `net_tx`, `disk`, so per-run
numbers survive in the journal without any metrics setting.

## Acceptance criteria

- [x] `job_info` with `workflow_run_id`, `event`, `job_id` (+ `run_id` kept).
- [x] `metrics.perRun.{enabled,ttl,maxRuns}`: config, schema, flags/env,
      `-print-config`, examples (99-advanced, 12), README.
- [x] `gha_scaleset_run_job_*` families, same buckets, expiry by TTL and cap,
      persisted across restarts; tests for all three.
- [x] Measured (TestPerRunCost): ~85 series, ~2 KiB daemon memory, ~18 KiB scrape per job; documented.
- [x] `metrics.runLabels` (off): labels on runner and runner_container
      series; tests on/off.
- [x] `metrics.exemplars` (on): exemplars on job_*, job_container_*, job
      duration/queue, runner startup/prep; OpenMetrics negotiated; off = text
      format and no exemplars, as before; sample names identical in both formats.
- [x] `metrics.nativeHistograms` (off): native + classic in the same
      histogram for all histograms incl. run_job_*; text exposition unchanged.
- [x] `job summary` log line on runner removal.
- [x] Config, schema, flags/env, `-print-config`, examples, README for all three.
- [ ] Live check on bbb-invoices: two runs of the same workflow at once
      are distinguishable by `workflow_run_id`; series gone after a short TTL.

## Completion
- Commit/PR: 0.9.0 (1c68146): job_info ids, perRun; 0.10.0: runLabels, exemplars, nativeHistograms, job summary log
- Live check pending.
- Commit/PR (final):
- Date:
- Notes:
