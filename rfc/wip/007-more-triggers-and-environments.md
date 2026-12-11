---
id: "007"
title: "More `on:` events and deployment `environment`"
state: WIP
owner: claude
depends: ["003", "005"]
---

# RFC 007 — more triggers and environments

## Status
WIP since 2026-12-11 (owner claude). Proposed 2026-12-10 as an RFC 003 follow-up.
- Slice 1 (triggers) done 2026-12-11 (Q38): `spec/events.go` (`Activity`, registered
  `activityTrigger`s with schemas), `trigger.Filter`/`RegisterFilter` (per-event matching;
  `control/trigger/activity.go`), GitHub parsers per event (`github_events.go`), recorded
  deliveries in `control/trigger/testdata/github`, `trigger.Chain` (runbox runs fire
  `workflow_run` on end, wired in `server.Serve`).
- Next: slice 2, environments (design below).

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
- `jobs.<id>.environment`: a name or `{name, url}` (expressions allowed; `url` is shown only).
- Environments are configured on the server (`-environments` JSON file, read per use):
  `{"prod": {"branches": ["main"], "reviewers": ["ops"], "wait": "0s"}}`. Port
  `control/env.Environments` (`Get(ctx, name)`), default file, memory for tests.
- Values: a new `kv` scope kind `environment:<name>`, applied after `workflow:` for that job
  only (vars and secrets).
- Protection: the branch filter checks the run's `ref` (no ref: refused when `branches` is
  set). With reviewers, the job waits: the run stays queued in a `waiting` state until a
  principal named in `reviewers` (or holding scope `admin`) approves or rejects it through
  `POST /api/v1/runs/{id}/approve|reject` (`runs:write`); rejected → job failed.

## Acceptance criteria
- [x] Each new event: parse test, schema entry, fire/no-fire test against a recorded webhook.
- [ ] `environment` with an approval rule blocks the job until approved (RFC 005 API).
- [ ] Gate green; caps; ≥ 90 % coverage.

## Open questions
- Which forge webhooks come first (GitHub, Gitea/Forgejo): GitHub's format, which Gitea and
  Forgejo also send (Q38).
