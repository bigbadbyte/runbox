# gha-scaleset — development

The repo-wide process lives in [`AGENTS.md`](../../AGENTS.md) and
[`DEVELOPMENT.md`](../../DEVELOPMENT.md) (generic on purpose). This file fills
in the project-specific parts they ask for: what gha-scaleset is (§1), its
domain invariants (AGENTS §4, DEVELOPMENT §2.1), the package rings (§4) and the
commands (AGENTS §5). Product behaviour is specified by the GHA RFCs in
[`rfc/`](../../rfc) and described for operators in [`README.md`](README.md).

## What it is (one screen)

```text
GitHub Actions (scale set API)                       host (Docker + Sysbox)
  job queued ─▶ message session ─▶ ci.Pool ─▶ scaler ─▶ runtime ─▶ runner container
                (driver/github)    (port)     policy:     (Docker   (own dockerd,
                                              min/max,    adapter)   ephemeral)
                                              budget,
                                              admission
  side services:  registry cache (pull-through, per-runner auth)   firewall (netfw)
                  metrics (/metrics, /healthz, /readyz)            slices, disk images
```

One daemon serves several profiles (GitHub orgs/repos), each a scale set and a
CI session; a runner is one container for exactly one job. The registry cache
is a separate service (`gha-scaleset registry-cache`), reached by runners over
the runner bridge.

## Domain invariants (correctness, not style)

A change that breaks one of these is a bug even if every test passes. Each has
tests; the RFC defines it.

1. **Capacity is released only after the container is confirmed gone.** A
   runner keeps its budget slot and admission booking through failed removals
   and CI reconnects (GHA-004, GHA-005, GHA-011).
2. **Owners never touch each other's runners.** Containers carry an owner key
   (`profile/scale set`); list, adopt and remove filter by it, and removal of a
   foreign container is refused (GHA-002 profiles).
3. **A runner gets cached registry content only after the upstream accepted
   that runner's own credentials** (per-runner token; no cross-tenant reads)
   (GHA-006, GHA-010).
4. **Runners can reach the internet and DNS, nothing else on the host or its
   networks**, except explicit `network.allow` entries and the registry cache
   port. The firewall is applied gap-free (GHA-009).
5. **Least privilege.** Root only for setup; the daemon then runs as `user:`
   with exactly the capabilities per-job volumes need (none without them),
   `no_new_privs`, reduced bounding set (GHA-009).
6. **Profiles may only tighten the root.** Ceilings only go down, floors only
   up; `0 = unlimited` ceilings can't be escaped by a profile; global keys are
   root-only (GHA-002, GHA-011).
7. **Config semantics are identical across file, flags and env**; unknown and
   removed keys are errors, never ignored (removed keys name their
   replacement) (config, GHA-011).
8. **No guarantee = no change.** Without `runner.resources.min` nothing is
   booked and runners start exactly as before; admission never stops a
   running job (GHA-011).
9. **Unknown is not zero.** Metrics leave a series out (or say `""`) rather
   than inventing a value; a runner without a job has no `job_info` (GHA-008,
   GHA-013).

## Package rings (ports and adapters)

| Ring | Packages | Imports |
|---|---|---|
| Core policy | `internal/scaler` (scaling, budget, admission ledger, job lifecycle), `internal/ci` (driver port + registry) | only ports: `ci.Pool`, `runtime.Runtime` (split into `Lifecycle`/`Inventory`/`Inspector`), `RegistryCache`, `RunnerDisk` |
| Config | `internal/config` (option table = single source for defaults, flags, env, schema, help) | no OS/transport except reading the config file |
| Adapters | `internal/driver/github` (registered as `github`), `internal/runtime` (Docker), `internal/regcache`, `internal/netfw`, `internal/slices`, `internal/diskimg`, `internal/privdrop`, `internal/resources`, `internal/metrics` | their environment |
| Wiring | `cmd/gha-scaleset` (`daemon` struct: profiles, shared budget/ledger/cache link) | everything |
| Test fakes | `internal/testutil` (runtime fake, mounter fake) | never imported by production code |

Extension points are registries/interfaces: a new CI system is a driver
package registering with `ci.Register` (see GHA-002); a new runtime implements
`runtime.Runtime` (GHA-003); a new config key is one entry in its
`internal/config/options_*.go` group (help, schema, flags and env follow).

## Commands (the gate)

```bash
make gate        # everything CI enforces, in one go:
make test        #   go vet (linux + darwin) and go test -race
make sizecaps    #   hard size caps (DEVELOPMENT.md §2.6); exceptions with reasons in sizecaps-exceptions.txt
make cover       #   coverage: total >= 80%, packages >= 80% unless coverage-floors.txt says why not
make schema      # regenerate config.schema.json after changing options (CI fails if stale)
```

Example: a function grows past 60 lines.

```console
$ make sizecaps
FAIL func-lines internal/scaler/scaler.go:Scaler.reconcile = 64 (cap 60)
```

Split it (extract a step, a table, a small type). Only if splitting genuinely
hurts, add a line to `sizecaps-exceptions.txt` with the reason; an exception
that no longer matches fails the gate, so the list can't rot.

Live checks that need a real host (root, Docker, Sysbox, iptables, GitHub)
are scripts under [`docs/spikes/`](docs/spikes) with their recorded results;
the RFC of each feature links them.
