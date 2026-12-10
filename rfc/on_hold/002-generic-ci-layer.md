---
id: "002"
title: "runbox: split adapters/gha into a generic CI layer and a GitHub driver"
state: ON_HOLD
owner: claude
depends: ["001"]
---

# RFC 002 — runbox: generic CI layer + GitHub driver

## Status
**On hold (2026-12-10): code complete, every acceptance box ticked, gate green
(`claude/ci-split`).** It cannot be archived or released before RFC 001 (`depends`), which is on
hold for Q20 (merge with `origin/main` later). Parked so that RFC 003 can be the one WIP.

Proposed 2026-12-02 (roadmap step 2, supervisor: "Proceed headlessly with 1 and 2"). It is built
on branch **`claude/ci-split`** in `bigbadbyte/runbox`, cut from `claude/import`. It is not
merged into a release until step 1 (the GitHub switch, RFC 001 / QUESTIONS Q18) runs in
production: "Don't rename anything before production runs on it."

**Branch point.** `claude/ci-split` starts from `claude/import` @ `b0b3df2`, whose
`adapters/gha` ports gha-scaleset from **lib-devops `main` @
`31d12c4f194880cbd8658ba946c9cdb7c9313594`** (2026-11-27; tag `gha-scaleset-v0.23.0` + two
docs-only commits). gha-scaleset changes after that commit are not in the split; port them to
`claude/import` first, then merge into `claude/ci-split`.

**WIP while 001 is open (2026-12-02):** the supervisor asked for steps 1 and 2 together; this
work stays on its branch and is not released before RFC 001 is done, which is what `depends`
guards. Branch now based on `claude/import` @ `f531761`.

**Progress.** Golden tests done (`ci-split`): `adapters/gha/metrics/testdata/{core,segments}_*.golden`
(every metric desc: name, help, variable labels; default and all-on options; segments
`runners`, `per_run`, `clonevol`, `dns`, `registry_cache`) and
`adapters/gha/configtest/testdata/{flags,env}.golden` (was `config/testdata`), `print-config/*.golden` (all 18 YAML
examples). Each was checked byte for byte against the same output from lib-devops `31d12c4`.
The check found two parity bugs, fixed on `claude/import` (`de4f52c`): eleven core help texts
had been reworded, and the `dns` / `registry_cache` segments were missing. Schema: the existing
`TestCommittedSchemaUpToDate`.

**Progress 2026-12-10 (host isolation, done):** package `adapters/gha/instance`.
`instance.Default` holds today's names exactly (tested field by field). `instance.Named(name)`,
chosen by `-instance <name>` or env `GHA_SCALESET_INSTANCE`, moves every host-wide name. That
covers the container prefix, sticky prefix, slices, host runner units, user id block
(`0x72000000`, 16 slots) and firewall chains. It also covers the network and its label, the
stage, state and run dirs, and the DNS and registry cache sockets and dirs. The gha-scaleset
switch guard is off for a named instance. The `-instance` flag is part of the command, not
the config, so the config goldens are unchanged. `depends: ["001"]` is still open: the owner
said on 2026-12-10 "stay in our branch", so this work proceeds on the branch, and nothing is
released before 001. Next: the profile type, then the namespace and env prefix as parameters.

**Progress 2026-12-10 (profile, done before the moves):**
- `metrics.Options.Namespace` ("" = `gha_scaleset`) reaches every series, including clonevol,
  dns, registry_cache and per_run. `metrics/namespace_test.go` checks that all series are
  `ci_test_*`.
- `config.SetEnvPrefix` (default `GHA_SCALESET_`) covers env names, env parsing (root, aux,
  volumes, deprecated, removed) and help, schema, profile and volume texts.
  `config/envprefix_test.go` checks a `CITEST_` prefix with no `GHA_SCALESET` anywhere.
- Package `adapters/gha/profile` holds `Profile` and `profile.GitHub`. It moves to
  `adapters/ci/profile` with the package moves.
- `cmd/.../profile.go` `applyProfile` sets the namespace, env prefix (also `JOB_MOUNTS`,
  `CONFIG_DOC`, `INSTANCE`), image labels, phases file and runner name prefix.
- `profile/deps_test.go`: no package except `driver/github` and the binary imports
  `actions/scaleset` or the driver.
- Goldens and schema are unchanged.
- **Deviation from Design 1 ("no package globals"):** the names are set once at startup through
  setters, as `instance` does, instead of being passed at construction. Threading the value
  through every constructor would touch most packages before the moves. Revisit while moving
  each package to `adapters/ci`.
- The switch guard label `io.bbb.gha-scaleset.managed` stays fixed: it detects the old
  gha-scaleset's runners.

**Plan for Design 2 (driver-owned keys), from reading the code:**
- Today `config.Config` has `App AppConfig`, `Token` and `ScaleSet.RunnerGroup`.
  `credentialsOptions()` (group 2 of `optionGroups`) and `runnerGroup` (in `scalesetOptions`)
  bind to those fields. Only `Config.PoolSpec`, `App.finalize`/`validate` and `drop.go` (key
  file paths) read them; the scaler and app never do.
- Step 1: a registry of option groups, `config.RegisterOptionGroup(after string, g func()
  []Option)`, with an exported `Option` builder. `optionGroups` then becomes the core groups plus
  registered ones at their recorded positions, so the help, schema and golden order stay the
  same. The GitHub driver package registers `credentials` after `scaleset`.
- Step 2: the driver's values live in a driver section that the driver decodes. The YAML keys
  stay top level (`app`, `token`) through an inline `map[string]yaml.Node`, so `-print-config`
  and the schema stay byte-identical. `PoolSpec.Credentials` then comes from
  `Driver.Credentials(section)`.
- Gate each step on the unchanged `flags`/`env`/`print-config` goldens and the schema test.

**Progress 2026-12-10 (moves, step 1 done):**
- New module `adapters/ci`, with `adapters/gha` using `require` and `replace ../ci` (open
  question 1: default taken). `ci` and `profile` moved there.
- `ci/deps_test.go` checks the module has no GitHub or `adapters/gha` dependency.
- `scripts/gate.sh` now gates four modules. `adapters/ci/README.md` documents the profile, the
  driver contract and the image contract.
- **Move order** follows the import graph, leaves first:
  1. `netfw`, `resources`, `stage`, `diskimg`, `slices`, `runtime`, `clonevol`, `instance`,
     `testutil`, `configuration`;
  2. `hostnet`, `hostsvc`;
  3. `config` (after Design 2 moves the GitHub keys out);
  4. `jobvol`, `rundisk`, `clonemgr`, `scaler`;
  5. `metrics`, `netsetup`, `privdrop`, `privhelper`, `app`.

  Each step is `git mv` + import rewrite + gate.
- **Moves 1 and 2 done:** every leaf plus `hostnet` and `hostsvc` now live in `adapters/ci`.
  `adapters/ci/go.mod` requires the core (`replace ../..`) at the same `x/crypto`/`x/sys`
  versions gha uses (no bumps). `scripts/test-root.sh` knows `adapters/ci/*` (root tests of
  `stage`). `adapters/gha/config/deps_test.go` (now `configtest/deps_test.go`) checks the packages left in gha;
  `adapters/ci/ci/deps_test.go` covers the moved ones.
- **Design 2 done (driver-owned keys):** `ci.Configurable` (`Config() ConfigSpec`, `Finalize`,
  `Validate`, `Credentials`) replaces the planned `Options() []config.Option`, so `ci` never
  imports `config`. The GitHub driver declares `app.*` and `token` with their old help texts and
  checks (`driver/github/config.go`); config keeps their values in `Config.DriverValues` and
  absorbs the top-level YAML keys through an inline `Rest` map (unknown keys still refused).
  Drivers are picked up through `ci.Watch`. Help, env, schema and `-print-config` goldens
  are byte-identical; reload class of driver keys = profile; `handoffFiles` uses
  `Config.SecretFiles()`. `runnerGroup` stays a core key (`PoolSpec.Group` is driver-neutral).
  Test-only change: tests read `c.DriverValue("token")` instead of `c.Token`, with the same
  expectations. Packages that must not link the GitHub driver (`app`, `rundisk`) register
  `testutil.TokenDriver` as `github` in their tests.
