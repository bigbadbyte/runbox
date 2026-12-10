---
id: "006"
title: "Run GitHub actions (`uses: owner/repo@ref`): composite and JavaScript actions"
state: TODO
owner: unassigned
depends: ["003", "004"]
---

# RFC 006 — run GitHub actions

## Status
Proposed 2026-12-10 as an RFC 003 follow-up (Q21: JavaScript actions in a later ticket).

## Problem
RFC 003 parses `uses: owner/repo[/path]@ref` steps (step kind `action`) but warns "GitHub
actions are parsed but not run by runbox yet". Most real workflows use `actions/checkout`,
`actions/setup-*`, `actions/cache` and similar; until they run, those workflows can't run
unchanged with `runbox run` (RFC 004).

## Goal / scope
- Fetch an action at a ref (git, with a local cache keyed by the resolved commit), read its
  `action.yml` (inputs with defaults, outputs, `runs`).
- `runs.using: composite`: expand into steps run by the RFC 004 agent (inputs as the `inputs`
  context, outputs mapped).
- `runs.using: node20` (and later versions): run `main`/`pre`/`post` with a Node runtime in the
  box (image-provided or a runbox-managed one), the runner's file-command protocol and
  `INPUT_*` env; `post` steps run in reverse order at job end.
- `runs.using: docker`: build or pull the image and run it with the step's `with` as args/env.
- Native replacements where useful (e.g. `actions/checkout` → a runbox clone step, `actions/cache`
  → `caches:`), behind the same `StepKind` registration, chosen per action by a table.

## Design
A new `StepKind` (replacing the warning-only `action` kind) plus an `ActionSource` port
(git fetch, a local dir for tests, later a registry mirror). No change to `spec` callers.

## Acceptance criteria
- [ ] `actions/checkout@v4`, `actions/setup-go@v5` and one composite action run under
      `runbox run` against `sandboxtest.Fake` and live.
- [ ] `pre`/`post` ordering, `INPUT_*`, outputs and state (`GITHUB_STATE`) tests.
- [ ] Gate green; caps; ≥ 90 % coverage.

## Open questions
- Where the Node runtime comes from (job image vs a runbox-provided read-only mount).
