---
id: GHA-023
title: Split gha-scaleset into two tools - a CI job intake and a job sandbox host - with a neutral SandboxJob spec and per-job overrides
state: TODO
owner: ""
priority: medium
depends: [GHA-017]
created: 2026-11-12
found-in: design discussion 2026-11-12 - runtimes (GHA-017/GHA-003) and CI drivers (GHA-002) are two independent axes
---

# GHA-023 — Split into a CI job intake and a job sandbox host

## Context

`tools/gha-scaleset` grew two independent extension axes:

| Axis | Port | Registered implementations | Planned |
|---|---|---|---|
| Where jobs come from | `ci.Driver` / `ci.Pool` (`internal/ci/ci.go`) | `github` (`internal/driver/github`) | GitLab, Jenkins, Bitbucket, custom (GHA-002) |
| Where jobs run | `runtime.Backend` + capabilities + optional abilities (`internal/runtime/backend.go`, GHA-022) | `sysbox-runc`; `runc`, `host` in GHA-017 | kata, microvm, kvm, chroot-style sandbox (GHA-003) |

Most of the code is not tied to either the CI system or the runtime, and it
belongs to the host that runs the jobs:

- registry cache (`internal/regcache`)
- DNS forwarder (`internal/dnsfwd`)
- firewall (`internal/netfw`)
- cgroup slices (`internal/slices`)
- disk images (`internal/diskimg`)
- privilege drop (`internal/privdrop`)
- resource sampling (`internal/resources`)
- volume staging and live mounts (`internal/runtime/repovol*`, `stage*`)
- admission (`internal/scaler/admission*.go`, `budget.go`)

Today all of that is imported only from `cmd/gha-scaleset`. The scaler imports
just `ci`, `runtime` and `metrics`. So the seam already exists in the code; it
is not yet a process or release boundary.

Decisions taken by the owner on 2026-11-12:

1. **Two projects**, not just two modules in one binary.
2. **Same repository.** Separate tools under `lib-devops/tools/`, each with its
   own VERSION, release workflow, tags, images and artifacts.
3. **The GitLab execution model needs more discussion.** This RFC must not lock
   it out, and must not design it either (see §6).
4. **A sandbox-specific job spec** (`SandboxJob`, §9) is the one format between
   the tools. The intake translates CI-specific configuration into it, which
   also allows per-job overrides. The spec and the overrides are in **this**
   RFC, not a separate one (owner, 2026-11-12).

## Goal

1. **Intake tool** (working name `ci-intake`): talks to CI systems through
   drivers, decides how many jobs to take, registers single-use agents and
   reports job lifecycle. It holds the CI credentials. It needs no root, no
   Docker and no host networking.
2. **Sandbox tool** (working name `job-sandbox`): owns the host. It provides
   these through one versioned local API:
   - sandbox classes (runtime + isolation + resources + volumes + network/DNS
     policy)
   - admission against host capacity
   - the caching layers (registry cache, later others)
   - filesystem passthrough volumes
   - firewall
   - metrics of what runs
3. Adding a CI system touches only the intake. Adding a runtime touches only
   the sandbox. Neither change edits the other tool.
4. Existing deployments (bbb-invoices, unus-ztna-runner-linux-1) migrate with
   a documented, tested procedure. Running jobs are drained, never killed.
5. Every sandbox request is a `SandboxJob` document with a published schema
   (§9). The intake drivers translate CI-specific configuration into it, so
   the sandbox never sees CI-specific formats. A saved spec can be validated
   and replayed without a CI system.
6. Jobs can override sandbox settings, but only inside bounds the admin sets
   per class, and only from trusted sources (§10). Overrides never weaken
   isolation unless the class allows it.

## Scope

**In scope:**
- the split
- the API between the tools (v1)
- the config split and its migration
- the image split (sandbox base + agent layer)
- releases and deploy units
- moving open RFCs to the tool they belong to
- the new RFC prefixes
- the `SandboxJob` spec, its schema and the `validate`/`run` subcommands (§9)
- per-job overrides: bounds per class, trusted sources per driver, merge
  order (§10). The GitLab source is reserved until §6 is decided.

**Out of scope:**
- new CI drivers (GHA-002)
- new runtimes (GHA-003)
- the GitLab/step execution mode (§6)
- intake and sandbox on different hosts (a remote API with authentication)

The v1 API is local-only, but must not prevent that later.

## Design notes

### 1. Responsibilities

| Concern | Intake | Sandbox |
|---|---|---|
| CI credentials (GitHub App key, tokens) | **owns**, never passed to the sandbox except as the opaque agent registration env | never stores them |
| Demand, job acceptance, `minRunners`/`maxRunners` per pool, retries | **owns** | — |
| Labels / routing, runner groups | **owns** | — |
| Agent registration (JIT config etc.) | **owns** | passes the env into the sandbox |
| "Can this host take one more of class X?" (CPU/memory guarantees, disk, priority, `maxWait`) | asks | **owns** (admission moves here from `internal/scaler`) |
| Runtime choice, `allowedRuntimes`, isolation | names a class | **owns** |
| Volumes: shared / repo / workflow | sends neutral job metadata | **owns** mapping and mounting |
| Registry cache, per-sandbox tokens, login relay | — | **owns** (the GHA-015 token sync between daemons becomes one owner per host) |
| DNS forwarder, firewall, IPv6 policy | — | **owns** |
| Idle timeout / max lifetime | requests (per pool) | enforces, capped by the class |
| Sandbox lifecycle, adoption after restart | adopts its own via `List(owner)` | **owns** |
| Metrics | demand, acceptance, queue and startup latency, per driver/pool | capacity, admission, runtime, resources, cache, DNS, per sandbox |
| Privileges | runs as an unprivileged user | root phase + privilege drop, as today |

**Security gain:** the CI credentials leave the process that has root on the
host.

### 2. API v1 (sandbox side, consumed by the intake)

- **Transport:** HTTP+JSON over a unix socket, the same style as the existing
  control sockets (`internal/rebind`, `PUT /listen`).
- **Version:** in the path (`/v1`). The Go types live in a small module
  (`tools/<sandbox>/api`) that the intake imports, with a `replace`/`go.work`
  inside the repo. The API is a versioned public interface (AGENTS.md §4.5).
- **Access:** one socket per intake client. A per-client entry in the sandbox
  config lists the classes that client may use and gives the `owner` name it is
  bound to. The client can't choose its own owner.

| Call | Purpose |
|---|---|
| `GET /v1/classes` | classes visible to this client, their capabilities (from `runtime.Capabilities`), current headroom |
| `POST /v1/sandboxes` body: a `SandboxJob` (§9) | resolve against the class bounds (§10), then admission, then start. `201 {handle, resolved}`; `422` when the spec is outside the bounds (lists every violation); `429 {reason, retryAfter}` when admission says no (not an error) |
| `PUT /v1/sandboxes/{h}/job` body: the `job` and `live` parts of a `SandboxJob` | job started: the job's identity, live volume mounts, per-run metric labels, cache/DNS policy. Neutral fields only; the intake's driver computes `workflowKey` (GHA-002 §1). Start-time fields are rejected here (`422`) |
| `DELETE /v1/sandboxes/{h}` | stop and remove (owner-checked, as `Lifecycle.Remove` today) |
| `GET /v1/sandboxes` | inventory for adoption after either side restarts |
| `GET /v1/events` (SSE) | `exited`, `phase` (prep phases from `/run/gha-phases`), `evicted`. Replaces the in-process `Wait` |

**Failure semantics:**
- When the sandbox is down, the intake stops accepting jobs. It does not
  deregister pools.
- When the intake is down, sandboxes keep running. Idle ones expire by
  `lifetime.idle`, and the next intake reconciles through `GET /v1/sandboxes`.

### 3. Images: sandbox base + agent layer

The GHA-002 §4 layout, split by owner:

- **Sandbox base:** `ghcr.io/<owner>/lib-devops/<sandbox>-base:<v>`, released
  by the sandbox tool. It contains:
  - private dockerd
  - tini
  - the login relay (`docker-credential-gha watch`, renamed)
  - the registry/DNS env handling
  - the job-started hook
  - the confine step (GHA-017)
  - an entrypoint that execs the agent command

  Contract label: `sandbox/v1`.
- **Agent images:** `ghcr.io/<owner>/lib-devops/<intake>-agent-<driver>:<v>`,
  built `FROM` a pinned sandbox base and released by the intake tool. They add
  the CI agent (actions runner today). Contract label: `<driver>/v1`.
- **Preflight checks:**
  - The sandbox checks `sandbox/v1` and the class's runtime (GHA-017 image
    label `io.bbb.gha-scaleset.runtimes`).
  - The intake checks `<driver>/v1`.
- **Non-image runtimes** (`host`, VMs) get the same base as a rootfs or disk
  image, built from the same Dockerfile (GHA-017 already derives the `host`
  rootfs from the image digest).

### 4. Config split

Each top-level key of today's `config.schema.json` goes to one side:

| Today | Goes to |
|---|---|
| `app`, `token`, `url`, `driver`, `name`, `labels`, `runnerGroup`, `minRunners`, `maxRunners`, `aux` (as pools) | intake: `pools.<name>` |
| `runner.image` | intake (agent image per pool) |
| `runner.idleTimeout`, `runner.maxLifetime` | intake requests them; sandbox class caps them |
| `runner.runtime`, `runner.allowedRuntimes`, `runner.resources`, `runner.priority`, `runner.network`, `runner.dns.*`, `runner.registries`, `runner.registryMirror`, `runner.namePrefix`, `volumes.*`, `limits`, `network.allow` | sandbox: `classes.<name>` (+ root-only `allowedRuntimes`) |
| `host.*`, `registryCache.*`, `dns.*` | sandbox |
| `metrics.*`, `logLevel`, `logFormat`, `user` | both (each has its own) |

**Intake pools** name a sandbox class:

```yaml
pools:
  bbb-ci:     { driver: github, url: ..., labels: [...], class: default, maxRunners: 4 }
  payments:   { driver: github, url: ..., labels: [trusted-nested], class: trusted }
```

**Sandbox classes** keep today's profile inheritance (root defaults +
per-class overrides, root-only keys stay root-only).

### 5. Migration

- **Config:** a `migrate` subcommand (shipped by the sandbox tool, or a
  script, like `deploy/migrate-0.11.0.py`) turns one `config.yaml` into the
  intake and sandbox configs. Each profile becomes one pool + one class. The
  result must be equivalent: golden test over every file in `examples/`, with
  `-print-config` of both outputs compared field by field against the old one.
- **Containers:** the sandbox adopts existing runner containers by their
  current labels. The label keys are kept, or a read-both/write-new period is
  added, so the cutover needs no recreate. The fallback is a drain cutover:
  `maxRunners: 0`, wait, switch.
- **Deploy units:** `<intake>.service` (unprivileged) and `<sandbox>.service`
  (root phase + drop). `gha-registry-cache` and `gha-dns` stay as separate
  services, now owned by the sandbox tool's deploy tarball.
- **The `gha-scaleset` name:** the last gha-scaleset release documents the
  move. No compatibility binary unless the owner asks for one.

### 6. GitLab and step-based execution: reserved, not designed

GitHub, Jenkins, Buildkite and GitLab's docker/kubernetes executors run an
*agent inside* the sandbox (the v1 `agent` mode above). GitLab's custom
executor (and possibly other intakes) instead drives a prepared sandbox from
the *outside*, step by step (prepare → run script → cleanup).

v1 changes nothing for that mode, but it must leave room:
- `SandboxJob.mode` (§9). Only `agent` is accepted in v1; anything else is
  rejected with a clear error.
- Adding an `exec` mode later must be additive: a new sandbox capability +
  new endpoints. Field meanings of v1 must not change.

The model is to be decided in a separate discussion and then its own RFC.
Step mode matters for overrides (§10): a GitLab custom executor knows the job
and its variables *before* the sandbox exists, so every field of the spec,
including start-time fields, could be set per job there.

