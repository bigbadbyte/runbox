---
id: GHA-011
title: Runner resources - explicit min (admission + floors) and max (limits), host capacity, network shaping
state: TODO
owner: ""
priority: medium
depends: [GHA-009]
created: 2026-11-09
found-in: operator question - overcommit heavy (30-CPU) and normal pipelines on one server without dedicating hardware
---

# GHA-011 — Runner resources: `min` and `max`

## Context

- Per-runner resources today are **limits only**: `runner.cpus` (CFS quota),
  `memoryMB` (hard cap, no swap), `pidsLimit`, `diskMB` (ext4 image, sparse),
  `ioReadMBps`/`ioWriteMBps` (`io.max`), `ioWeight` (`io.weight`), plus slices
  for all runners / per profile (`limits.cpus`, `limits.memoryMB`).
- Nothing is reserved and nothing is admitted: a runner starts whenever
  `maxRunners` allows. Overcommitting CPU is fine (overlapping jobs share and
  slow down); overcommitting memory can end in the OOM killer, also hitting
  the prod containers on a shared server.
- No CPU share setting: overlapping jobs split CPU evenly whatever their
  size. No network limits at all. No IOPS limits.
- Goal of the operator: put rare heavy pipelines (e.g. 30 CPUs) and everyday
  ones on one machine (e.g. 32 cores) instead of dedicating hardware, and
  have a heavy job **wait** when the room isn't there instead of slowing or
  killing everything.

## Goal

1. Explicit per-runner `min` (guaranteed: admission + kernel floors) and
   `max` (limits) for every resource, in one place.
2. The daemon starts a runner only if every `min` fits into what the host
   has left; otherwise the job stays queued at GitHub (as at `maxRunners`).
3. Heavy runners can't be starved by a stream of small ones.
4. Network throughput min/max; disk IOPS max.

## Design

### Config

```yaml
host:                               # root only
  capacity: {cpus: auto, memoryMB: auto, diskMB: auto, netMbps: 1000}   # auto = detected
  reserve:  {cpus: 2, memoryMB: 8192, diskMB: 51200}                    # never given to runners (OS, prod)
runner:
  resources:
    min: {cpus: 8,  memoryMB: 16384, diskMB: 40960, netMbps: 200}       # guaranteed; admission
    max: {cpus: 30, memoryMB: 49152, diskMB: 81920, netMbps: 1000,      # limits (as today)
          ioReadMBps: 400, ioWriteMBps: 200, ioReadIOPS: 5000, ioWriteIOPS: 2000}
  priority: 10                      # who gets room first when several profiles wait (higher first)
```

- Keys per resource (each optional; unset `min` = 0 = no guarantee, unset
  `max` = unlimited): `cpus`, `memoryMB`, `diskMB`, `netMbps`; `max` also
  `ioReadMBps`, `ioWriteMBps`, `ioReadIOPS`, `ioWriteIOPS`, `pids`.
- `min <= max` per resource (validated); `min` without `max` means max = min
  for memory and disk (a guarantee must be capped to be bookable), unlimited
  for CPU and network (share the rest when idle).
- `host.allocatable = host.capacity - host.reserve` per resource.
  `capacity: auto` = detected (cores, MemTotal, free space of the runner
  disk's filesystem at start; network: link speed of the default route's
  interface, else must be set when any `netMbps` is used).
