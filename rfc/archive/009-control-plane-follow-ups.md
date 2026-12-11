---
id: "009"
title: "Control plane follow-ups: workflow registry, re-runs, retries and timeouts, triggers, more ports"
state: DONE
owner: claude
depends: ["005"]
---

# RFC 009 — control plane follow-ups

## Status
DONE 2026-12-11 at commit `cf62d10` (branch `claude/job-spec`): all eight slices and every
acceptance box; gate green. Left to other tickets: `uses: registry/…` (RFC 006), environment
scopes and job `environment` (RFC 007), artifact steps in runners (RFC 008); open defaults
Q30–Q37. Proposed 2026-12-11, split from RFC 005 when it closed. RFC 005's acceptance criteria were met
(API, scheduler, store, workers, `runbox` CI driver, vars and secrets, the end-to-end test with
a local daemon), but parts of its design were not built. They are listed here so nothing is
lost. Questions already open: QUESTIONS.md Q22 (web UI), Q23 (tenancy), Q24 (GitHub
credentials), Q25 (CLI runners), Q27 (run vs job queue items), Q29 (age).

## Problem
The control plane takes a workflow's source with each submit, runs it once and keeps its log
in the store's event table. A team also needs named, versioned workflows; re-runs; job
retries and timeouts; scheduled and webhook triggers; and stores that grow with it.

## Goal / scope
Each item below is its own slice (gated, pushed), in this order unless the owner reorders:
1. **Timeouts.** `timeout-minutes` (job and run) enforced by the worker; final state
   `timed-out` (already in `store.State`). The run's events say which limit hit.
2. **Re-run.** `POST /api/v1/runs/{id}/rerun` (`runs:write`): a new run from the same source,
   inputs and labels; `?failed=true` reruns only failed jobs and their dependents, reusing the
   succeeded jobs' outputs. CLI `runbox rerun [-failed] <id>`.
3. **Retries.** runbox `retry:` (RFC 003) on jobs: the worker retries a failed job instance up
   to N times; each attempt's events are kept, attempt number in the step events.
4. **Workflow registry** (RFC 005 design 3). `PUT /api/v1/workflows/{name}` stores a version
   (content hash); `GET` lists names and versions; `POST /api/v1/runs` takes
   `{"workflow": name, "version": …}` without `source`. Reusable workflows
   `uses: registry/<name>@<version>` resolve here (with RFC 006).
5. **Triggers.** `schedule` (cron) fired by the server; forge webhooks (RFC 007) as
   `POST /api/v1/hooks/{forge}` with a per-hook secret. Untrusted events (fork pull requests)
   run without secrets and with the `untrusted` sandbox preset (RFC 005 design 8).
6. **Admission.** Workers and pools advertise capacity; the scheduler doesn't lease a run a
   host can't admit (as GHA-041 does for GitHub).
7. **Ports.** `LogStore` (chunked files; the store keeps only state), `Notifier` (webhook on
   run end), `ArtifactStore` endpoints (with RFC 008), secret scopes (global / project /
   environment, after Q23), `Auth` OIDC. Each port: one default plus contract tests.
8. **Management endpoints.** `pools`, `workers` (who is leasing what), `tokens` (issue and
   revoke over the API, scope `admin`).

## Progress
- Slice 1 (timeouts) done 2026-12-11. Job `timeout-minutes` was already enforced by `run/exec`
  (a timed-out instance is a `Failure` with `exec.ErrTimeout`; retries apply). New:
  `control/worker` `end` maps a failed job whose failed instances all timed out to
  `timed-out`, and the run to `timed-out` when all its failed jobs did (else `failed`); the
  final state event's error lists them (`timeout-minutes: <jobs>`). `Worker.RunTimeout` caps a
  whole run (`-run-timeout` on `runbox worker` and `runbox server start`; event
  `run timeout <d>`). Workflow-level `timeout-minutes` doesn't exist in GitHub's syntax, so the
  run cap is worker config. Tests: `control/worker/timeout_test.go`, `cli`
  `TestWorkerCmdRunTimeout`; live: `TestLiveRunboxEndToEnd` `rbTimeout` (the sandbox goes).
