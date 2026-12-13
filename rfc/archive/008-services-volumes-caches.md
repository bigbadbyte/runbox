---
id: "008"
title: "Run jobs with `services`, `volumes`, `caches` and artifacts"
state: DONE
owner: claude
depends: ["004"]
---

# RFC 008 — services, volumes, caches and artifacts in runners

## Status
DONE 2026-12-13 at commit `cf98e4c` (branch `claude/job-spec`): slices 1–4 (caches,
artifacts, container.env, services). Runbox `volumes:` and the remaining container/service
extras moved to [RFC 010](../backlog/010-hub-volumes-and-container-extras.md) (Q42, blocking
there). Open defaults Q41, Q43 (non-blocking). WIP since 2026-12-11 (owner claude). Proposed 2026-12-10, split from RFC 004 (design 2
services/volumes, design 4 cache and artifact use). QUESTIONS.md Q26; defaults Q41.

Slices (each gated, committed and pushed on `claude/job-spec`):
1. **Transfers and caches.** `run/pack` (tar+gzip `Pack`/`Unpack` confined to the asked paths
   with `os.Root`, `Glob`, GitHub's `HashFiles`); `hashFiles()` in the agent; an agent port
   `agent.Transfers` (restore/save cache, put/get/list artifacts); `run/transfer.Stores`
   implements it over `run/store` with a `Packer` (in-process for the local runner, the agent
   binary's `pack`/`unpack` commands in the box for the hub runner). Hub runner: the agent
   asks through a `request` event and reads the `Reply` on its stdin (kept open after the
   input). Job `caches:` restored before the steps, saved after a successful job; a native
   `actions/cache` (restore at the step, save in its post). Drop `refuse.Caches` where a
   cache store is set.
2. **Artifacts.** Native `actions/upload-artifact` / `download-artifact` over the same
   port; the run's id and store from the CLI (`-artifacts`), server and worker.
3. **Volumes and container extras** mapped to the hub job; unsupported `options` refused.
4. **Services** as sibling sandboxes via a `Services` port; live on sysbox.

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
- Services: `run/hubrun` creates the service sandboxes after the job box (names
  `Prefix-N-svc-<key>`). As built (QUESTIONS.md Q43, non-blocking; proposed amendment of the
  "per-job network" above): each service joins the job box's network namespace (hub
  `start.networkOf`, Docker `--network container:`) and runs its image's entrypoint
  (`start.service`); the job box gets `start.hosts` `<key> → 127.0.0.1`, so `localhost` and
  the key both work. The steps see `job.services.<key>.{id, network, ports}` (GitHub's
  context). A `hubrun.Services` port (default `NetworkServices`) keeps it testable with
  `sandboxtest.Backend` and lets a per-job-network implementation replace it.
- Caches and artifacts: a `Packer` port in the agent (tar by default) and a runner-side bridge
  from agent events to `run/store`. Size limits from the profile.

## Progress
- Slice 1 (caches) implemented: `run/pack`, `run/transfer`, `agent.Transfers` / `Remote` /
  `Serve` (request event + stdin `Reply`), job `caches:`, native `actions/cache`, `hashFiles()`,
  `runbox-agent pack|unpack`, `hubrun.Config.Caches`, `local.Config.Caches`, CLI `-cache-dir`.
  Glob cache paths and `lookup-only` keep the real action.
- Slice 2 (artifacts) implemented: `agent.Transfers` gains `Has`, `PutArtifact`,
  `GetArtifact`, `ListArtifacts` (`Input.Stores` names the runner's stores); native
  `actions/upload-artifact` (`pack.Search` as @actions/glob) and `download-artifact`;
  `runbox-agent pack-files`; `hubrun`/`local` `Config.Artifacts`+`RunID`; CLI `run -artifacts`
  (run id per invocation, also `github.run_id`); `worker.Artifacts` (lease port:
  `ledger.Artifacts` in process, `control/client` remote) gives `worker.Job.Artifacts` scoped
  to the held run; `server start`/`worker -cache-dir`.
- Slice 3 (container extras) implemented: `container.env` (the box's environment, not the `env`
  context); `container.ports`/`volumes`/`options`/`credentials` refused one by one. Runbox
  `volumes:` stay refused on the hub runner: the hub doesn't attach `live.volumes` yet (Q42,
  blocking for volumes only).
- Slice 4 (services) implemented: core `Spec.ImageInit` (`init.image`), `Spec.ShareNetwork`
  (`network.share`), `Spec.Hosts` (`hosts`) on engine backends; hub `start.service`,
  `start.networkOf` (same client, pinned to that sandbox's backend; never idle-swept, swept once
  that sandbox is gone), `start.hosts`; `hubrun.Services` + `NetworkServices` (health wait from
  `--health-*` options, Docker defaults); `ports` `N`/`N:N` only; other options, service
  `volumes` and `credentials` refused. Agent merges the runner's `job` context. Live
  `TestLiveHubServices` (httpd service reached by key and on loopback) passes on sysbox.

## Acceptance criteria
- [x] Services: a job with a postgres-like service passes end to end on `sandboxtest` and live
      on sysbox (throwaway names); services removed on success, failure and cancel (Q43).
- [x] Volumes and container extras mapped; unsupported `options` refused with a clear error.
      (Container extras: env done, the rest refused with a clear error. Volumes: moved to
      RFC 010, waits on Q42.)
- [x] Caches: hit, restore-key hit, miss, save-once; `actions/cache`-style key from
      `hashFiles` works (agent, transfer, hubrun on `sandboxtest`, CLI tests).
- [x] Artifacts: upload in one job, download in a later one (agent, transfer, hubrun on
      `sandboxtest`, worker, CLI tests).
- [x] Gate green; caps; ≥ 90 % coverage.
