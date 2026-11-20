---
id: GHA-032
title: Cloned volumes - each runner gets a writable CoW clone of a shared base that trusted jobs refresh (pre-warmed /var/lib/docker)
state: WIP
owner: "dit-darius"
priority: high
depends: []
created: 2026-11-19
found-in: owner discussion 2026-11-19 - a 50-job burst from one PR spends most of its startup pulling, decompressing and writing the same layers 50 times, even with a warm registry cache
---

# GHA-032 — Cloned volumes (pre-warmed `/var/lib/docker`)

## Context

A pull request that starts ~50 jobs at once is slow to start even when the
registry cache already holds every blob. Each runner has its own nested
dockerd and its own empty store, so for every layer of every image it:

1. reads the blob from the cache over the runner bridge (cheap: page cache);
2. decompresses it (gzip, ~100-300 MB/s per core): the CPU cost, x50;
3. writes the uncompressed files into its own store: the disk cost, x50.
   New bytes each time; the page cache can't absorb them.

The registry cache (GHA-006) removed the WAN cost only. The duplication comes
from the DinD model: 50 independent daemons, 50 independent stores.
Measured startup today (`docs/bench/runner-startup-2026-11/results.md`):
15.6 s to the first step for one cold runner, ~8 s of it GitHub-side; the
in-job pulls come on top and are not measured yet.

Rejected alternatives (owner discussion 2026-11-19):

- **Bake images into the runner image.** Doesn't scale: popular images are
  several GB, and some change every few builds.
- **Share running dockerd instances** (per workflow / repo / job). Concurrent
  jobs collide in one daemon (container names, published ports, compose
  projects, `prune`). Sequential reuse is what `runner.sticky` already does,
  and it doesn't help a concurrent burst.
- **Lazy pulling** (SOCI / nydus / stargz snapshotters). Needs a snapshotter
  daemon in every runner (FUSE inside Sysbox), and for nydus/stargz converted
  images. Too many moving parts for the gain.

## Goal

A volume source that gives each runner a **writable copy-on-write clone of a
shared base**. A clone costs about a millisecond and no disk until written.
Selected finished jobs **refresh** the base, so it tracks what jobs actually
use: no image list to maintain.

For `/var/lib/docker` the effect is that a runner starts with images and the
build cache already pulled and extracted, and pays only for what differs. A
burst of 50 runners means 50 independent clones of the same base, so no
daemon is shared and concurrency is unaffected.

The mechanism is content-agnostic: the same volume type works for any path
(a tool cache, `/var/log`, ...). Nothing in it knows about Docker.

## Configuration (agreed shape, owner 2026-11-19)

```yaml
volumes:
  docker:
    mountPath: /var/lib/docker
    maxSize: 80GiB                         # per runner: base + its own growth (optional)
    source:                                # exactly one source type (schema: oneOf)
      clone:
        backend: btrfs                     # btrfs | zfs
        uri: /srv/gha/docker               # host dir holding the base slots; empty at first
        maxSize: 50GiB                     # a base never exceeds this (optional; < volume maxSize)
        refresh:
          interval: 10m                    # new data becomes visible no sooner than this
          when:                            # rules ORed, fields ANDed; trusted job facts only
            - repo: '^bigbadbyte/arx-nodes-monorepo$'
              refs: ['^refs/heads/main$']
              workflows: ['^build\.ya?ml$']
              protectedRef: true
              result: success
          prepare:                         # applied to a clone before it may become the base
            - { type: files, delete: ['tmp/.*'] }
```

### `source`