- Profiles: `resources.max.*` are ceilings (may only lower the root's, as
  today); `resources.min.*` are free (a profile may ask for more than the
  root's min, but not more than its own max); `priority` free.
- Old keys map to `max` and warn until 0.9.0: `runner.cpus` →
  `resources.max.cpus`, `memoryMB`, `pidsLimit` → `max.pids`, `diskMB`,
  `ioReadMBps`, `ioWriteMBps`. `runner.ioWeight` is replaced by the weight
  derived from `min` (below) and also warns. `limits.*` (slices) stay as
  they are: totals for the server / a profile, enforced by the kernel.

### Admission (min)

- The daemon keeps a ledger over all profiles: `inUse[r]` = sum of `min[r]`
  of every runner it tracks (idle, busy, pending removal: a runner keeps its
  booking until its container is confirmed gone, like the `maxRunners` slot).
- A runner starts only if for every resource `inUse + min <= allocatable`,
  in addition to `maxRunners` and the global budget. Otherwise the start is
  deferred; GitHub keeps the job queued; the daemon retries when a runner
  goes away (and on each tick).
- Accounting, not measurement: deterministic, no flapping. One safety net:
  memory admission also requires `MemAvailable >= min.memoryMB` (things
  outside the ledger, like prod containers, use memory too); refused starts
  log which resource was short.
- Adoption after a restart books the adopted runners at their profile's
  current `min`.
- Startup refuses a profile whose `min` alone exceeds `allocatable` (it could
  never start) and warns when the sum of all profiles' `minRunners x min`
  exceeds it (warm runners won't all fit).

### No starvation

- Waiting profiles are queued in `priority` order, then FIFO. While the head
  of the queue is waiting for room, profiles behind it may only start
  runners that would still leave the head's `min` free once the head's
  blockers finish (i.e. they can't take the room the head waits for). In
  practice: a 30-CPU job that is waiting stops new 4-CPU runners from
  starting until it got its room; running ones are never killed.
- Optional `resources.maxWait` per profile: after this, log a warning and
  expose it in metrics (no eviction).

### Floors while running (kernel)

| Resource | `min` | `max` |
|---|---|---|
| CPU | `cpu.weight` proportional to `min.cpus` (share under contention; idle CPU still usable by anyone) | CFS quota (`--cpus`) |
| Memory | `memory.low` = `min.memoryMB` (protected from reclaim) | `memory.max` (`--memory`), no swap |
| Disk space | booked in the ledger against free space; with `preallocate` the image is fully allocated | ext4 image size (`diskMB`) |
| Disk I/O | `io.weight` from `min.cpus` share (no hard floor exists in Linux) | `io.max` rbps/wbps/riops/wiops |
| Network | HTB class `rate` = `min.netMbps` | HTB class `ceil` = `max.netMbps` |

- `cpu.weight`/`memory.low` are set on the runner's cgroup after start
  (daemon has the cgroup path; with slices the parent slice gets the sum).
- Pinning cores (cpuset) is deliberately not used: it would waste idle
  cores, the opposite of the goal.

### Network shaping

- Egress (runner → world): HTB on the host side of the runner's veth (from
  the container's view that's its ingress, so it is the runner's
  *download* direction) and the runner's upload via an `ifb` redirect of the
  veth's ingress. Root class on the bridge = `allocatable.netMbps`.
- Classes per runner created at start, removed with the runner; leftovers
  cleaned at startup (by veth name / class id derived from the container).
- Needs `CAP_NET_ADMIN` in the dropped daemon when any `netMbps` is set
  (added to the kept capabilities only then).
- Spike first: tc/ifb with Sysbox veths, behaviour under the unprivileged
  daemon, accuracy and CPU cost of shaping at 1-10 Gbit/s.

### Metrics and logs

- `gha_scaleset_host_allocatable{resource}`, `..._host_booked{resource}`,
  `..._admission_deferred_total{profile,resource}`,
  `..._admission_wait_seconds` histogram (decision blocked → started), and
  the prep phase `admission` (rfc prep metrics) so the job wait shows it.
- Log line on every deferral: which resource, needed vs free, who holds it.

## Acceptance criteria

- [ ] Config `host.capacity/reserve`, `runner.resources.{min,max}`,
      `runner.priority`; schema, flags/env, `-print-config`, examples
      (incl. a heavy + normal profile on one host), old keys as aliases.
- [ ] Ledger + admission across profiles; deferral keeps jobs queued; booked
      until confirmed removal; adoption books.
- [ ] Anti-starvation by priority/FIFO; tests: a stream of small jobs can't
      delay a waiting heavy job indefinitely.
- [ ] `cpu.weight`, `memory.low`, IOPS limits applied and verified on a
      live runner.
- [ ] Network: spike, then HTB rate/ceil per runner, both directions, live
      measurement (iperf3 through the cache-free path).
- [ ] Metrics/logs above; README section with the k8s comparison.
- [ ] Live check on bbb-invoices: two 12-CPU-min profiles on 16 cores, second
      job waits until the first finishes, normal jobs keep their floor.

## Open points

- Naming: `runner.resources.{min,max}` (proposed: per runner, inherits like
  every runner key) vs a top-level `capacity.{min,max}`. `host.capacity`
  keeps "capacity" for what the server has.
- Per-job sizing is impossible with GitHub's flow (the job is known only
  after the runner is up); sizes are per profile/label. A future driver
  feature could read labels like `cpus-30` from the job request if GitHub
  ever exposes them before assignment.

## Completion
- Commit/PR:
- Date:
- Notes:
