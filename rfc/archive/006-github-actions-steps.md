---
id: "006"
title: "Run GitHub actions (`uses: owner/repo@ref`): composite and JavaScript actions"
state: DONE
owner: claude
depends: ["003", "004"]
---

# RFC 006 — run GitHub actions

## Status
DONE 2026-12-11 at commit `5cfdcfb` (branch `claude/job-spec`): all six slices and every
acceptance box. WIP since 2026-12-11 (owner claude). Proposed 2026-12-10 as an RFC 003 follow-up (Q21:
JavaScript actions in a later ticket). Defaults: Q40 (non-blocking).
- Slice 1 done 2026-12-11: `spec.ParseAction` (`spec/action.go`; `RegisterActionRuntime`,
  built-ins composite/node12–24/docker in `spec/runtimes.go`; an action's expressions may
  not use `secrets`), `run/actions` (`Ref`, `Source`, `Dir`, `Git`, `Memo`, `Load`); the
  `action` step kind no longer warns.
- Slice 2 done 2026-12-11: the agent runs `action`/`local` steps (`run/agent/action.go`;
  runtimes registered with `registerUsing`), composite actions in their own `frame`
  (`run/agent/frame.go`, `composite.go`; depth cap 10); as on GitHub, a missing required
  input, a deprecated one and an unexpected one are warnings. `agent.Config.Actions` (a
  per-job `Memo`) and `Config.Mask`; `actions.FromEnv` (`RUNBOX_ACTIONS_TOKEN|URL|CACHE`) wired
  in `cmd/runbox-agent` and `run/local` (hubrun runs the agent binary, so it gets it there).
- Slice 3 done 2026-12-11: JavaScript actions (`run/agent/node.go`, `hook.go`): `pre` hooks of
  the job's own action steps before step 1, `post` hooks queued when `main` runs and run in
  reverse after the last step; hook events carry `phase` (`pre`/`post`) and the ledger does
  not count them as steps. `GITHUB_STATE` → `STATE_*`; `GITHUB_*` default variables from the
  `github` context and `GITHUB_EVENT_PATH` (`githubenv.go`). Git cache dirs are 0755 (found
  live: 0700 hid them from a box's other users). Checked live: `actions/github-script@v7`
  with Node 20 (container wrapper as `RUNBOX_NODE`) sets outputs and state.
- Slice 4 done 2026-12-11: Docker actions and `docker://` steps (`run/agent/docker.go`):
  Dockerfile built once per job, `runs.args`/`runs.env` against the inputs, workspace at
  `/github/workspace`, file-command and event files mounted at their paths, env by name
  only (values never on the command line), `pre-entrypoint`/`post-entrypoint` as hooks,
  `with.args`/`with.entrypoint` for `docker://`. Checked live: a Dockerfile action (outputs,
  state, post) and `docker://alpine:3`.
- Slice 5 done 2026-12-11: native actions (`run/agent/native.go`, `registerNative`) and a
  native `actions/checkout` (`run/agent/checkout.go`): init/remote, clean, fetch (depth,
  fetch-tags, depth 0 = all heads and tags), branch `-B` / tag or SHA detached, default branch
  by `ls-remote --symref`, persist-credentials with a post hook, outputs `ref`/`commit`. The
  token only in git's environment (`GIT_CONFIG_*` extraheader), masked. Falls back to the real
  action for `ssh-key`, `sparse-checkout`, `filter`, `lfs`, `submodules`, and the
  `pull_request_target`/`workflow_run` events; `-native=false` (run, server, worker) →
  `Input.NoNative` → `Config.NoNative` keeps every action real. Checked live: a tag, the
  default branch with fetch-depth 3, a SHA, no repository; `-native=false` runs the real action.
- Slice 6 done 2026-12-11: end to end. Added for real actions: `RUNNER_OS`/`RUNNER_ARCH`/
  `RUNNER_TEMP`/`RUNNER_TOOL_CACHE` in every step (box values win; `runner.tool_cache`),
  `github.token` from `secrets.GITHUB_TOKEN` when unset, `hubrun.Config.AgentEnv` (the agent's
  `RUNBOX_NODE`/`RUNBOX_ACTIONS_*` in a box). Tests: `run/hubrun` `TestEndToEndActions`
  (`sandboxtest.Fake`; native checkout of a local forge repo, a node20 setup-go stand-in fetched
  by `actions.Git` with output, `GITHUB_PATH`, state and post, a composite from the checkout);
  live `engine/docker` `TestLiveHubActions` (`scripts/test-docker-live.sh runc
  TestLiveHubActions`: boxes of the gha-runner image on a private dockerd, real
  `actions/checkout@v4` native and real, `actions/setup-go@v5` with Node 20, a composite);
  and `runbox run -runner local` with the same three actions.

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

Slices (each TDD, gated, committed and pushed):
1. **Metadata and sources.** `spec/action`: parse `action.yml`/`action.yaml` (`name`,
   `inputs` {description, required, default, deprecationMessage}, `outputs` {description,
   value}, `runs` {using, main, pre, post, pre-if, post-if, steps, image, args, entrypoint,
   env}); unknown `using` is an error naming the registered ones. `run/actions`: `Ref`
   (`owner/repo[/path]@ref`, `./path`), port `Source` (`Fetch(ctx, Ref) (Action, error)`:
   the action's directory and its metadata), `Dir` (a local tree `<root>/<owner>/<repo>@<ref>`,
   for tests and air-gapped mirrors), `Git` (a shallow fetch of the ref into a cache keyed by
   the resolved commit; `git` runs where the agent runs), `Cached` (one fetch per job).
   `spec`'s `action` kind stops warning.
2. **Composite actions.** The agent's `action` and `local` step kinds fetch the action and
   run it by `runs.using` from a registry (`agent.RegisterUsing`; add a runtime: add an
   entry). Composite: `with` evaluated in the step's scope, merged over input defaults
   (a required input missing: a warning, as on GitHub) into the `inputs` context; nested
   steps run inside the
   outer step (their logs on it) in their own frame (`steps`, `inputs`,
   `github.action_path`, `env`); a failing nested step fails the action unless its
   `continue-on-error`; `outputs.*.value` are evaluated into the outer step's outputs.
3. **Node actions** (`node12|16|20|24`): `node <main>` with `INPUT_<NAME>` (upper case,
   spaces → `_`), `GITHUB_ACTION_PATH`, the file commands; `GITHUB_STATE` → `STATE_<name>`
   for the action's `post`; `pre` runs before the job's first step (all actions are fetched
   then, as GitHub's "Set up job"), `post` steps after the last step in reverse order,
   honouring `pre-if`/`post-if` (default `always()`). The Node runtime is `RUNBOX_NODE`, else
   `node` on the box's PATH (Q40).
4. **Docker actions** (`using: docker`): `docker build` of the action's Dockerfile or
   `docker://` image, `docker run` with `INPUT_*`, the workspace mounted at
   `/github/workspace`, args evaluated; needs `docker` in the box, else a clear error (Q40).
5. **Native replacements.** A table `uses` prefix → native runner (`agent.RegisterNative`):
   `actions/checkout` → a `git` clone/fetch of `repository`@`ref` into `path`
   (`fetch-depth`, `token` masked; a local run with no `github.repository` keeps the
   workspace as is). Opt out per step with `with: {runbox-native: "false"}`? No: per server
   flag `-native=false` keeps every action real (Q40).
6. **End to end.** `actions/checkout@v4`, `actions/setup-go@v5` and a composite action under
   `runbox run` with `sandboxtest.Fake` and live (hub with a node image).

## Acceptance criteria
- [x] `actions/checkout@v4`, `actions/setup-go@v5` and one composite action run under
      `runbox run` against `sandboxtest.Fake` and live: `run/hubrun` `TestEndToEndActions`,
      `engine/docker` `TestLiveHubActions`, `runbox run -runner local` (slice 6 above).
- [x] `pre`/`post` ordering, `INPUT_*`, outputs and state (`GITHUB_STATE`) tests
      (`run/agent` `node_test.go`, `docker_test.go`, `checkout_test.go`).
- [x] Gate green; caps; ≥ 90 % coverage (`scripts/gate.sh` OK, see the commit below).

## Open questions
- Where the Node runtime comes from (job image vs a runbox-provided read-only mount): the box's
  (`RUNBOX_NODE`, else `node` on PATH), Q40.
