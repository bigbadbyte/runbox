---
id: "004"
title: "Run runbox workflows in sandboxes: in-box agent and `runbox run` (no server)"
state: DONE
owner: claude
depends: ["003"]
---

# RFC 004 — in-box agent and `runbox run`

## Status
DONE 2026-12-10 at commit `2027d0e` (branch `claude/job-spec`); gate green, live sysbox test
green. Follow-up: RFC 008 (services, volumes, caches, artifacts; QUESTIONS.md Q26).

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
- [x] Planner: matrix (include/exclude/from), needs, outputs between jobs — table tests.
- [x] Agent: file commands, masking (also multi-line and base64 forms of secrets), timeouts,
      retries, `if:` status functions — tests with a fake executor.
- [x] End to end against `sandboxtest.Fake`; live on sysbox via `scripts/test-*-live.sh`
      (throwaway names, never the live runbox's network or slices).
- [x] This repository's own test workflow runs with `runbox run` and passes.
- [x] Gate green; caps; ≥ 90 % coverage.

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
- `run/internal/eval`: run-time values shared by exec and the agent (if:, strings, maps, bools,
  numbers, timeout-minutes, retry, sleep). 100 %.
- `run/agent` + `cmd/runbox-agent`: steps of one job; `agent.Input` (JSON) on stdin (secrets
  only there), `agent/v1` JSON-line events on stdout; env layering (workflow, job, GITHUB_ENV,
  step), GITHUB_PATH, file commands (registry `fileAppliers`, `RUNBOX_*` aliases), workflow
  commands, masking (plain, multi-line, base64), step `if:`/`continue-on-error`/`retry`/
  `timeout-minutes`, `steps.<id>.{outcome,conclusion,outputs}`, outputs with secrets dropped;
  `OSHost` (own process group, SIGTERM then SIGKILL, files 0600). Step kinds are a registry;
  only `run:` for now (RFC 006). 99 % / 100 %.
- `run/hubrun`: Runner on a hub `Sandboxes` port (one exec-mode sandbox per instance, agent
  via Exec with stdin, SIGTERM on cancel, sandbox always deleted); maps `container.image`,
  `sandbox.backend`, `resources`; refuses services, container extras, volumes, caches,
  `sandbox.preset`, reusable workflows (`ErrUnsupported`). End to end on `hub.New` +
  `sandboxtest.Backend`. 99 %.
- `run/local`: in-process Runner, no isolation, only by name; refuses container, services,
  sandbox, resources, volumes, caches and `uses` (it would drop them silently). 100 %.
- `run/internal/refuse`: the shared refusal rules (`Rule`, `Check`, `ErrUnsupported`); each
  runner lists the rules that apply to it. 100 %.
- CLI `runbox run` (`-job -input -var -secret-file -runner -workdir -dry-run -q`), runner
  registry `cli.RegisterRunner` (built in: `local`); typed inputs. 98.6 %. Hub runner config:
  QUESTIONS.md Q25.
- Design-4 ports, each with a local default (100 % / 100 % / 95 %):
  - `run/logs.Sink` (`Event`, `Report`): `Console` (text, `-q`), `Dir` (`<instance>.jsonl` of
    masked `agent/v1` events + `report.json`, 0600), `Multi`. CLI `-log-dir`.
  - `run/secrets.Source` (`Load(ctx, into)`): `File` (NAME=value), `Env` (named variables;
    missing is an error). CLI `-secret-file`, `-secret-env`.
  - `run/store.Caches` (`Restore(key, restoreKeys)` → newest prefix match, `Save` write-once)
    and `run/store.Artifacts` (`Put`/`Get`/`List` per run): `CacheDir`, `ArtifactDir` (opaque
    streams, temp file + hard link, 0600, names checked). Using them from a job (`caches:`,
    upload/download steps) needs packing in the box: follow-up, runners still refuse `caches`.
- Live: `engine/docker` `TestLiveHubRun` (`scripts/test-docker-live.sh sysbox TestLiveHubRun`):
  a matrix job and a dependent job through `run/hubrun`, a real hub and sysbox boxes, the static
  agent bind-mounted read-only; secrets masked, outputs across jobs, no sandbox left. Passed
  2026-12-10.
- Moved out: services, container extras, volumes, cache and artifact use in runners → RFC 008
  (QUESTIONS.md Q26). The keys are refused until then.
- `scripts/ci.yml`: the repository's own CI as a runbox workflow (line cap, then the gate per
  module as a matrix with `max-parallel`, `timeout-minutes`, `retry`); `scripts/gate.sh` takes
  module arguments. Run: `runbox run -runner local scripts/ci.yml`.
