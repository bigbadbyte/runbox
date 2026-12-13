---
id: "010"
title: "Hub runner: runbox `volumes:`, container ports/volumes/credentials, service volumes/credentials"
state: TODO
owner: unassigned
depends: ["008"]
---

# RFC 010 — hub runner volumes and container extras

## Status
TODO. Split from RFC 008 when it closed (2026-12-13): its services, caches, artifacts and
`container.env` slices are done; the keys below are still refused by `run/hubrun`
(`unsupported` in `run/hubrun/job.go`, `serviceFor` in `run/hubrun/services.go`).
Blocked on QUESTIONS.md **Q42** (blocking for runbox `volumes:`); Q43 alternative (3) for
service volumes and credentials.

## Problem
Jobs on the hub runner (RFC 004 design 2) are refused when they use:
- runbox `volumes:` (`{name, path, readOnly}`): the hub's `live.volumes` (`kind: repo |
  workflow`, `mountPath`) is validated and recorded but no backend mounts it;
- `container.ports`, `container.volumes`, `container.options`, `container.credentials`;
- `services.<key>.volumes` and `services.<key>.credentials`.

Nothing is ignored silently, but such workflows can't run.

## Goal / scope
- Hub: attach `live.volumes` on engine backends (named engine volumes per repo/workflow, owner-
  scoped, created on first use, kept on removal), with a profile bound on the kinds allowed.
- `run/hubrun`: map runbox `volumes:` to `live.volumes` once Q42 picks the mapping; map
  `container.volumes`/service `volumes` that name such volumes; refuse host paths.
- `container.credentials` / service `credentials`: per-job registry auth through
  `engine.AuthPuller` (the hub needs a per-job auth field; secrets only from the `secrets`
  context, never logged).
- `container.ports`: only meaningful with a profile network; decide with Q42 or keep refused.
- `container.options`: a documented subset (as services' `--health-*`), the rest refused.
- Drop each refusal rule as its key becomes honoured.

## Design
Follow RFC 008's patterns: hub `StartPart`/`LivePart` fields validated in `Job.Validate`, core
features with backend support listed in the README table, `sandboxtest` contract edits so
backends without them reject them, and a port in `run/hubrun` where the choice is open.

## Acceptance criteria
- [ ] A job using a runbox volume reads in a later job what an earlier one wrote (sandboxtest
      and live on sysbox, throwaway names).
- [ ] Private service/container image pulled with per-job credentials (fake engine test; live
      optional).
- [ ] Every still-unsupported key refused with a clear error naming it.
- [ ] Gate green; caps; ≥ 90 % coverage.

## Open questions
- Q42 (blocking for volumes), Q43 alternative (3).
