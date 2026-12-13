---
id: "010"
title: "Hub runner: runbox `volumes:`, container ports/volumes/credentials, service volumes/credentials"
state: DONE
owner: claude
depends: ["008"]
---

# RFC 010 — hub runner volumes and container extras

## Status
DONE 2026-12-13 at commit `dc35c9e` (branch `claude/job-spec`): slices 1–3 (`6caf73c`,
`22eee83`, `dc35c9e`). No follow-ups; a live private-registry credentials test is optional
(none on the host) and `container.ports` stays refused by design. WIP since 2026-12-13 (owner claude). Split from RFC 008 when it closed (2026-12-13): its
services, caches, artifacts and `container.env` slices are done; the keys below were refused
by `run/hubrun`. Q42 answered 2026-12-13 (owner): **bind mounts of host paths only, no Docker
volumes.**

Slices (each gated, committed and pushed on `claude/job-spec`):
1. **Volumes** (Q42): hub `Profile.Volumes` + `start.mounts`; runbox `volumes:`,
   `container.volumes`, service `volumes` mapped; live on sysbox.
2. **Credentials**: `container.credentials` and service `credentials` (per-job registry auth).
3. **Container options**: a documented subset; the rest refused.

## Problem
Jobs on the hub runner (RFC 004 design 2) are refused when they use:
- runbox `volumes:` (`{name, path, readOnly}`): the hub's `live.volumes` (`kind: repo |
  workflow`, `mountPath`) is validated and recorded but no backend mounts it;
- `container.ports`, `container.volumes`, `container.options`, `container.credentials`;
- `services.<key>.volumes` and `services.<key>.credentials`.

Nothing is ignored silently, but such workflows can't run.

## Goal / scope
- Hub: the profile names host directories (`Profile.Volumes`, name → `{Path, ReadOnly}`); a
  job bind-mounts them by name (`start.mounts`: `volume`, `path`, `readOnly`). A job never
  names a host path; a target overlapping the profile's mounts or another job mount is refused.
  No engine named volumes (Q42). `live.volumes` (`repo | workflow`) stays validate-only.
- `run/hubrun`: runbox `volumes:` (`name`, `path`, `readOnly`) → `start.mounts`;
  `container.volumes` and service `volumes` as `name:/path[:ro|rw]` → `start.mounts` (of the
  job box or the service). Host paths (`/a:/b`, `./a:/b`) and anonymous volumes are refused.
- `container.credentials` / service `credentials`: per-job registry auth through
  `engine.AuthPuller` (the hub needs a per-job auth field; values only from expressions such
  as `secrets.*`, never logged or recorded in `Resolved`).
- `container.options`: a documented subset mapped to hub fields (e.g. `--cpus`, `--memory`
  → resources within the profile's bounds); the rest refused.
- `container.ports`: stays refused (the job box is the job; nothing to publish).
- Drop each refusal rule as its key becomes honoured.

## Design
Follow RFC 008's patterns: hub `StartPart` fields validated in `Job.Validate` and bounded by
the profile in `Resolve`; runner mapping in `run/hubrun`; unit tests on stubs, end to end on
`sandboxtest`, live on sysbox.

## Progress
- Slice 1 (volumes) implemented: `hub.HostVolume`, `Profile.Volumes` (checked in
  `Profile.check`), `StartPart.Mounts`/`VolumeMount`, `Resolved.Mounts`, overlap check;
  `run/hubrun/mounts.go` (`volumeMounts`, `containerMounts`); `refuse.Volumes` and
  `refuse.ContainerVolumes` dropped from the hub runner. Tests: `hub/mounts_test.go`,
  `TestJobForMounts`, `TestEndToEndVolumes`, live `TestLiveHubVolumes` (passed on sysbox
  2026-12-13; `scripts/test-docker-live.sh` gives host modes a host dir via
  `SANDBOX_DOCKER_LIVE_VOLUME_DIR`, since the host daemon resolves bind sources). Commit
  `6caf73c`.
- Slice 2 (credentials) implemented: core `Spec.ImageAuth` (`sandbox.RegistryAuth`, `json:"-"`,
  redacted `String`), feature `image.auth` (engine backends with an `engine.AuthPuller`;
  `engine.Backend.ensureImage`); hub `start.imageAuth` (`hub.ImageAuth`, passed like
  `agent.env` through `private` to the spec, never in `Resolved`); `run/hubrun/auth.go`
  (`imageAuth`) for `container.credentials` and service `credentials` (`username`, `password`;
  other keys refused). Job keys are evaluated with the job's allowed secrets as `secrets`
  (`Runner.withSecrets`), so `${{ secrets.X }}` works as on GitHub. `refuse.ContainerCredentials`
  dropped from the hub runner. Tests: `imageauth_test.go` (core, engine, hub),
  `TestJobForCredentials`, `TestEndToEndCredentials`. No live test: it needs a private
  registry (the acceptance makes live optional). Commit `22eee83`.
- Slice 3 (options) implemented: `run/hubrun/options.go` `parseOptions` over flag tables
  (`healthOptions`, `resourceOptions`: `--cpus`, `--memory`/`-m` rounded up to MiB,
  `--pids-limit`). `container.options` takes resource flags only (`withOptions`; runbox
  `resources:` wins per field); service `options` take health and resource flags (service
  `start.resources`). Unknown flags are refused with the supported list.
  `refuse.ContainerOptions` dropped from the hub runner; `container.ports` stays refused.
  Tests: `TestParseResourceOptions`, `TestJobForOptions`, `TestJobForErrors` cases.

## Acceptance criteria
- [x] A job using a runbox volume reads in a later job what an earlier one wrote (sandboxtest
      and live on sysbox, throwaway names); read-only mounts can't be written.
- [x] Private service/container image pulled with per-job credentials (fake engine test; live
      optional).
- [x] Every still-unsupported key refused with a clear error naming it (`container.ports`,
      unknown option flags, host-path volumes, unknown credential keys).
- [x] Gate green; caps; ≥ 90 % coverage.

## Open questions
- Q42 answered (bind mounts only). Q43 alternative (3) settled by slice 1 for service volumes.