A discriminated union; exactly one type per volume, enforced by the schema.
Today's volumes become shorthand: `hostPath: x` = `source: {directory: {path:
x}}`, so every existing config keeps working unchanged. This ticket adds only
`clone`. Others (`loop`, `device`, `socket`, `bind`) are listed in the union's
design so that adding one later is a new type plus its registration, not a
change to the volume code.

### `clone`

- `backend`: the CoW provider, behind a `CloneBackend` port (create base
  slot, clone, freeze, swap, delete, sizes, quota). `btrfs` first (mainline
  kernel, independent snapshots, simple quotas on kernel >= 6.7); `zfs` as a
  second implementation (clones depend on their origin snapshot, so an old
  base lingers until its last clone is gone). Each backend declares in its
  capabilities whether it can enforce `maxSize`; config load rejects a size
  limit the backend can't enforce.
- `uri`: where the base slots live on the host. If the directory isn't on the
  backend's filesystem, the daemon may create a loop-mounted image file there
  (as `internal/diskimg` does for ext4); exact behavior decided in the spike.
- **Empty at first.** Until the first refresh, runners get an empty clone,
  which is exactly today's behavior.

### Base slots: `active` and `latest`

- Runners always clone **`active`**.
- A refresh writes into **`latest`** (read-only once complete, never mounted).
- Every `interval`, if `latest` is newer than `active`, they swap atomically.
  New runners clone the new `active`; running runners keep their own clone.
- Several qualifying jobs inside one interval each replace `latest`; only the
  newest gets swapped in (last writer wins, harmless).
- `interval` has the same meaning for every future refresh source (e.g. an
  HTTP-fetched base): data becomes visible no sooner than this.
- The previous `active` is kept as a rollback slot (`gha-scaleset volume
  rollback <name>`), then deleted.

### `refresh.when`: who may refresh the base

This is authorization, evaluated at job end when every fact is known (the
workflow is known then, unlike at runner start). Rules are ORed; fields in a
rule are ANDed.

- `repo`, `refs`, `workflows`: anchored regular expressions (`^...$`
  implied), like `config.src.origins`.
- `protectedRef`: GitHub's protected-branch flag, set by the driver. A ref
  regex matches names; only this flag says the branch is actually protected.
- `result`: the job result (`success`, ...).
- Facts come only from the CI driver, never from job-supplied configuration
  (GHA-023 §10.2). Jobs that don't match still **use** the base (they write
  only to their own clone) but never refresh it. Fork PRs therefore consume a
  base but can't poison it.
- Default when `when` is absent: never refresh (a seeded or empty base only).

### `refresh.prepare`

Applied to the finished runner's clone before it may become `latest`.
Pluggable steps (registry + strategy, DEVELOPMENT.md §2.3); this ticket ships
`files` (delete paths by regex). The default is no step: the clone is promoted
as it is.

No Docker-specific step. Pruning images or the build cache would remove the
very content the base exists for (owner, 2026-11-19); the size limits below
bound growth instead.

### Size limits

| limit | measures | enforced |
|---|---|---|
| `clone.maxSize` | a base | at refresh: a prepared clone above it does **not** become `latest`; logged, `skipped` with `reason="too_large"` |
| volume `maxSize` | one runner's total view, base + own growth | live: a quota on the clone set to `maxSize - base size`, so a job sees "disk quota exceeded" |

- Both are optional: unset = unlimited.
- With `clone.maxSize` unset, the base grows with every refresh, bounded only
  by its filesystem.
- With volume `maxSize` unset, a runaway job can fill the shared filesystem
  and fail every runner on it.
- Always on, independent of both limits: a free-space reserve on the backend
  filesystem. Below it, refreshes stop and new clones are refused (the runner
  then starts with an empty plain directory, logged and counted), so the
  filesystem never fills completely.
- Config load: `clone.maxSize < maxSize` when both are set; a clone volume
  and `runner.resources.max.diskMB` both covering the same path is an error.

### Consistency

A clone is refreshed only from a runner that has **exited**: its processes
(dockerd included) are gone, so the data is quiescent. The snapshot is taken
after the container is confirmed gone (GHA-005 ordering), before its clone is
deleted.

## Metrics

Labels: `volume`, `backend`, `mount`, `slot` (`active` | `latest`), `reason`,
`result`.

| metric | what |
|---|---|
| `gha_scaleset_volume_size_limit_bytes` | volume `maxSize` (absent = unlimited) |
| `gha_scaleset_volume_clone_size_limit_bytes` | `clone.maxSize` (absent = unlimited) |
| `gha_scaleset_volume_base_bytes{slot}` | size of `active`, and of `latest` while staged |
| `gha_scaleset_volume_base_age_seconds` | age of `active` |
| `gha_scaleset_volume_clone_bytes{runner,kind}` | per live clone: `kind="own"` (growth past the base) and `kind="total"` |
| `gha_scaleset_volume_fs_used_bytes` / `_free_bytes` | the backend filesystem |
| `gha_scaleset_volume_refresh_total{result,reason}` | `promoted` / `skipped` (`too_large`, `rule`, `interval`, `low_space`) / `failed` |
| `gha_scaleset_volume_clone_seconds` | histogram: clone creation time |

Existing and unchanged: `gha_scaleset_runner_disk_used_bytes{mount}`,
`gha_scaleset_job_disk_used_bytes`, `*_volume_attach_total`.

## Scope

In: the `source` union with `directory` (today's behavior) and `clone`; the
`CloneBackend` port with `btrfs` (+ `zfs` if the spike shows no blocker); the
two-slot refresh; `when` rules; the `files` prepare step; size limits and the
free-space reserve; metrics; `volume rollback`; docs, schema, examples.

Out: HTTP-fetched bases (later refresh source); seeding a base from another
volume (later); other source types (`loop`, `device`, ...); per-workflow
selection of the base at runner start (not possible with GitHub scale sets:
the job is bound to the runner after it started; a dedicated scale set per
heavy workflow, routed by `runs-on`, gives per-workflow bases with config
only); the cache singleflight for cold pulls (separate ticket); GHA-023's
hub-owned image store.

## Spike (gates the implementation)

On bbb-invoices, scratch btrfs pool (loop image), outside the production
profiles:

1. Nested overlay2 on a btrfs clone bound at `/var/lib/docker` inside a
   Sysbox runner: dockerd starts, pulls, builds, runs.
2. Sysbox ID shifting: does Sysbox walk/chown the bound clone at start? Time
   and rewritten bytes for a 20 GB base with ~500k files.
3. Quota: btrfs simple quota on a clone, set to `maxSize - base`; the job
   sees EDQUOT, other runners unaffected.
4. A clone of a base taken from an exited runner: does its dockerd start
   cleanly (stale pid/lock files, containers left behind)?
5. Burst of 50 runners on clones of one warm base vs. empty: per-job time
   to first pull done, iostat, CPU (extends the startup bench).

Results go into `docs/spikes/cloned-volumes-2026-11/`.

## Acceptance criteria

Status 2026-11-20, branch `feat/gha-032-cloned-volumes`. Differences from
the text above are proposed in
[GHA-033](../backlog/GHA-033-rfc-amendment-gha-032-cloned-volumes.md) (RFC
amendment) and fold back here once accepted.

- [x] Spike items 1-5 done, results recorded, no blocker
      (`docs/spikes/cloned-volumes-2026-11/`).
- [x] Config: `volumes.docker` with `source.clone` in config, schema and
      `-h`; existing volume configs unchanged (`-print-config` golden
      identical). Deviation: no general `source` union yet; `source` takes
      only `clone`, and other volumes keep `hostPath` (see Implementation
      notes).
- [x] `clone` source with the `btrfs` and `zfs` backends behind the port
      (`clonevol.Backend` = `Snapshotter` + `Accounting`, optional
      `Renamer`, `Freezer`, `ReferencedLimit`); `FakeClone` in
      `internal/testutil`. Both pass the same live cycle (2026-11-20).
- [x] Two-slot refresh (`latest` -> `active` no sooner than `interval`,
      `previous` kept); running runners keep their clones;
      `-volume-rollback`.
- [x] `when` rules on driver facts only; a non-matching job (fork PR,
      other repo, other event) never changes `latest` (tests). `refs` /
      `protectedRef` read from the GitHub REST API at job end (2026-11-20),
      see Implementation notes.
- [x] `files` prepare step; no Docker-specific logic in the volume code.
- [x] Size limits as in the table; skip-on-too-large with log and metric;
      free-space reserve (5 GiB); config-load checks (incl. exclusive with
      `runner.resources.*.diskMB`, not on runtime `host`).
- [x] Metrics as listed, with tests.
- [x] Live on bbb-invoices: scratch profile (own scale set) with a cloned
      `/var/lib/docker` on a btrfs pool; refresh cycle verified with real
      GitHub jobs; burst of 6: 45 s with clones vs 659 s empty.
- [x] Managed image for hosts without a spare disk
      (`source.clone.image`, btrfs, direct I/O, `discard=async`): config,
      schema, `-h`, root-phase setup, tests. `image.size` is applied on
      config reload (grown online by the running daemon, runners kept);
      the other image keys restart gracefully.
- [x] README (Volumes: "Cloned docker volume", "Filesystem for the cloned
      volume", "GitHub permissions"), example 19 (every field, tested by
      `TestCloneExampleCoversEveryField`), `-h` snippet (loads and validates,
      `TestVolumesHelpCloneSnippetLoads`), schema, PROJECT.md (layout,
      invariant 16).
- [x] Live run of the managed image, scratch on bbb-invoices
      (2026-11-20, owner-approved): create, mount, Sysbox clone cycle,
      online grow as the dropped user with a busy runner, shrink refused,
      discard returns space, remount after restart. Found and fixed: `noatime`
      passed as mount data (EINVAL). Results in
      `docs/spikes/cloned-volumes-2026-11/`.
- [ ] GHA-033 accepted and folded back into this text.
- [ ] A successful `refs`/`protectedRef` lookup on real GitHub (the
      production App lacks *Actions: Read* / *Contents: Read*; the start
      check against the real API reports exactly that).
- [ ] Owner review, merge, release, and a production rollout decision
      (needs a btrfs or zfs filesystem on the host).

## Implementation notes (2026-11-19)

- **`refs` and `protectedRef` from the REST API** (QUESTIONS.md Q8). The
  scale-set job messages carry no git ref and no protection flag, and the
  job's own `GITHUB_REF` can't be trusted. The GitHub driver implements an
  optional `ci.RefFacts`: `GET .../actions/runs/{run}` (+ `.../branches/{b}`
  for `protectedRef`) with the pool's credentials, only for rules whose
  other fields matched. Fork and PR runs never match; a failed lookup never
  promotes. App permissions *Actions: Read*, *Contents: Read*, checked at
  start (2026-11-20; first version refused the fields).
- **`uri`** (QUESTIONS.md Q9): on the backend's file system, or, with
  `image.size`, on a btrfs image the root phase creates and loop-mounts
  (owner 2026-11-20). The backend registry says which backends allow an
  image (`clonevol.Info.ImageFS`); `internal/diskimg` got a file-system
  registry (ext4, btrfs) and direct I/O (GHA-034).
- **Backends are registered** (`clonevol.Register`, `New`, `Lookup`,
  `Names`): config validation, schema enum and help come from the
  registry; adding a backend is a new type plus one `Register` call.
- **Dependency** (DEVELOPMENT.md §2.7): `github.com/golang-jwt/jwt/v5`
  moved from indirect to direct: the REST client mints the GitHub App JWT
  for the installation token. It was already in the module graph through
  `actions/scaleset`, which doesn't expose its token; the standard library
  has no JWT signer, and hand-rolling RS256 JWTs is riskier.
- **zfs backend** (QUESTIONS.md Q10): bases are independent copies (`zfs
  send | receive`), not clones, because a zfs clone pins its origin;
  replaced bases still in use are retired and collected later; `refquota`
  caps base + growth. Needs `zfs allow` delegation.
- **Sizes** (QUESTIONS.md Q10): with simple quotas a snapshot's qgroup
  counts only what it wrote (a promoted 4.2 GB base read as 16 KiB). Base
  sizes come from `btrfs filesystem du` once per generation (cached); the
  per-runner quota stays a qgroup limit on exclusive bytes, set to
  `maxSize - base`.
- **CAP_FOWNER** (found live): a runner's dockerd leaves its clone owned
  by root; btrfs snapshots only for the owner or with CAP_FOWNER. The
  dropped daemon keeps it when a cloned volume is configured.
- **Result ordering** (found live): containers usually exit before
  GitHub's job-completed message. Capacity is released at once; the
  clone waits up to 2 min for the result, then is offered with it or
  released unpromoted.
- **Source union**: only `clone` exists, so the RFC's general union
  (`directory`, `loop`, `device`, ...) is not introduced yet; adding a
  type later is a new field in `VolumeSource`.

## Related

- GHA-026 `runner.sticky`: sequential reuse of one runner's state. A cloned
  volume with every job refreshing it covers that use case; whether sticky
  is then expressed as a cloned volume is decided after this ticket.
- GHA-027 registry-backed buildx cache: complementary (shares build cache
  without a base).
- GHA-001 volume retention, GHA-025 host-runner volumes: other volume work,
  no overlap.
- GHA-023: per-job facts and trust (§10.2); the hub would own clone backends.

## Completion
- Commit/PR:
- Date:
- Notes:
