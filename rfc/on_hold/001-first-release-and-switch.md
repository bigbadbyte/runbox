---
id: "001"
title: "First release; switch GitHub runners from gha-scaleset to sandbox-adapter-gha"
state: ON_HOLD
owner: claude
depends: []
---

# RFC 001 — First release and the GitHub switch

## Status
**On hold (2026-12-10), QUESTIONS Q20:** `origin/main` already released runbox `v1.0.0`
(gha-scaleset's own lineage, renamed) and it runs on bbb-invoices. This ticket's tags and
switch plan wait for the owner's choice of lineage.

Roadmap step 1. Continues ai-os RFC 061 (library moved into this repository; step 3 there:
`sandbox-adapter-gha` replaces gha-scaleset). Branch `claude/import`. Every PARITY.md row is
ported; gate and all root tests (`scripts/test-root.sh`) are green; switch guard, SWITCH.md,
install script, ExecReload, release build script and the tag scheme are in (`b0b3df2`, 2026-12-02).
The metric descs, flags, env names and `-print-config` now match the reference byte for byte (RFC 002
goldens). Two gaps were fixed in `de4f52c`: help texts, and the `dns` / `registry_cache` segments.
Remaining: supervisor approval of the release and the switch (QUESTIONS Q18), live checks on a
real host, then tags and the production switch.

## Reference
gha-scaleset as ported: **lib-devops `main` @ `31d12c4f194880cbd8658ba946c9cdb7c9313594`**
(2026-11-27, tag `gha-scaleset-v0.23.0` = `5d916e2` plus two docs-only commits; `tools/gha-scaleset`
VERSION 0.23.0). PARITY.md compares against this tree. A later gha-scaleset change is a
re-sync task (diff `31d12c4..<new>` -- `tools/gha-scaleset`).

## Problem
gha-scaleset has its own container runtime; runbox's hub now does the same job (and wisp's).
One runtime is to be maintained, so production GitHub runners move to the adapter.

## Goal / scope
- In: release tags for the three modules; adapter binaries; switch of the production host(s);
  rollback path. **No renames** (metrics, env, config keys, labels) before production runs on it.
- Out: the generic CI split (RFC 002), new drivers.

## Design
- Tags: core `v0.2.0` (the history has `libs/sandbox/v0.1.0`), `engine/docker/v0.2.0`,
  `adapters/gha/v0.1.0`; the release commit drops the `replace` directives (core → engine/docker
  → adapters/gha). Binaries: `scripts/build.sh <ver>` (RFC 012; replaced
  `scripts/build-adapter.sh`, whose default-image flag never took effect).
- Switch: `adapters/gha/SWITCH.md` (install, `-check`, drain gha-scaleset, start, verify,
  cleanup; rollback). The adapter refuses to start while gha-scaleset runners run
  (`app.CheckSwitched`).

## Acceptance criteria
- [x] Gate green; root tests green in throwaway containers.
- [x] Switch guard tested (`TestCheckSwitched*`, `TestCheckRefusesWhileGHAScalesetRuns`).
- [ ] Q18 answered (tags, host, guard, root-test image).
- [ ] Live checks on the first host: per-job volumes on sysbox; `host` runtime under systemd.
- [ ] Tags pushed; binaries built with SHA256SUMS.
- [ ] One production host runs the adapter; a real job per profile passed.

## Open questions
See QUESTIONS Q18 (blocking for release/switch), Q13–Q17 (answered defaults).
