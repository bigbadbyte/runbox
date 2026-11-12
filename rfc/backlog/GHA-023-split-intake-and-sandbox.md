---
id: GHA-023
title: Split gha-scaleset into two tools - a CI job intake and a job sandbox host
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

## Scope

**In scope:**
- the split
- the API between the tools (v1)
- the config split and its migration
- the image split (sandbox base + agent layer)
- releases and deploy units
- moving open RFCs to the tool they belong to
- the new RFC prefixes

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
| `POST /v1/sandboxes` `{class, name, pool, agent:{image, env, contract}, lifetime:{idle, max}, priority}` | admission + start. `201 {handle}`, or `429 {reason, retryAfter}` when admission says no (not an error) |
| `PUT /v1/sandboxes/{h}/job` `{id, owner, repository, workflowKey, runID, event, driver}` | job started: live volume mounts, per-run metric labels, cache/DNS policy hooks. Neutral fields only; the intake's driver computes `workflowKey` (GHA-002 §1) |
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
- `POST /v1/sandboxes` takes a `mode` field. Only `agent` is accepted in v1;
  anything else is rejected with a clear error.
- Adding an `exec` mode later must be additive: a new sandbox capability +
  new endpoints. Field meanings of v1 must not change.

The model is to be decided in a separate discussion and then its own RFC.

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
| A — in-place seam | inside gha-scaleset, admission and everything in the "Sandbox" column move behind a Go interface identical to API v1 (`sandbox.Service`), called in-process; config keys tagged intake/sandbox in the option table | none (goldens, `-print-config`, schema identical) |
| B — sandbox tool | `tools/<sandbox>` with the API over a unix socket, base image, deploy units; gha-scaleset uses it through an HTTP client implementing `sandbox.Service` | process split; config migrated |
| C — intake tool | gha-scaleset becomes `tools/<intake>` (pools → classes), agent image `FROM` base, own release | names, images, releases |
| D — cutover | migrate + deploy bbb-invoices (allowed), document the procedure for unus-ztna-runner-linux-1 (read-only for agents), archive gha-scaleset docs | operators switch |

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

## Completion
- Commit/PR:
- Date:
- Notes:
