---
id: "005"
title: "runbox control plane: API server, job registry, scheduler, logs, vars and secrets"
state: DONE
owner: claude
depends: ["004"]
---

# RFC 005 — runbox control plane

## Status
DONE 2026-12-11 at commit `cb696dd` (branch `claude/job-spec`); gate green, live end-to-end
test green (`scripts/test-runbox-live.sh`). Follow-up: RFC 009 (registry, re-runs, retries and
timeouts, triggers, more ports). Proposed 2026-12-10 (owner: "we'll need a webserver, api and a registry for jobs, that's
capable to schedule and control them, as well as track their progress, logs, push values
[var/secret]"). Roadmap step 3c.

## Problem
`runbox run` (RFC 004) is one-shot and local. Teams need to submit workflows remotely, queue
and schedule them, watch progress and logs live, cancel and re-run, and manage variables and
secrets centrally, across one or more runbox hosts.

## Design
1. **Shape.** `runbox server` (control plane) + the existing daemon on each host as a worker.
   The worker connects to the server through a new CI driver `runbox` behind the same
   `ci.Driver`/`ci.Pool` interfaces as `github` (RFC 002): to the daemon the server is just
   another CI system. One host can serve GitHub and runbox pools side by side.
2. **API.** HTTP+JSON, versioned `/api/v1`, OpenAPI document generated and golden-tested.
   Resources: `workflows` (registry: name, versions, source), `runs` (submit, list, get,
   cancel, re-run failed), `jobs`, `steps`, `logs` (range read + live stream over SSE),
   `artifacts`, `vars`, `secrets` (write-only values), `pools`/`workers`, `tokens`.
   CLI: `runbox submit|runs|logs -f|cancel|vars set|secrets set` talks to the API.
3. **Registry.** Workflows stored by name and version (content hash), from upload or a git
   source; `uses: registry/name@version` resolves here (RFC 003).
4. **Scheduler.** Queue with priorities and `concurrency` groups; matches jobs to pools by
   `runs-on` labels and admission (capacity advertised by workers, as GHA-041 does for GitHub);
   cron and webhook triggers (`Trigger` registry from RFC 003); retries; timeouts; leases with
   heartbeat so a lost worker's jobs are re-queued, never run twice.
5. **State.** Run/job/step state machine (queued → assigned → running → succeeded / failed /
   cancelled / timed-out), events appended, progress = finished steps / total.
6. **Ports** (one default each, others additive): `Store` (SQLite default; Postgres later),
   `LogStore` (chunked files default; S3 later), `SecretStore` (age-encrypted local file default;
   Vault / SOPS later), `ArtifactStore`, `Auth` (API tokens with scopes default; OIDC later),
   `Notifier` (webhook).
7. **Secrets.** Encrypted at rest, never returned by the API, only the job's declared secrets
   are sent to its worker for that job (in memory, not in the container's env file), masked in
   logs; scopes: global, project, environment. Variables are plain and readable.
8. **Security.** TLS; worker auth by per-worker token; jobs from untrusted triggers (fork PRs)
   get no secrets and the `untrusted` preset.

## Progress
- 2026-12-10 WIP on branch `job-spec` (→ `claude/job-spec`), after RFC 004 (`2027d0e`).
- Slices, in order (each gated and pushed): (1) `control/sched`: the queue (priority,
  `concurrency` groups with GitHub's one-running-one-pending rule and `cancel-in-progress`,
  `runs-on` label matching, leases with heartbeat, expiry re-queues, a stale lease can't
  complete), pure, fake clock; (2) `control/store` port + in-memory default (runs, jobs, steps,
  events), SQLite after a dependency check; (3) `/api/v1` handlers + OpenAPI golden + token
  auth; (4) a worker that leases jobs and runs them with `run/exec`; (5) the `runbox` CI driver
  over `adapters/ci` contract tests; (6) CLI `submit|runs|logs -f|cancel|vars|secrets`.
- `control/sched` (slice 1) done: `Queue` with `Enqueue`/`Lease`/`Heartbeat`/`Complete`/
  `Cancel`/`Expire`/`State`; priority then arrival; `runs-on` labels (worker needs all);
  concurrency groups (one active + one pending, newer pending cancels older,
  `cancel-in-progress` cancels the active); leases with TTL renewed by heartbeat, expiry
  re-queues, attempt + worker fencing (an old lease can't heartbeat or complete). Fake clock,
  `-race` concurrent-lease test. 100 %.
- `control/store` (slice 2, port + default) done: `Store` (6 methods: `CreateRun`, `GetRun`,
  `ListRuns`, `UpdateRun` (atomic, fn error aborts), `AppendEvents` (store-assigned `Seq`),
  `Events(after, limit)`), state machine as a `Transitions` table (`Move`, `Final`),
  `Memory` default (copies in and out). `control/store/storetest.Contract` is the suite every
  store passes; each clause is shown to catch faults. 100 % / 99 %. `store.Run.Source` keeps
  the workflow text.
- `control/store/sqlite` (slice 2b; own Go module, like `engine/docker`, so the core and its
  callers stay free of the dependency; in the gate and `scripts/ci.yml`) done: `Open(ctx, path)` (":memory:" or a file; WAL,
  numbered migrations in `PRAGMA user_version`, refuses a newer schema), one connection so
  `UpdateRun` is atomic; runs table (inputs/jobs as JSON), events table keyed (run, seq).
  Passes `storetest.Contract` in memory and on file; 96 %. Dependency (DEVELOPMENT §2.7):
  `modernc.org/sqlite` v1.59.0, pure Go, so builds stay `CGO_ENABLED=0` and static; the
  standard library has no SQL engine and cgo `mattn/go-sqlite3` would need a C toolchain
  on every builder. Pinned below v1.60 (those need Go 1.26; the module stays on Go 1.25).
- `control/api` (slice 3) done: `/api/v1` `POST /runs` (parse, plan, typed inputs via the new
  `spec/inputs`, concurrency group from the workflow, store + enqueue; a cancelled group member
  is cancelled), `GET /runs` (workflow/state/limit), `GET /runs/{id}`, `POST /runs/{id}/cancel`,
  `GET /runs/{id}/events?after&limit` (`next` cursor); routes are a table that also builds
  the OpenAPI 3.1 document (`GET /api/v1/openapi.json`, golden `testdata/openapi.json`, update
  with `-args -update`). `Auth` port, default `Tokens` (Bearer, SHA-256 hashes, scopes
  `runs:read`/`runs:write`); 401/403/400/404/409, 500 without details. One queue item per run
  (Q27). 99 %.
- `control/worker` (slice 4) done: `Worker{Name, Labels, Queue, Ledger, Runner, Dir, Heartbeat,
  Poll}` (slice 5a replaced `Store` with the `Queue`/`Ledger` ports); `Once` leases one run, moves it to running, runs its jobs with `run/exec` through a
  `RunnerFactory` (run/local, hubrun, … get a fresh workspace per run, removed afterwards),
  stores every agent event (`Job` = instance name) and job state/progress (step-start → running,
  step-end → done+1), then the job and run ends (`store.Skipped` added for skipped jobs).
  A watcher heartbeats the lease and stops the run when it is cancelled in the store; a lost
  lease stops it with an error and leaves its state (the next lease runs it again from the
  start, jobs reset); a worker shutting down does the same. Bad workflow, runner or disk:
  the run fails with the cause in its last "state" event. `Serve` loops `Once`. 98 %.
- `GET /api/v1/runs/{id}/stream`: Server-Sent Events (`id` = seq, `event` = type, `data` =
  `EventJSON`), resume with `?after` or `Last-Event-ID`, closes once the run is final and
  drained. OpenAPI marks the item schema with `x-item-schema` (3.1 has no `itemSchema`).
- `control/server` + `runbox server start|token` done: `server.Serve(ctx, ln, Config)` recovers
  the queue from the store's unfinished runs (oldest first; `store.Run` keeps `Priority`,
  `Group`, `CancelInProgress`; sqlite migration 2), runs in-process workers, serves the API
  (optional TLS), shuts down gracefully. Tokens file: `<name> <sha256> <scopes>` lines (hashes
  only); `runbox server token <name> <scope>...` prints a new `rbx_…` token and its line.
  `-store` registry (`memory` built in; `sqlite:<path>` registered by
  `control/store/sqlite`, whose `cmd/runbox` is the binary with it linked in), `-runner` (the
  `runbox run` runners), `-workers`, `-listen` (default 127.0.0.1:8740). Smoke-tested: the
  sqlite binary ran a submitted workflow, streamed its log over SSE, refused no token (401),
  stopped cleanly on SIGTERM.
- Slice 6 (CLI client) done: `control/client` (`Submit`, `Runs`, `Run`, `Cancel`, `Events`,
  `Follow` over SSE; error replies as `*client.Error`; 100 %) and `runbox submit [-f]`,
  `runs [<id>]`, `logs [-f] [-json]`, `cancel`. Server from `-server` / `$RUNBOX_SERVER`
  (default 127.0.0.1:8740); token from `$RUNBOX_TOKEN` or `-token-file` only (never a flag
  value: the process list would show it). `submit -f` / `logs -f` exit 0 only if the run
  succeeded. The SSE stream now also waits (up to 20 polls) for the run's closing "state"
  event once the run is final, since writers set the state before logging it. Smoke-tested:
  the sqlite binary served, `runbox submit -f` printed the live log and exited 0.
- Slice 5a (remote workers) done: `control/ledger.Local{Store, Queue}` does a worker's
  `Lease`/`Heartbeat`/`Complete` and `Start`/`State`/`Record`/`Finish`; every write is fenced by
  `sched.Queue.Holds` (only the run's current lease writes; a cancelled run's worker may still
  record its last lines, and its `Finish` is a no-op; `Finish` refuses a non-final state).
  `worker.Worker` talks to two ports, `Queue` and `Ledger`: `ledger.Local` in process,
  `*client.Client` remotely. A failing heartbeat counts as a lost lease only on `stale`/
  `not-found` or once the lease has expired, so a server can be away briefly. Endpoints
  `POST /api/v1/worker/lease|heartbeat|complete|start|state|events|finish`, scope
  `workers:run` (worker hosts only; it can't submit or read runs). Error replies carry a stable
  `code` (`api.Codes`: unauthenticated, forbidden, not-found, not-queued, transition, finished,
  stale, exists); `client.Error` unwraps it to the same Go error (`errors.Is(err,
  sched.ErrStale)`). `runbox worker -runner <r> [-name] [-workers] [-workdir]` (+ `-server`,
  `-token-file`). ledger 100 %, api 98.9 %, client 100 %, worker 98 %, cli 98.7 %.
- Slice 5b (`runbox` CI driver) done (QUESTIONS.md Q28 defaults): a submitted run's queue
  item (and `store.Run.Labels`, sqlite migration 3) carries the union of its jobs' literal
  `runs-on` labels; a worker needs all of them, `sched.AnyLabel` (`*`) serves any run (the
  default of `runbox server -runner` and `runbox worker` without `-label`); `Queue.Pending`
  counts what a label set could lease. Scope `pools:run`: `POST /api/v1/pool/runners`
  registers a runner (409 `runner-exists`) and returns its single-use `rbr_…` token once,
  `DELETE /api/v1/pool/runners/{id}` revokes it, `GET /api/v1/pool/status?labels=` is the
  demand (pending runs the labels serve + the pool's runners' unfinished runs) and the runners
  with their run's workflow/state. Registrations live behind the `api.Runners` port
  (`MemRunners`: server memory); its tokens authenticate through `api.Chain`. A runner token
  is a `workers:run` principal that leases only as its own name, with its pool's labels, once
  (`Runners.Bind`), and every other worker call must carry its own lease (403 otherwise).
  `runbox worker -label` (repeatable) and `-once` (one run as `-name`/`RUNBOX_NAME`, exits;
  a refused lease ends it). `adapters/ci/driver/runbox`: config `url` + `token`; `Open`
  checks the token; `Run` polls the status (5 s) and reports demand, `Started` once per
  runner, `Completed` (succeeded→success, failed→failure) then revokes it; `Register`'s env
  is `RUNBOX_SERVER`/`RUNBOX_TOKEN`/`RUNBOX_NAME`; `Accept` no-op; `Delete` revokes all;
  image contract `runbox/v1` (`ci.ImageContract.Init`: the image's runner argv,
  `/usr/local/bin/runbox worker -once -runner local -workdir /tmp`; nil keeps GitHub's
  `app.RunnerInit`). Linked into `sandbox-adapter-gha` (`driver: runbox`; GitHub
  stays the default; goldens unchanged). `adapters/ci/ci/citest`: the shared `ci.Pool`
  contract, run by the runbox driver (`Run`) and the GitHub driver (`RunChecks`: its
  `Register` needs Run's scale set). api 99 %, client 100 %, cli 98.8 %, driver 93.5 %,
  citest 100 %.
- Slice 7 (vars and secrets) done (QUESTIONS.md Q29): one port `control/kv.Store`
  (Set/Delete/Names/Get; names `^[A-Za-z_][A-Za-z0-9_]*$`, else 400 `bad-name`) with `Memory`
  and `File` (JSON, atomic 0600 rewrites; with a 32-byte key sealed with AES-256-GCM, standard
  library only, instead of age). Scopes `vars:read`, `vars:write`, `secrets:write`;
  `GET|PUT|DELETE /api/v1/vars[/{name}]`, `GET|PUT|DELETE /api/v1/secrets[/{name}]` (GET lists
  names only; no endpoint returns a secret value; no store: 404 `no-store`). The lease holder
  alone reads its run's values: `POST /api/v1/worker/values` (`ledger.Local.Values`, fenced like
  every worker call): all vars, and the union of its jobs' declared `secrets:` (a job without
  `secrets:` → all; every job `secrets: []` → none, the store isn't read); the agent narrows
  them per job (`JobSecrets`) and masks them in logs. `worker.Ledger` gained `Values`;
  `worker.Job.Secrets` reaches the runner (`RunContext.Secrets`); vars fill the `vars` context.
  `runbox server start -vars <file> -secrets <file> -secrets-key <keyfile>`, `runbox server
  key`, `runbox vars set|list|rm`, `runbox secrets set|list|rm` (a secret's value from stdin or
  `-file`, never argv). End-to-end CLI test: a secret echoed by a step shows as `***`, the
  sealed file doesn't contain it, `secrets list` shows names. kv 97 %, ledger 100 %, api 99 %,
  client 100 %, worker 98 %, cli 97.7 %.
- End to end with a local daemon done: `ci.ImageContract.Init` lets a driver say how its
  runner image starts (nil keeps GitHub's `app.RunnerInit`; `app.RunnerHost.Init`, set from
  the profile's driver in `sandbox-adapter-gha`); `config.Drivers` now lists every registered
  driver, so `driver: runbox` passes config validation (the shipped schema and GitHub goldens
  are unchanged: the gha build's schema test checks them). `scripts/test-runbox-live.sh` →
  `adapters/ci/app` `TestLiveRunboxEndToEnd`: a runbox server, the daemon loop (`app.Run`,
  driver `runbox` pool, scaler, hub, sysbox on the host daemon), runner sandboxes
  `sandbox-live-rb-live.*` from `ubuntu:noble` with a static `runbox` bind-mounted at
  `/usr/local/bin/runbox` (a `runbox/v1` image), on a throwaway network `sandbox-live-rb`
  (never `gha-ci`). A submitted workflow succeeds in its sandbox; `runbox logs -f` streams it
  (exit 0); cancelling a running run removes its sandbox (~2 s). Run 2026-12-11: PASS (11 s),
  no leftovers.
- Not built here, moved to [RFC 009](../backlog/009-control-plane-follow-ups.md): workflow
  registry, re-run, retries and timeouts, cron and webhook triggers (untrusted events),
  admission, `LogStore`/`Notifier`/artifact endpoints, secret scopes, OIDC, management
  endpoints.

## Acceptance criteria
- [x] OpenAPI golden; every endpoint has handler tests (httptest) and auth tests.
- [x] Scheduler: priority, concurrency groups, lease expiry → re-queue, no double run (tests with
      a fake clock).
- [x] Driver `runbox` passes the same `ci.Pool` contract tests as `github` (`citest.Run`, a
      superset of the GitHub driver's `citest.RunChecks`).
- [x] Secrets: never in API responses, logs (masked) or stored plaintext — tests.
- [x] End to end: `runbox server` + a local daemon (isolated names; RFC 002) run a submitted
      workflow; `runbox logs -f` streams it; cancel stops the sandbox.
- [x] Gate green; caps; ≥ 90 % coverage.

## Open questions
- Q22: web UI in scope for v1? Default: API + CLI first; a small read-only UI later.
- Q23: multi-tenant (projects/users) in v1? Default: one tenant, scoped tokens; projects later.