### 7. Repository layout and releases

```
tools/<intake>/    VERSION, go.mod, cmd/, internal/{ci,driver/*,intake}, image/agent-<driver>/, deploy/
tools/<sandbox>/   VERSION, go.mod, api/ (own module), cmd/, internal/{runtime/*,regcache,dnsfwd,netfw,...}, image/base/, deploy/
```

- **Workflows:**
  - `tools-<intake>-{pr,release}.yaml`
  - `tools-<sandbox>-{pr,release}.yaml`
  - the probe/bench workflows move with the code they test
- **Tags:** `<intake>-vX`, `<sandbox>-vX`. The immutable-release rules are the
  same as today.
- **Gate:** each tool keeps its own `make gate`, coverage floors and size caps.
  Shared helpers (`covergate`, `sizecaps`) move to a shared place, or are
  duplicated in this RFC and deduplicated later.
- **RFC prefixes:** each tool gets a new prefix in `rfc/README.md`. Open GHA
  tickets get a note naming their tool:
  - sandbox: GHA-001, 003, 014, 015, 019
  - intake: GHA-002
  - GHA-015 is mostly resolved by single ownership; re-check it after Phase B

### 8. Phases (each phase keeps a runnable, deployable tool)

| Phase | Result | Behaviour change |
|---|---|---|
| A — in-place seam | inside gha-scaleset, admission and everything in the "Sandbox" column move behind a Go interface identical to API v1 (`sandbox.Service`), called in-process with a `SandboxJob` (§9) built from today's profile; config keys tagged intake/sandbox in the option table; no `overridable` anywhere, so resolution is a no-op | none (goldens, `-print-config`, schema identical) |
| B — sandbox tool | `tools/<sandbox>` with the API over a unix socket, base image, deploy units; gha-scaleset uses it through an HTTP client implementing `sandbox.Service` | process split; config migrated |
| C — intake tool | gha-scaleset becomes `tools/<intake>` (pools → classes), agent image `FROM` base, own release | names, images, releases |
| D — cutover | migrate + deploy bbb-invoices (allowed), document the procedure for unus-ztna-runner-linux-1 (read-only for agents), archive gha-scaleset docs | operators switch |
| E — per-job overrides | `overridable` bounds in classes, the GitHub override source (§10.3), `422` on violations, override metrics | opt-in per class; classes without `overridable` behave exactly as after D |

E can start once A is merged (resolution runs in-process too). The GitLab
source in §10.3 is not part of E; it follows the §6 decision.

### 9. `SandboxJob`: the neutral job spec

The one document the intake sends and the sandbox accepts. It is YAML or JSON
with a JSON Schema published by the sandbox tool (`job-sandbox
-print-job-schema`, shipped in the release like `config.schema.json`), and Go
types in `tools/<sandbox>/api`.

```yaml
apiVersion: sandbox/v1
kind: SandboxJob
mode: agent                  # v1: agent only (§6)
class: trusted               # admin-defined class; bounds come from it (§10)
name: bbb-ci-7f3a            # sandbox name; the sandbox prefixes/validates it
pool: payments               # intake pool, for metrics only
agent:                       # agent mode: what runs inside
  image: ghcr.io/.../agent-github:1.0.0
  contract: github/v1
  env: { ACTIONS_RUNNER_INPUT_JITCONFIG: ... }   # opaque, never logged
start:                       # start-time fields: fixed once the sandbox exists
  runtime: runc
  resources: { cpus: 4, memoryMB: 8192, diskMB: 20000, pids: 4096 }
  priority: 10
  lifetime: { idle: 10m, max: 2h }
  network: { dns: { aaaa: false } }
live:                        # live fields: may also be sent with PUT .../job
  volumes:
    - { kind: workflow, mountPath: /cache }
  registries: { private: true }
  metrics: { labels: { team: payments } }
job:                         # identity; set by the intake from the CI API (§10.2)
  driver: github
  id: "123"
  owner: bigbadbyte
  repository: arx-nodes-monorepo
  workflowKey: [".github/workflows/tests.yaml"]
  runID: "456"
  event: pull_request
  ref: refs/pull/42/merge
  protectedRef: false
  fork: true
```

Rules:

- **Two field kinds.** `start` fields need a new sandbox to change: runtime,
  image, resources, disk, network shape. `live` fields can change on a running
  sandbox: volumes, cache/DNS policy, metric labels, and later firewall rules.
  The kind is part of the schema (a `x-sandbox-apply: start|live` annotation).
  The sandbox rejects a start field sent to a running sandbox, never silently
  ignores it.
- **Omitted means "class default".** A spec with only `class`, `agent` and
  `job` is valid; that is what Phase A sends.
- **Resolution result.** `201` returns `resolved`: the full effective spec
  after defaults and overrides. It is logged at debug level without
  `agent.env`, and it is what `run` replays.
- **Tooling:**
  - `job-sandbox validate [--class C] spec.yaml`: checks the schema and, with
    a class, the bounds. No side effects.
  - `job-sandbox run spec.yaml`: starts a sandbox from a saved spec through
    the same API, for debugging without a CI system. It needs `agent.env`
    supplied by the operator, or a `--shell` entrypoint override, which is
    allowed only for classes that permit it.
- **Versioning.** `apiVersion` is the contract. Adding optional fields is
  backward compatible. Renaming fields, changing what a field means, or making
  a field required needs `sandbox/v2`. During a migration window the sandbox
  accepts both versions.

### 10. Per-job overrides

#### 10.1 Bounds belong to the admin (class config)

Where a job's sandbox settings come from, in order (later wins, always inside
the bounds):

1. sandbox class defaults
2. intake pool settings
3. per-job overrides, from trusted sources only (§10.3)

The class says what may be overridden, and how far:

```yaml
classes:
  default:
    runtime: sysbox-runc
    resources: { cpus: 2, memoryMB: 4096 }
    overridable:
      resources.cpus:      { max: 8 }
      resources.memoryMB:  { max: 16384 }
      lifetime.max:        { max: 4h }
      volumes:             { kinds: [workflow, repo] }
      metrics.labels:      { keys: [team] }
      when: { protectedRef: true }   # optional: overrides only on protected refs
```

- If a field is not listed, it can't be overridden. `runtime` and anything
  that weakens isolation (network allow-lists, privileged features) can't be
  listed unless `runner.allowedRuntimes` already permits that runtime for the
  class.
- A value outside the bounds is rejected (`422`, listing every violation). It
  is never clamped, so a mistake shows up in the job log instead of producing
  a smaller sandbox nobody asked for.
- The intake reports a `422` to the CI system as a failed job with the
  violation text, where the driver can do that (GitHub: the job fails at
  setup). It never retries the request.

#### 10.2 Trust: who may set what

On pull requests, the CI-side configuration (workflow files, labels,
variables) is written by whoever opened the PR, possibly from a fork.

- `job.*` fields (owner, repository, event, ref, protectedRef, fork) are set
  only by the intake driver, from the CI system's API. They are never taken
  from job-supplied configuration. The sandbox treats them as facts for
  `when:` conditions, volume keys and registry-cache authorization.
- Override **values** may come from job-supplied configuration, but they are
  checked against the bounds, and the `when:` conditions use the trusted
  `job.*` facts.
- `agent.env` is opaque to the sandbox and is never used for decisions.

#### 10.3 Override sources per driver

The intake translates what each CI system already offers. Users don't need to
learn a new file format.

| Driver | Start-time fields | Live fields | Source |
|---|---|---|---|
| GitHub | **per pool only**, see below | per job | `runs-on` labels pick the pool; live overrides from an allow-listed set of job metadata the scaleset API returns at job start (to verify: which fields are available; the actions-runner env is not visible to the intake) |
| GitLab | per job (step mode, §6) | per job | CI variables (e.g. `SANDBOX_CPUS`); reserved until §6 is decided |
| Jenkins (GHA-002) | per node label | per job | node labels; build parameters for live fields |

