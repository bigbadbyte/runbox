---
id: "004"
title: "Run runbox workflows in sandboxes: in-box agent and `runbox run` (no server)"
state: WIP
owner: claude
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

## Progress
- 2026-12-10 WIP on branch `job-spec` (→ `claude/job-spec`), after RFC 003 (`6a5709e`).
- `run/plan` (pure): `New(w, jobs...)` → `Plan` (dependency order, ties in document order;
  `-job` selection pulls in everything needed; unknown jobs and cycles as a safety net),
  `Expand(strategy, eval)` → matrix combinations following GitHub's documented rules
  (product, exclude, include extends or adds, include only, whole-matrix expression, `from:`,
  expression dimensions; 256-combination limit) and GitHub's `(v1, v2)` names. Matrices are
  expanded when the job is about to start (they may use `needs` outputs). `spec.Matrix.Keys`
  added (dimension order). 100 % coverage.
- `spec/expr`: `Condition` (GitHub's implicit `success() &&` when an `if:` has no status
  function), `UsesStatus`. 100 % coverage.
- `run/exec`: walks the plan through a `Runner` port (one goroutine per job, waiting on its
  needs). `needs.<id>.{result,outputs}`; job status rules as GitHub (skipped need: neither
  success nor failure; cancelled run: only `always()`/`cancelled()` jobs run, uncancelled);
  matrix expanded at job start; `matrix`/`strategy` contexts; fail-fast, `max-parallel` (job and
  run-wide), `continue-on-error`, `timeout-minutes` (default 360), runbox `retry` (attempts,
  backoff, exit codes). Job outputs come evaluated from the Runner (in-box `steps` context);
  instances merge, last non-empty wins. 96.9 % coverage, `-race`.
- Next: `run/agent` (steps in the box, protocol `agent/v1`), `cmd/runbox-agent`, the hub Runner,
  then the CLI.