- **Move 3 done (`config`):** `adapters/ci/config`. Its tests stay generic: they register
  `testutil.AppDriver` (the GitHub driver's keys and checks, without the GitHub code) and
  `testutil.RegisterGHARuntimes` (was `config/backend_test.go`). The tests of what the GitHub
  binary ships moved to `adapters/gha/configtest` (tests only, real driver): goldens and
  `testdata/`, committed schema, examples, deploy example, PARITY.md runtimes table, the
  module deps guard, and `TestAppDriverMatchesGitHub` (stand-in = real keys and verdicts).
  New exported read-only API for that: `config.Keys()` (`KeyInfo`) and `config.VolumeFields()`.
  `adapters/ci` gains the test dependency `jsonschema/v6 v6.0.3` (gha's version). The gate
  skips coverage for test-only packages (`[no statements]`).
- **Move 4 done:** `jobvol`, `rundisk`, `clonemgr`, `scaler` in `adapters/ci` (no new
  dependencies; `scripts/test-root.sh` lists them under `adapters/ci/`).
- **Move 5a done:** `metrics`, `netsetup` (+`dockernet`), `privdrop`, `privhelper` in
  `adapters/ci`. `adapters/ci` now requires docker `v28.5.2+incompatible` and prometheus
  (`client_golang v1.25.0`, `client_model v0.6.3`); every shared indirect (otel `v1.47.0`, ...)
  is pinned to gha's version (plain `go mod tidy` picks docker `api@v1.57.1`, which fails).
  The gha deps guard now checks that `go list` saw the cmd and the driver, not a package count.
- **Move 5b done (`app`):** `adapters/ci/app`; `adapters/ci` requires `engine/docker`
  (`replace ../../engine/docker`), indirects pinned to gha's (`go-ansiterm`, `moby/sys/sequential`).
  `adapters/gha` is now `cmd/sandbox-adapter-gha` + `driver/github` + `configtest` + shipped files.
- `TestReloadProfiles` ("timed out: aux started") sometimes fails under the full gate's load.
  This predates RFC 002: 0 of 12 runs fail alone, before and after these changes.

## Problem
`adapters/gha` (the `sandbox-adapter-gha` binary) is gha-scaleset's successor. Most of it is not
GitHub-specific: scaler, admission, volumes, clone pools, disks, firewall, metrics, config
loading, reload, root helper. But GitHub names are hard-wired throughout:

- metric namespace `gha_scaleset` (const `metrics.ns`, ~135 literal uses incl. help texts and
  `clonevol.go`'s `"gha_scaleset_volume_"`);
- env prefix `GHA_SCALESET_` (`config.EnvName`, `removed.go`, `deprecated.go`,
  `profiles_args.go` `GHA_SCALESET_AUX_`/`_VOLUMES_`, `jobvol.EnvMounts`,
  `reloadwire.envDocFile`);
- image labels `io.bbb.gha-scaleset.*` (`app/runtime.go`), phases file `/run/gha-phases`
  (`scaler/boot.go`), name defaults `gha-<name>-`, `gha-sticky`, `gha-host-runner-`;
- the driver interface already exists (`ci.Driver`, `ci.Pool`, `ci.Register`) and `github` is
  its only implementation, but the config schema has GitHub keys (`app.*`, `runnerGroup`) at
  top level.

A GitLab or Bitbucket driver (roadmap step 4) would otherwise either inherit `gha_scaleset_*`
metrics and `GHA_SCALESET_*` env, or fork the adapter.

## Goal / scope
- A **generic CI layer** (`adapters/ci`: scaler, app, config core, metrics, host services,
  root helper, the `ci` driver interface) that knows no CI system.
- A **GitHub driver** (`adapters/ci/drivers/github`, plus the GitHub config profile) and the
  `sandbox-adapter-gha` binary as a thin main that picks the GitHub **profile**.
- A profile sets the **metric namespace**, **env prefix**, image label prefix, phases-file path
  and name defaults. Defaults for GitHub = today's values, **byte-identical**.
- **Host-isolation names (added 2026-12-10, owner: mock the release locally without clashing
  with the live runbox):** the profile also sets the host paths and ids that are hard-wired
  today: stage, state and run dirs, systemd slices `gha-runners*.slice`, host runner units,
  the subuid block `gha-host-runners` (`0x70000000`), firewall chains `GHA-CI`, the network
  default `gha-ci` and its label, container and sticky prefixes, and the DNS and registry cache
  sockets and dirs (implemented: `adapters/gha/instance`, `-instance <name>`). GitHub defaults unchanged; a `dev`
  config can move every one of them so a local install shares nothing with the host's runbox
  (live on this host: `runbox.service`, mounts under `/run/gha-scaleset/stage`, network `gha-ci`).
- Out of scope: new drivers (step 4), custom job spec (step 3: RFC 003–005), renaming anything
  that the GitHub binary exposes.

## Design
1. **Profile type** (`adapters/ci/profile`):
   ```go
   type Profile struct {
       Binary         string // "sandbox-adapter-gha"
       MetricNS       string // "gha_scaleset"
       EnvPrefix      string // "GHA_SCALESET_"
       LabelPrefix    string // "io.bbb.gha-scaleset."  (image contract, runtimes, managed network)
       PhasesFile     string // "/run/gha-phases"
       NamePrefix     string // "gha-"  (namePrefix default gha-<name>-, gha-sticky, gha-host-runner-)
       DefaultDriver  string // "github"
   }
   ```
   One value, passed down at construction (no package globals); `profile.GitHub` is the only
   built-in. Config options get the env prefix from it; `metrics.NewRegistry` takes the
   namespace; help texts that quote metric names use a `{ns}` placeholder rendered once.
2. **Driver-owned config keys.** `ci.Driver` gains `Options() []config.Option` and
   `Credentials(c) ci.Credentials`. GitHub's `app.*`, `token`, `runnerGroup` move into the
   driver's option set but keep **their key paths, defaults and help texts**; the generated
   schema and README tables stay identical for the GitHub profile.
3. **Neutral facts.** `ci.Job`/`RunnerJob`/`RefFacts` already carry owner/repo/run id; keep
   them, rename nothing GitHub-visible. GitHub-only fields move behind the driver.
4. **Phases file / image contract.** The runner image contract (`<LabelPrefix>contract`,
   `<LabelPrefix>runtimes`, `job_claim` / `runner_start` lines) is per profile; a non-GitHub
   profile documents its own.
5. **Package moves** in small steps, each gated: `ci` → `adapters/ci/ci`; then metrics (ns as a
   parameter); then config (env prefix); then scaler/app/hostsvc/...; finally
   `adapters/gha` = `cmd/sandbox-adapter-gha` + `drivers/github`. Go module layout: one module
   `adapters/ci`; `adapters/gha` either stays a module that depends on it or is folded in (open
   question 1).

## Acceptance criteria
- [x] Golden tests (added **before** the first move, on `claude/import` state): the full list
      of metric names + help texts + label sets the GitHub binary registers; the config key
      list with defaults, help texts, env names and flags (`-h` output); the generated
      `config.schema.json`; `-print-config` of the examples. All unchanged after the split.
- [x] `sandbox-adapter-gha` behaviour unchanged: existing tests pass without edits to their
      expectations; gate green (≥ 90 % coverage per package, size caps). (Gate green after
      every move; all goldens and `config.schema.json` byte-identical to `f9a372a`.)
- [x] Host isolation: `-instance <name>` gives every host-wide name its own value and shares
      none with the default; with no instance, names are unchanged (`instance` and
      `cmd/.../instance_test.go`).
- [x] A second, test-only profile (`MetricNS: "ci_test"`, `EnvPrefix: "CITEST_"`) runs the scaler
      end to end against a fake driver, and its metrics/env carry only its own prefixes (no
      `gha_scaleset` / `GHA_SCALESET` anywhere in its output). (`cmd/.../profile_test.go`
      `TestCITestProfileEndToEnd`; the driver is opened through the `ci` registry by
      `driver:`; the image contract and the metric `driver` label come from the driver.
      Only the standard `go_`/`process_` collectors are outside the namespace.)
- [x] `adapters/ci` imports nothing GitHub-specific (`deps_test`: no `actions/scaleset`, no
      `drivers/github`). Already enforced for every package except `driver/github` and the
      binary. (`adapters/ci/ci/deps_test.go` over the whole module incl. tests;
      `adapters/gha/configtest/deps_test.go` for what is left in gha.)
- [x] README of `adapters/ci` documents the profile, the driver interface and the image contract.

## Open questions
1. Module layout: `adapters/ci` as a new module with `adapters/gha` depending on it, or one
   module `adapters/ci` with the GitHub binary under `adapters/ci/cmd/sandbox-adapter-gha`
   (moves the `adapters/gha/vX` tag line). Default: new module, `adapters/gha` keeps its path
   and tags.
2. Name defaults (`gha-` prefixes) for non-GitHub profiles: per profile (default) or one neutral
   `ci-` default.
