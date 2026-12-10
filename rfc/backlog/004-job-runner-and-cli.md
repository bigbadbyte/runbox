---
id: "004"
title: "Run runbox workflows in sandboxes: in-box agent and `runbox run` (no server)"
state: TODO
owner: unassigned
depends: ["003"]
---

# RFC 004 — in-box agent and `runbox run`

## Status
Proposed 2026-12-10. Roadmap step 3b. Executes RFC 003 workflows on this host with no server:
the offline "invocator" and the engine RFC 005 reuses.

## Problem
A parsed workflow must become sandboxes and processes, with logs, outputs, step results and
cleanup, using the existing hub (profiles, admission, lifetimes) and backends.

## Design
1. **Planner** (`run/plan`): workflow + inputs → a DAG of job instances (matrix expanded,
   `needs` edges, `if` deferred to run time). Pure, fully unit-tested.
2. **Executor** (`run/exec`): walks the DAG, one hub sandbox per job instance (`hub.Job` built
   from `resources`, `sandbox`, `volumes`, `container.image`), services as sibling sandboxes on
   the job's network. Concurrency limits from `strategy.max-parallel` and the hub's admission.
3. **Agent** (`cmd/runbox-agent`, static binary bind-mounted read-only into the box): runs the
   steps of one job, streams stdout/stderr per step with timestamps, applies masking, handles
   GitHub's file commands (`GITHUB_OUTPUT`, `GITHUB_ENV`, `GITHUB_PATH`, `GITHUB_STEP_SUMMARY`;
   `RUNBOX_*` aliases), `timeout`, `retry`, `continue-on-error`. Talks to the executor over a
   small versioned protocol on a socket/pipe (`agent/v1`: step start/end, log chunk, output,
   annotation). Port `Transport` so RFC 005 can carry it over the network.
4. **Ports** (interfaces, each with a local default): `LogSink` (stdout/files), `SecretSource`
   (env/file for the CLI), `ArtifactStore` (local dir), `CacheStore` (cloned volumes).
5. **CLI:** `runbox run <workflow.yml> [-job x] [-input k=v] [-secret-file f] [-var k=v]`
   → exit code from the workflow result; `-dry-run` prints the plan.

## Acceptance criteria
- [ ] Planner: matrix (include/exclude/from), needs, outputs between jobs — table tests.
- [ ] Agent: file commands, masking (also multi-line and base64 forms of secrets), timeouts,
      retries, `if:` status functions — tests with a fake executor.
- [ ] End to end against `sandboxtest.Fake`; live on sysbox via `scripts/test-*-live.sh`
      (throwaway names, never the live runbox's network or slices).
- [ ] This repository's own test workflow runs with `runbox run` and passes.
- [ ] Gate green; caps; ≥ 90 % coverage.
