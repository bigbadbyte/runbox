---
id: GHA-012
title: Metrics per nested container (job container, services, docker run) and host vs container jobs
state: WIP
owner: "dit-darius"
priority: medium
depends: [GHA-008]
created: 2026-11-09
found-in: operator question - which container of a job uses the resources; filter jobs that run in a container
---

# GHA-012 — Nested container metrics

## Context

- Per-runner metrics (GHA-008) read the runner's cgroup
  (`system.slice/docker-<runner>.scope`). Containers started inside the job
  run on the runner's private dockerd, whose cgroups are children of the
  runner's (`.../docker-<runner>.scope/docker/<nested id>`), so the runner
  totals already include them (verified: a nested container burning a core
  shows in the runner's `cpu.stat`). There is no breakdown per nested
  container, and no way to tell jobs that ran in a `container:` image from
  jobs that ran on the runner itself ("host").
- The runner's private Docker data is on the host:
  `/var/lib/sysbox/docker/<runner id>/containers/<id>/config.v2.json` (or
  the runner's disk image dir with `runner.diskMB`), with name, image,
  labels, entrypoint, state.
- actions/runner (DockerCommandManager, ContainerInfo) creates job and
  service containers named `<alias>_<sanitized image>_<6 hex>` with a label
  key = first 6 hex chars of sha256(`.runner`), the same for all containers
  of that runner; the job container's entrypoint is `tail -f /dev/null`.
  Containers a step starts (docker run, compose, buildx) carry neither.

## Design

### Classification

Per nested container, `role`:

| role | how it is recognised |
|---|---|
| `job` | runner label (a label key of exactly 6 lower-case hex chars) and entrypoint `tail`/args `-f /dev/null` |
| `service` | runner label, not the job container; `service` label = the alias (name prefix up to the first `_`) |
| `step` | everything else (docker run, compose, buildx, `docker://` steps from the runner... see below) |

`uses: docker://` steps and Docker container actions are run by the runner
with `docker run --label <runner label>` too; they have no `tail` entrypoint
and the alias is empty, so they get `role=action`.

Per job, `mode`: `container` if a `job`-role container existed during the
job, else `host`. Known once the job container started; recorded when the
runner is removed (histograms) and live from the first scrape after it
appears (`gha_scaleset_runner_job_info{mode}`).

### Series

Live (segment `runners`), labelled like the runner series plus
`container` (name), `image`, `role`, `service` (alias or ""):

- `gha_scaleset_runner_container_cpu_seconds_total{mode=user|system}`
- `gha_scaleset_runner_container_memory_bytes{type=anon|file}`, `..._memory_peak_bytes`
- `gha_scaleset_runner_container_io_bytes_total{op}`
- `gha_scaleset_runner_container_pressure_seconds_total{resource,kind}`

Network: nested containers share the runner's interface (bridge inside the
runner); per-container network counters would need reading each nested
netns — out of scope, runner totals stay.

`gha_scaleset_runner_job_info` gains `mode="host|container"`. Per-job
histograms (`gha_scaleset_job_*`) gain `mode`, so dashboards can filter
`mode="host"` / `mode="container"`. New per-job histograms per nested
container role/image: `gha_scaleset_job_container_{cpu_seconds,memory_peak_bytes}{repo,workflow,job,mode,role,image}`,
observed when the runner is removed (from the last sample of each nested
container seen during the job; containers that ended earlier are kept from
their last sample).

Cardinality: series exist only while the runner exists; image labels are
normalised (`docker.io/library/` stripped, digests cut to 12 chars); max
nested containers tracked per runner: 50 (more are summed into
`container="_other"`).

## Acceptance criteria

- [ ] Classification from config.v2.json (job/service/action/step), tests
      with fixtures written the way actions/runner writes them.
- [ ] Live per-container series; runner totals unchanged.
- [ ] `mode` on job_info and job histograms; per-job container histograms.
- [ ] Works with `runner.diskMB` (Docker data in the disk image dir).
- [ ] Live check: a workflow with a `container:` job + a service + a
      `docker run` step, and a plain job; series and `mode` as expected.
- [ ] README metrics section.

## Completion
- Commit/PR:
- Date:
- Notes:
