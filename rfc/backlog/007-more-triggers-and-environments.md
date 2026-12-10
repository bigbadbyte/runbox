---
id: "007"
title: "More `on:` events and deployment `environment`"
state: TODO
owner: unassigned
depends: ["003", "005"]
---

# RFC 007 — more triggers and environments

## Status
Proposed 2026-12-10 as an RFC 003 follow-up.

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

## Acceptance criteria
- [ ] Each new event: parse test, schema entry, fire/no-fire test against a recorded webhook.
- [ ] `environment` with an approval rule blocks the job until approved (RFC 005 API).
- [ ] Gate green; caps; ≥ 90 % coverage.

## Open questions
- Which forge webhooks come first (GitHub, Gitea/Forgejo).
