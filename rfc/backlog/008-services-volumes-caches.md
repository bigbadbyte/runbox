---
id: "008"
title: "Run jobs with `services`, `volumes`, `caches` and artifacts"
state: TODO
owner: unassigned
depends: ["004"]
---

# RFC 008 — services, volumes, caches and artifacts in runners

## Status
Proposed 2026-12-10, split from RFC 004 (design 2 services/volumes, design 4 cache and artifact
use). QUESTIONS.md Q26.

## Problem
RFC 004 runs `run:` steps in one hub sandbox per job instance. Jobs that use `services`,
container keys other than `image`, runbox `volumes` or `caches` are refused
(`run/internal/refuse`, `hubrun.ErrUnsupported`): nothing is ignored, but such workflows can't
run. The ports `run/store.Caches` and `run/store.Artifacts` exist with local defaults
(`CacheDir`, `ArtifactDir`) but no runner uses them.

## Goal / scope
- **Services** (`jobs.<id>.services`): one sibling sandbox per service on a per-job network,
  reachable by its key as host name; `image`, `env`, `ports`, `options` (only the documented
  subset; others refused), health wait (`--health-cmd` in `options`, or a runbox
  `ready:` probe). Removed with the job, also on failure or cancel.
- **Container extras**: `container.env`, `ports`, `volumes`, `credentials` mapped to the hub
  job; `options` refused except the documented subset.
- **Volumes** (runbox `volumes:`): hub `VolumeRef`s the profile allows (`repo`, `workflow`).
- **Caches** (runbox `caches:`): before the steps, `Caches.Restore(key, restore-keys)` and
  unpack into `paths`; after a successful job, pack `paths` and `Caches.Save` (skip if the key
  exists). Packing is a tar stream made by the agent in the box (new `agent/v1` events or a
  second agent command), so the store never sees the box's filesystem.
- **Artifacts**: an upload/download step kind (RFC 006 maps `actions/upload-artifact` and
  `download-artifact` to it) over `Artifacts`.
- Drop the matching refusal rules from `run/hubrun` (and from `run/local` only where it can
  honour the key without isolation: caches and artifacts).

## Design
- Services: `run/hubrun` creates the service sandboxes first (names `Prefix-N-svc-<key>`), on a
  network the profile names; the job's `services` context gets `id`, `ports`. A `Services` port
  keeps it testable with `sandboxtest.Backend`.
- Caches and artifacts: a `Packer` port in the agent (tar by default) and a runner-side bridge
  from agent events to `run/store`. Size limits from the profile.

## Acceptance criteria
- [ ] Services: a job with a postgres-like service passes end to end on `sandboxtest` and live
      on sysbox (throwaway names); services removed on success, failure and cancel.
- [ ] Volumes and container extras mapped; unsupported `options` refused with a clear error.
- [ ] Caches: hit, restore-key hit, miss, save-once; `actions/cache`-style key from
      `hashFiles` works.
- [ ] Artifacts: upload in one job, download in a later one.
- [ ] Gate green; caps; ≥ 90 % coverage.