- Slice 2 (re-run) design: `POST /api/v1/runs/{id}/rerun` (`runs:write`, body
  `{"failed": bool}`) makes a new run from the old one's source, inputs (already typed),
  priority and workflow name, through the same path as submit (concurrency group, labels).
  The old run must be final (409 otherwise). `failed`: the plan selects every job that didn't
  succeed (a job skipped by its `if:` is decided again and skips again) plus what they need (QUESTIONS.md Q30: succeeded
  `needs` run again, since job outputs aren't stored); none left → 400. The new run records
  `RerunOf` (store field, sqlite column). CLI `runbox rerun [-failed] <id>`.
- Slice 2 (re-run) done 2026-12-11: `control/api/rerun.go`, `client.Rerun`, `runbox rerun
  [-failed] [-json]`, `RunJSON.rerunOf`, sqlite migration 4. Deviations from goal 2, pending
  review: `failed` is a JSON body field, not `?failed=true` (like the other POST routes);
  succeeded `needs` run again instead of reusing outputs (Q30). Tests: `control/api`
  `TestRerun*`, `control/client` `TestRerun`, `cli` `TestRerunCmd`.
- Slice 3 (retries) done 2026-12-11: runbox `retry:` on jobs and steps was already run by
  `run/exec` and `run/agent` (RFC 004). New: `agent.Event.Attempt` (a retried step's events,
  from attempt 2) and `JobAttempt` (a retried job's events; `exec.Instance.Attempt`, stamped
  by the `local` and `hubrun` runners with `agent.MarkAttempt`). The ledger keeps every
  attempt's events; the job's state is the last attempt's (`exec` keeps the last outcome).
  `runbox logs` and `runbox run` show `job#2` and `(attempt n)`. Tests: `exec` `TestRetry`,
  `agent` `TestStepRetry`/`TestMarkAttempt`, `local`/`hubrun` `Test*JobAttempt`, `logs`
  `TestConsole`, `cli` `TestPrintEvent`/`TestRunRetryAttempts`.
- Slice 4 (registry) done 2026-12-11: port `store.Workflows` (`PutWorkflow` → created,
  `GetWorkflow(name, version)` with `""` = newest, `ListWorkflows(name)` newest first without
  sources), separate from `store.Store` (which is at the interface cap); `store.Memory` and
  sqlite (migration 5) implement it; contract `storetest.WorkflowsContract` (with fault tests).
  A version is the source's SHA-256; re-pushing it is a no-op (`new: false`). API:
  `PUT /api/v1/workflows/{name}` (`runs:write`; the source must parse), `GET /api/v1/workflows
  [?name=]`, `GET /api/v1/workflows/{name}[?version=]` (`runs:read`); `POST /api/v1/runs`
  takes `version` and an empty `source` (from the registry; source and version together: 400).
  Names: `^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$` (Q31). No registry: 404 `no-store`.
  `server.Config.Workflows` (nil: the store, when it is one). Client `PushWorkflow`,
  `Workflows`, `Workflow`; CLI `runbox workflows push|list|show`, `runbox submit -registered
  <name>` / `-version <v> <name>` (Q31). `uses: registry/<name>@<version>` waits for RFC 006.
  Tests: `storetest` `TestWorkflow*`, sqlite `TestWorkflowsContract`, `control/api`
  `TestWorkflow*`, `server` `TestServe`/`TestRegistry`, `client` `TestWorkflows`, `cli`
  `TestWorkflowsCmd*`.
- Slice 5 (triggers) done 2026-12-11. Package `control/trigger`: `Cron` (checks every 10s;
  fires each matching UTC minute of each registered workflow's newest version; catches up at
  most 60 minutes; run ID derived from workflow, cron line and minute, so `store.ErrExists`
  makes a slot fire at most once, across restarts too), `spec.ParseCron`/`Cron.Matches`
  (POSIX day rule). Webhooks: port `Forge` (`Verify`, `Parse`; registry `RegisterForge`),
  default `GitHub` (`X-Hub-Signature-256` HMAC-SHA256, push and pull_request; a pull request
  also fires `pull_request_target`, trusted), port `Hooks` (default `HookFile`, `-hooks`;
  per-hook secret and optional workflow list). `Matches` applies branches/tags/paths/types
  filters as GitHub does (`Glob`). Run ID from hook, delivery, event and workflow: a
  redelivery fires nothing new. `POST /api/v1/hooks/{forge}` is a public route (no token;
  OpenAPI `security: []`): bad signature 401 `bad-signature`, unknown forge 404
  `unknown-forge`. `store.Run` gets `Event`, `Untrusted`, `Payload` (sqlite migration 6);
  the worker sets `github.event_name` from `Event` and merges `Payload` into the github
  context (the worker's own keys win). Untrusted runs (fork pull requests): the ledger gives
  no secrets; the queue leases them only to workers listing `untrusted` (`AnyLabel` isn't
  enough; Q32). `RunJSON` shows `event`, `untrusted`; remote workers get `payload` in `WorkJSON`;
  re-runs keep the trigger. Tests:
  `trigger` `TestCron*`/`TestMatches`/`TestGlob`/`TestDeliver*`, `api` `TestHook*`/
  `TestFireRefusals`, `sched` `TestUntrusted`, `ledger` `TestValuesUntrusted`, `worker`
  `TestGithubContext`, `server` `TestServeTriggers`, `spec` `TestCronMatches`. Forges other
  than GitHub-style and more events: RFC 007 (Q33).
- Slice 6 (admission) done 2026-12-11. `sched.Resources` (`cpus`, `memoryMB`, `diskMB`; zero
  field: needs nothing / no limit; `Fits`, `Max`) and `sched.Offer` (worker, labels, capacity);
  `Item.Needs`; `Queue.LeaseWithin`/`Offer`/`PendingWithin` lease and count only jobs whose
  needs fit. A run's needs: the most any planned job asks in literal `resources:` (expressions
  are left out; Q34); `store.Run.Needs` (sqlite migration 7), kept by `Recover`, shown as
  `RunJSON.needs`. Port `worker.Queue.Lease(ctx, sched.Offer)`; `LeaseRequest.capacity`,
  `RegisterRequest.capacity` (a runner leases within its registered capacity),
  `GET /api/v1/pool/status?cpus=&memoryMB=&diskMB=`. CLI `runbox worker -cpus/-memory-mb/
  -disk-mb`. CI: `ci.PoolSpec.Capacity` from `runner.resources.max`; the `runbox` driver
  registers and reads demand with it. Tests: `sched` `TestAdmission`/`TestResourcesFit`,
  storetest contract, sqlite bad `needs`, `api` `TestRunNeeds`/`TestLeaseCapacity`/
  `TestPoolCapacity`, `server` `TestRecover`, `client` `TestCapacity`, `cli` `TestWorkerCmd`,
  `adapters/ci` `TestPoolSpec` and driver `TestCapacity`.
- Slice 7 (ports), in progress. LogStore: port `store.Logs` (embedded in `store.Store`),
  `store.WithLogs(s, logs)` (events only for runs `s` has; keeps the registry), default
  `control/logfile.Files` (chunked JSON lines, cut-short line dropped on reopen), CLI
  `runbox server start -logs <dir>`; contract `storetest.LogsContract` (Memory, sqlite, files),
  which caught `Memory.Events` sharing its `Data`. Notifier: `store.OnEnd` hook, port
  `notify.Notifier`, default `notify.Webhook` (JSON `run.ended`, HMAC header
  `X-Runbox-Signature-256`), `notify.Sender` (background, in order, retries with back-off, bounded
  queue, drains on stop), contract `notifytest`; `server.Config.Notifier`, CLI `-notify-url`,
  `-notify-key <file>`. Artifacts (port `run/store.Artifacts`, default `ArtifactDir`, now with
  `ErrName`): `api.Server.Artifacts`/`MaxArtifact` (1 GiB), worker routes
  `PUT|GET /api/v1/worker/artifacts/{name}` and `GET /api/v1/worker/artifacts` with the lease in
  the query (`api.LeaseQuery`; only the current lease, a runner only its own), reader routes
  `GET /api/v1/runs/{id}/artifacts[/{name}]`; raw bodies in the route table (`Upload`,
  `Download`: `application/octet-stream` in OpenAPI); codes `no-artifact`, `artifact-exists`,
  `bad-artifact-name`; client `PutArtifact`/`LeaseArtifact(s)`/`Artifact(s)`; CLI
  `runbox server start -artifacts <dir>`, `runbox artifacts list|get`. Runner steps that upload
  and download: RFC 008. Secret scopes (Q35): port `kv.Scopes` (`In(Scope)`), default
  `kv.Layered`, files `kv.FileScopes` (`<file>.workflow.<name>`, same key), `kv.Merged`; the
  ledger reads global values with the run's workflow scope on top; API `?scope=workflow:<name>`
  on the vars/secrets routes (codes `bad-scope`, `no-scopes`); client `Values{Store, Scope}`;
  CLI `-scope`. Environment scope waits for RFC 007. OIDC (Q36): `control/oidc.Verifier` (an
  `api.Auth`: RS256/ES256 JWTs, keys by `kid` from the issuer's JWKS via port `oidc.Keys`,
  default `oidc.Remote` with discovery and rate-limited refetch; `iss`/`aud`/`exp`/`nbf`
  checks; claim rules → scopes), `runbox server start -oidc <file>` chained after `-tokens`.
  Slice 7 done.
- Slice 8 (management) done 2026-12-11 (Q37): scope `admin`; `/api/v1/admin/pools` (+ `DELETE
  …/pools/{pool}/runners/{id}`), `/api/v1/admin/workers` (live leases, `sched.Queue.Leases`),
  `/api/v1/admin/tokens` (`GET`, `POST`, `DELETE …/{name}`; codes `token-exists`, `bad-token`).
  Port `api.TokenStore`, default `server.TokenFile` (the `-tokens` file, re-read per request,
  atomic rewrite), contract `control/api/tokentest`; `api.Runners.Pools`; client calls;
  CLI `runbox admin …`.

## Design
- Everything stays behind the RFC 005 ports (`store.Store`, `sched.Queue`, `kv.Store`,
  `api.Auth`, `worker.Ledger`); new behaviour is new types and registrations.
- New endpoints follow `control/api` conventions: one route entry, OpenAPI golden, handler and
  auth tests, stable error `code`s.

## Acceptance criteria
- [x] Timeouts: a job over `timeout-minutes` ends `timed-out` and its sandbox stops (unit tests
      with short timeouts; live check in `scripts/test-runbox-live.sh`).
- [x] Re-run (all and failed-only) through API and CLI, tests (output reuse: Q30).
- [x] Retries: attempts recorded, final state from the last attempt, tests.
- [x] Registry: submit by name and version; versions immutable; tests (`uses: registry/…`:
      RFC 006).
- [x] Cron fires at most once per slot across a server restart; webhook signature checked;
      untrusted events get no secrets — tests (isolating untrusted runs: Q32).
- [x] Admission: a run is leased (and counted as demand) only by a worker or pool whose
      capacity fits its jobs' resources — tests (capacity as a per-run ceiling: Q34).
- [x] Each new port has a default implementation and contract tests.
- [x] Gate green; caps; ≥ 90 % coverage.

## Open questions
- Which slices are needed for the first release (RFC 001)? Default: 1–3.