**The GitHub limitation.** With scale sets, the registration (JIT config,
`internal/driver/github/github.go` `Register` → `GenerateJitRunnerConfig`) is
for a *runner*, not a job. GitHub gives any matching job to whichever idle
runner of that scale set comes first, so the sandbox is created before the
job is known. That means start-time fields can't vary per job on GitHub. A
job gets different resources or another runtime by choosing another pool
(`runs-on`), which is what profiles do today. Verify this against the
`actions/scaleset` API before Phase E; if a per-job registration exists, this
row changes.

A repository file (`.sandbox.yaml`) as an extra source is **not** in this RFC.
If it is added later, on pull requests it must be read from the default
branch, not from the PR's commit (§10.2).

#### 10.4 Metrics and audit

- `sandbox_overrides_total{class, field, result="applied|rejected"}`.
- The resolved spec (without `agent.env`) is attached to the per-run metrics
  and logged once per sandbox, so "why did this job get 8 CPUs" can be
  answered afterwards.

## Acceptance criteria

- [ ] Owner confirms the tool names (working names `ci-intake`,
      `job-sandbox`), the new RFC prefixes, and the per-key table in §4.
- [ ] Phase A merged with no behaviour change. Proven by the existing goldens
      (Docker create requests, every example's runner template and admission
      inputs, `-h`, `-print-schema`, `-print-config`).
- [ ] API v1 documented as a versioned interface, including:
      - the `mode` field reserved (§6)
      - per-client class access and the `owner` binding
      - admission refusal as `429` with a reason

      Contract tests run the same suite against both the in-process
      implementation and the HTTP client.
- [ ] The intake process runs without root and without access to the Docker
      socket, and the sandbox process never reads CI credentials. Verified by
      the systemd units and a test.
- [ ] Two tools under `tools/`, each with VERSION, `make gate`, release
      workflow, images and deploy tarball. The first releases are published.
- [ ] Config migration golden-tested over every file in `examples/`.
      Container adoption across the cutover is tested with the fake runtime
      and verified live on bbb-invoices.
- [ ] `SandboxJob` v1 (§9): JSON Schema published in the release, Go types in
      `api/`, `x-sandbox-apply` on every field, `validate` and `run`
      subcommands. Golden tests: every `examples/` profile → the spec the
      intake sends → the resolved spec equals today's runner template.
- [ ] Start fields sent to a running sandbox are rejected (`422`), with a
      test per field kind.
- [ ] Overrides (§10), Phase E:
      - [ ] `overridable` bounds, including `when:` conditions on trusted
            `job.*` facts. Out-of-bounds values are rejected with every
            violation listed, never clamped.
      - [ ] `runtime` and isolation-weakening fields can't be made overridable
            beyond `allowedRuntimes`. Config load rejects this, with a test.
      - [ ] Tests for the trust rules: job-supplied config can't set `job.*`;
            a fork PR can't trigger `when: {protectedRef: true}` overrides.
      - [ ] GitHub source implemented after the scaleset API check in §10.3,
            with the result recorded in this RFC. The GitLab source is left to
            the §6 RFC.
      - [ ] Override metrics and the resolved-spec audit log line (§10.4).
- [ ] README, PROJECT.md (each tool), rfc/README.md prefixes and PROGRESS.md
      updated. Open GHA tickets annotated with their new tool.

## Validation

- Unit and contract tests (fakes in each tool's `testutil`).
- Kill tests:
  - kill the sandbox with jobs running: the intake stops accepting, then
    resumes
  - kill the intake: sandboxes keep running, and the intake adopts them on
    restart
- Live on bbb-invoices:
  - the GHA-021 login probe and the container-jobs probe pass through the new
    pair
  - `/metrics` from both tools covers today's dashboards (list the renamed
    series)
  - Phase E: one override inside the bounds is applied, and one outside them
    fails the job with the violation text in the GitHub job log
- `job-sandbox run` replays a resolved spec saved from a live job, on a
  scratch class

## Completion
- Commit/PR:
- Date:
- Notes:
