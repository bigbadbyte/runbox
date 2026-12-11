---
id: "007"
title: "More `on:` events and deployment `environment`"
state: DONE
owner: claude
depends: ["003", "005"]
---

# RFC 007 — more triggers and environments

## Status
DONE 2026-12-11 at commit `8cfcfe0` (branch `claude/job-spec`): both slices and every
acceptance box; gate green there. Proposed 2026-12-10 as an RFC 003 follow-up. Open defaults
Q38, Q39 (non-blocking).
- Slice 1 (triggers) done 2026-12-11 (Q38): `spec/events.go` (`Activity`, registered
  `activityTrigger`s with schemas), `trigger.Filter`/`RegisterFilter` (per-event matching;
  `control/trigger/activity.go`), GitHub parsers per event (`github_events.go`), recorded
  deliveries in `control/trigger/testdata/github`, `trigger.Chain` (runbox runs fire
  `workflow_run` on end, wired in `server.Serve`).
- Slice 2 (environments) done 2026-12-11 (Q39): `spec.Environment`, `control/env`
  (`Environments`, `Rules`, `File`, `Static`), `kv.KindEnvironment`, `store.Waiting` and
  `Job.Environment`/`Refused`, `api.Server.guard` and approve/reject, per-environment values
  (`ledger.Values.Environments` → `exec.Config.Jobs`), `runbox server start -environments`,
  `runbox approve|reject`.

## Problem
RFC 003 registers `workflow_dispatch`, `workflow_call`, `schedule`, `push`, `pull_request`
and `pull_request_target`; other GitHub events (`issues`, `release`, `workflow_run`, ...) are
accepted and warned "never fires". Job `environment` is ignored (warned).

## Goal / scope
- Trigger kinds for `release`, `workflow_run`, `merge_group`, `issues`/`issue_comment` as the
  forge webhooks of RFC 005 deliver them (each: decode, `SchemaTrigger`, matching tests).
- `environment`: named environments with their own vars/secrets and protection rules
  (approval, branch filter) in the RFC 005 control plane; the job waits for approval.

## Design
New `TriggerKind` types registered in `spec` (no edit to existing ones); `environment` moves
from an `ignored` key-table entry to a decoded `Job.Environment`.

### Slice 1: triggers
- `spec.Activity{Types, Workflows, Branches, BranchesIgnore}` from `activityTrigger{event,
  types, runs}`; one registration per event. Unknown types warn; `workflow_run` needs
  `workflows`.
- `control/trigger`: `Matches` looks up a `Filter` per event name (`RegisterFilter`); events
  without one never fire. `GitHub.Parse` dispatches through `ghEvents` (event → parser).
- `trigger.Chain`: a `store.OnEnd` hook queues ended runs; its loop fires matching
  `workflow_run` workflows with run ID `chain-<hash(run, workflow)>` (once per run). Depth is
  kept in the payload (`runbox_chain`); ≥ 3 fires nothing.

### Slice 2: environments
- `jobs.<id>.environment`: a name or `{name, url}` (expressions allowed; `url` is kept only,
  and may use `steps` as on GitHub: scope `scJobOutputs`).
- Environments are configured on the server (`-environments` JSON file, read per use,
  unknown fields rejected): `{"prod": {"branches": ["main"], "reviewers": ["ops"]}}`. Port
  `control/env.Environments` (`Get(ctx, name)`; unknown name: zero `Rules`, nothing
  protected), `File` default, `Static` for tests. No wait timer (Q39).
- The name is worked out when the run is queued (`api.Server.guard`, from `github` = the
  trigger payload, and `inputs`) into `store.Job.Environment`.
- Values: a `kv` scope kind `environment:<name>`, applied after `workflow:` for that
  environment's jobs only (vars and secrets): `ledger.Values.Environments` (over the API:
  `ValuesJSON.environments`) → the worker's `exec.Config.Jobs[id]` (contexts replace the run's
  `vars`; `Instance.Secrets` replace the runner's).
- Protection: the branch filter checks the payload's `ref` (no ref: refused when `branches` is
  set); a refused job gets `Job.Refused` and fails without running (`exec.JobValues.Refuse`).
  With reviewers the **run** waits (one queue item runs all its jobs, Q27): it is stored as
  `waiting` (`Waiting → Queued|Cancelled|Failed`) and not queued until a principal named in
  `reviewers` (or holding scope `admin`) approves it through `POST /api/v1/runs/{id}/approve`
  (`runs:write`; otherwise 403 `not-reviewer`); `…/reject` fails the run and its jobs.
  `Recover` leaves waiting runs alone. CLI: `runbox approve|reject <run-id>`.

## Acceptance criteria
- [x] Each new event: parse test, schema entry, fire/no-fire test against a recorded webhook.
- [x] `environment` with an approval rule blocks the job until approved (RFC 005 API):
  `control/api/environments_test.go` `TestApprove`, `control/client` `TestRemoteEnvironment`,
  `cli` `TestApproveReject`.
- [x] Gate green; caps; ≥ 90 % coverage (`scripts/gate.sh` OK at `8cfcfe0`).

## Open questions
- Which forge webhooks come first (GitHub, Gitea/Forgejo): GitHub's format, which Gitea and
  Forgejo also send (Q38).
- Run-level approval, refused jobs fail, no wait timer (Q39).
