# PROJECT — runbox

Durable project context (AGENTS.md §1). Session state lives in [PROGRESS.md](PROGRESS.md),
tickets in [rfc/](rfc/README.md), open questions in [QUESTIONS.md](QUESTIONS.md).

## Purpose and boundaries

runbox runs processes, and CI jobs, in isolated boxes ("sandboxes") on one Linux host.

- A library (the core module) with no dependency on its users (`deps_test.go`; the gate also
  rejects any `wisp` or `gha-scaleset` import).
- A GitHub Actions frontend (`adapters/gha`, gha-scaleset's successor).
- A workflow runner of its own (RFC 003–005): GitHub Actions syntax plus typed runbox
  extensions, the `runbox` CLI and, later, a control plane.

Owner decisions that shape the work (QUESTIONS.md):

- Q20: this branch line *is* runbox (a large refactor). `origin/main` is a separate lineage
  (runbox `v1.0.0`, gha-scaleset history) with no shared commit; a merge comes later. Work stays
  on `claude/*` branches.
- Q21: the workflow spec is GitHub Actions syntax plus typed runbox fields.
- Q22: API and CLI first (no web UI in v1). Q23: single tenant with scoped tokens.

## Invariants

- Isolation is never weakened silently: `Select` picks a backend with every required property or
  fails with `ErrIsolationUnavailable` (README "Properties and presets"). Unsupported spec
  fields are rejected, never ignored (features).
- Teardown never crosses mounts or devices and never removes anything outside its own prefix
  (README "Safety", `safefs`).
- Another program's containers are never touched (engine ownership labels, `ErrForeign`).
- A GitHub workflow key means what it means on GitHub; runbox only adds keys (RFC 003, archived).
- This host runs the live runbox 1.0. Tests use throwaway names and never touch its units,
  networks, chains or directories (PROGRESS.md working rules).

## Layout

| Path | What |
|---|---|
| `control/*` | RFC 005 control plane (WIP): `control/sched` job queue, `control/store` state port + contract, `Memory`; `control/store/sqlite` (own module, pure-Go SQLite) server default; `control/api` HTTP API (OpenAPI golden in `control/api/testdata`), `control/ledger` (lease-fenced writes about a held run, shared by in-process workers and the worker endpoints), `control/worker` (runs leased runs with `run/exec` through `Queue`/`Ledger` ports), `control/server` (wiring; `runbox server`), `control/client` (API client; `runbox submit|runs|logs|cancel`; also the remote `Queue`/`Ledger` of `runbox worker` and the pool calls), `control/api` runner registrations (`Runners`, `MemRunners`; scope `pools:run`, single-use `rbr_` tokens); `control/kv` vars/secrets port (`Memory`, `File`, AES-256-GCM sealed with a key; secret values only to the lease holder, never in API replies); CI driver `runbox` in `adapters/ci/driver/runbox`, shared pool contract `adapters/ci/ci/citest`; the SQLite-linked binary is `control/store/sqlite/cmd/runbox` |
| `/` (module `github.com/bigbadbyte/runbox`) | runtime core: `Backend`, `Sandbox`, `Spec`, properties, presets, `Registry`, `Select`, `Run` |
| `host`, `oci/runc`, `backends/*`, `hostrun`, `engine` | backends and the engine port |
| `engine/docker` (own module) | Docker Engine adapter |
| `hub` | host layer: profiles, `SandboxJob` v1, admission, lifetimes, adoption, events |
| `sandboxtest` | test kit: `Fake` backend, contract suites, in-memory engine |
| `safefs`, `seccomp`, `uidslots`, `internal/seams` | safety helpers |
| `spec`, `spec/expr` | workflow parser, expressions, JSON Schema (RFC 003) |
| `run/*` | workflow execution (RFC 004): `run/plan` planner, executor, agent |
| `cli`, `cmd/runbox` | the `runbox` command tree |
| `adapters/ci` (own module) | generic CI layer (RFC 002) |
| `adapters/gha` (own module) | GitHub Actions frontend `sandbox-adapter-gha` |
| `examples/` | runbox workflow examples and hub runner configs (tested in `spec`, `adapters/ci/config`, `adapters/ci/hubrunner`) |
| `deploy/soak`, `testdata/soak`, `testdata/soak-gh` | soak test instance `rbxsoak` (bundle, install, unit, driver `soak.sh`; GitHub side `rbxgh`, `gh-*.sh`) and its workflow suites (RFC 011) |
| `rfc/` | tickets: `backlog/`, `wip/`, `on_hold/`, `archive/` |

## Commands

- Gate: `scripts/gate.sh` (all five modules: build, vet, gofmt, `-race` tests, ≥ 90 % coverage
  per package, import ban). Size caps (DEVELOPMENT.md §2.6) are checked in review.
- Root-only tests: `scripts/test-root.sh [pkg ...]` (throwaway containers only).
- Live tests: `scripts/test-docker-live.sh [sysbox|gvisor]`, `scripts/test-gha-adapter-live.sh`, `scripts/test-runbox-live.sh` (RFC 005 end to end).
- Soak (on a server, beside a live runbox): `deploy/soak/bundle.sh DIR`, then in `DIR/rbxsoak`
  `sudo ./install.sh && sudo ./soak.sh [rounds]`; `sudo ./examples.sh` runs examples/ live;
  `sudo ./uninstall.sh` removes it (README). GitHub side: `sudo ./gh-install.sh`,
  `./gh-soak.sh [rounds]`, `sudo ./gh-uninstall.sh` (instance `rbxgh`, label `rbxsoak`).
- Build/release (RFC 012): `scripts/build.sh VERSION DIR` (tarballs and raw binaries per arch, schema,
  `install.sh`, `SHA256SUMS`; `PLATFORMS=linux/amd64` for one); `scripts/version.sh BRANCH`.
  Install smoke tests: `scripts/test-install.sh dry|full`, `scripts/test-upgrade.sh` (1.0 →
  this → back; both `full` and upgrade need sudo docker with sysbox, not on runners);
  `scripts/check-units.sh`.
- Goldens: `go test ./spec -run 'Corpus|SchemaGolden' -update`; `hub` schema; backend table
  `SANDBOX_UPDATE_README=1 go test -run TestBackendTableCurrent .`.
- Go: the core module is `go 1.25.0`; run Go commands in each module's directory.

## Releasing

Branch pre-releases (RFC 012): every shipped push to `claude/**` runs `.github/workflows/pr.yaml`
checks on our runners (`bbb-ci`), then `release.yaml` publishes `v0.0.1-<branch>-<ts>-<sha7>`
(GitHub pre-release with tarballs, raw binaries, `install.sh`, `SHA256SUMS`; runner image
`ghcr.io/bigbadbyte/runbox/gha-runner:<version>`, 2 arches). Versions are immutable; a re-run
fails. `cleanup.yaml` (manual) deletes old ones (Q47). Install: `install.sh` from the release;
runbox 1.0 hosts: the tarball's `deploy/upgrade-from-1.0.sh` (adapters/gha/SWITCH.md). The
pipeline moves to `main` with the switch (RFC 001/002, owner's call); per-module git tags
(README "Versions") are not used yet.
