---
id: "012"
title: "CI/CD for every artifact, branch pre-releases, one-command install, upgrade from runbox 1.0"
state: WIP
owner: claude
depends: ["011"]
---

# RFC 012 — CI/CD, branch pre-releases, one-command install, 1.0 upgrade

## Status
WIP since 2026-12-16 (owner claude). Owner, 2026-12-16: "'damn easy' — make it happen. All 4";
publish from this branch as `0.0.1-<branch>-<…>`; the pipeline lives on this branch until the
switch, then on `main` (with the tag scheme changed there); build on our own runners
(dogfooding).

## Problem
`main` (runbox 1.0) has PR checks and a release workflow (runner image, binaries, deploy
tarball, immutable versions). This branch has none: the gate runs by hand, nothing is
published, installing takes several manual steps, and there is no way from a 1.0 host to this
branch's build and back. Pieces 1.0 ships are missing here: the runner image sources
(`image/`, `cmd/docker-credential-gha`), the DNS forwarder and the registry cache
(`runbox dns`, `runbox registry-cache` in 1.0).

## Goal / scope
1. **Release pipeline** (`.github/workflows/release.yaml`): every push to a `claude/*` branch
   that changes shipped files builds and publishes a pre-release
   `0.0.1-<branch>-<UTC yyyymmddhhmmss>-<sha7>` (branch with `/` → `-`, e.g.
   `0.0.1-claude-job-spec-20261216101500-6425f71`):
   - runner image `ghcr.io/bigbadbyte/runbox/gha-runner:<version>` (linux/amd64 + arm64;
     never `:latest` from a branch);
   - static binaries `runbox` (CLI + server: hub runner, SQLite), `runbox-agent`,
     `sandbox-adapter-gha` for linux/amd64 and linux/arm64, each with `-version`; the
     adapter's default `runner.image` is the image of the same version;
   - `runbox-<version>-linux-<arch>.tar.gz`: binaries + install script + units + examples +
     schema + README; each binary also on its own, `<binary>-<version>-linux-<arch>`
     (the same files); `SHA256SUMS`;
   - git tag `v<version>` and a GitHub **pre-release** (never "latest"). Versions are
     immutable: an existing tag, image or release fails the run before publishing anything.
2. **One-command install** (`deploy/install.sh`, also served as a release asset):
   `curl -fsSL <release>/install.sh | sudo sh -s -- --github-url URL --token-file F` (or
   `--app-id/--installation-id/--key-file`) downloads the right tarball, checks SHA256SUMS,
   checks the host (docker, sysbox), installs binaries, units, users, a working config, the
   runner network and firewall, DNS forwarder (and registry cache when asked), starts it and
   waits until the scale set listens. Re-running upgrades in place. `--server` also starts the
   runbox server (YAML jobs, RFC 011) on loopback with a generated admin token. `uninstall.sh`
   removes everything it made.
3. **PR checks** (`.github/workflows/pr.yaml`): on pull requests and pushes to `claude/*`:
   the gate (all modules), line cap, schema up to date, shellcheck, cross-builds, the image
   build (no push), and an install smoke test of the built tarball in a throwaway container
   (`--dry-run` plus `-check` with fake credentials).
4. **Upgrade from runbox 1.0 and rollback** (`deploy/upgrade-from-1.0.sh`): dry run by
   default; `--apply` swaps a 1.0 host to this build keeping its config, scale sets, network,
   firewall, volumes, DNS/cache state and metrics names; `--rollback` restores 1.0 from the
   backup it took. Refuses while runners are busy unless `--force`.

Out: switching the production host (RFC 001, owner's call); moving the pipeline to `main`
(after the switch); macOS binaries (the adapter is Linux-only; 1.0 shipped darwin/arm64 of
its single binary — Q46).

## Design
- **Runners:** `runs-on: ${{ vars.RUNS_ON || 'bbb-ci' }}` — the org's own pool (runbox 1.0
  today, this build after the switch). Fork PRs never reach it (`pull_request` from forks:
  `ubuntu-latest`, no secrets, no publish), as on `main`.
- **Toolchain:** `.github/actions/go-env` ported from `main`; the Go version is the highest
  `go` line of the modules (1.27.3); shared cache `/cache` when the runner has it.
- **Version** (`scripts/version.sh`): `VERSION` file holds the base (`0.0.1`); on a branch the
  pre-release suffix is added as above; on `main` (after the switch) plain `VERSION`, release
  only when it changed (1.0's rule). One script, used by the Makefile-free build
  (`scripts/build.sh`), the workflows and the install smoke test.
- **Build** (`scripts/build.sh <version> <out>`): the three binaries per platform,
  `CGO_ENABLED=0 -trimpath -s -w`, `-X github.com/bigbadbyte/runbox/buildinfo.Version` (one
  package all binaries read), and the adapter's
  `-X github.com/bigbadbyte/runbox/adapters/ci/config.DefaultRunnerImage=<image>:<version>`
  (`scripts/build-adapter.sh` names a package that doesn't exist, so the default was never
  set; replaced). Then the tarball and `SHA256SUMS`. A test checks the ldflags package paths
  exist.
- **Runner image:** `image/` and `cmd/docker-credential-gha` (stdlib only) ported from
  `main` unchanged in behaviour (same contract labels under both prefixes, same entrypoint
  and symlinks), so 1.0 and this build can use each other's image.
- **DNS forwarder and registry cache:** ported from `main` (`internal/dnsfwd`,
  `internal/regcache`, their CLI) as subcommands `sandbox-adapter-gha dns` and
  `sandbox-adapter-gha registry-cache`, with 1.0's units, users and sockets. Needed both for a
  fresh install (runners default to the forwarder) and so the 1.0 upgrade degrades nothing
  (Q13). Largest slice; behaviour checked against 1.0's tests, ported with them.
- **Names on upgrade:** a 1.0 host keeps its names (chains `RUNBOX`/`RUNBOX-IN`, managed
  label `io.github.bigbadbyte.runbox.managed`, runner prefix `rbx-`, metrics `runbox_*`,
  sockets, users). The adapter gets an instance name set for them (`instance.Runbox1`,
  chosen by `-instance runbox1` / the upgrade script's drop-in), so nothing on the host is
  renamed and dashboards keep working. Fresh installs use the same set (one name scheme going
  forward: runbox's) — Q45.
- **Install script:** POSIX sh, idempotent, no interactive prompts; every choice has a
  default; flags only for credentials and the scale set's URL/labels. Prints what it will do
  with `--dry-run`. Writes `/etc/runbox/config.yaml` only when absent.
- **Tests:** shell scripts are shellcheck-clean and exercised in throwaway containers
  (`scripts/test-install.sh`: fresh install with `--dry-run`, then full install inside a
  sysbox container with a fake GitHub (driver test server) — no host changes); Go code keeps
  the ≥ 90 % floor and caps.

## Slices
1. Version + build scripts, `-version` on every binary, ldflags test; tarball layout.
2. PR workflow (gate, lint, cross, schema) on `bbb-ci`; go-env action.
3. Runner image + credential helper port; image job in PR (no push).
4. Release workflow: pre-release versions, immutability checks, image push, assets.
5. DNS forwarder + registry cache port (subcommands, units, users).
6. Instance name set `runbox1`; install script (fresh) + uninstall; install smoke test in CI.
7. Upgrade-from-1.0 script with dry run, backup, rollback; tested on a throwaway 1.0 install
   in a sysbox container; then on the soak host beside the live install (not on it).

## Progress
- Slice 1 (2026-12-16): `VERSION`, `scripts/version.sh`, `scripts/build.sh` (tarballs per
  arch, schema, `SHA256SUMS` in `dist/`), package `buildinfo`; `runbox version|-version`,
  `runbox-agent version|-version`, adapter `-version`; `TestBuildLdflags` checks the `-X`
  targets; `scripts/build-adapter.sh` removed; LICENSE/NOTICE from `main`.
- Slices 2–4 (2026-12-16): `.github/workflows/pr.yaml` (`checks`: lint = version, line cap,
  shellcheck, actionlint; gate per module with one retry; build + `-version` check; image
  build for both platforms, no push), go-env action from `main`, `.github/actionlint.yaml`.
  All shell scripts shellcheck-clean (`-S warning`). `image/`, `.dockerignore`,
  `cmd/docker-credential-gha` ported (two tests split for the cc cap; 94 %); the image builds
  locally with the same labels and links as 1.0's. `.github/workflows/release.yaml`: on push
  to `claude/**`, calls the checks, refuses existing tag/image/release, builds, pushes the
  image (own `:buildcache-next`), tags, creates the pre-release and uploads `dist/*`.
- First release run (2026-12-16, aa50bf9): checks and image push passed; the tag push was
  refused (the workflow token may not push a ref whose workflow files differ from `main`'s), so
  the release now creates the tag through the API (`target_commitish`).
- Slice 5 (2026-12-16, 38dcc99): `adapters/ci/{dnsfwd,regcache,rebind,services}` ported;
  subcommands `dns`, `registry-cache` (`gateway`), `registry-cache-storage`, `*-config -key`;
  they load with `config.ResolveLocal` (no secrets, no CI credentials).
- Slice 6 (2026-12-16): instance `runbox1` (1.0's names, metrics `runbox_*`, runners `rbx-`;
  4a86445); units `runbox{,-dns,-registry-cache,-registry-cache-storage,-server}.service`
  (`scripts/check-units.sh` in lint); `deploy/install/install.sh` (POSIX sh, `--dry-run`,
  `@VERSION@` stamped by build.sh) and `uninstall.sh`. Both refuse a host whose
  `runbox.service` is 1.0's. `scripts/test-install.sh dry` runs in CI; `full` (install,
  `-setup-network`, DNS unit up, re-install keeps config, uninstall leaves nothing, 1.0 guard)
  passes in a throwaway sysbox container but can't run on the runners (no nested sysbox).
  Not yet covered: a listening scale set and a YAML job through `--server` in the full test
  (needs a fake GitHub reachable from the container). The old adapter install script is now
  `adapters/gha/deploy/install-switch.sh` (SWITCH.md).
- Slice 7 (2026-12-16): `metrics.legacyNames` ported (bcd218d; Q48: on by default under
  runbox1); under runbox1 env `RUNBOX_<KEY>` is read too and wins over `GHA_SCALESET_<KEY>`
  (as in 1.0). `deploy/install/upgrade-from-1.0.sh` (dry run, `--apply`, `--rollback`,
  drain with timeout/`--force`, validation with the new binary first, backup, automatic
  rollback when it doesn't listen, refresh on an upgraded host); install.sh/uninstall.sh refuse
  an upgraded host. `scripts/test-upgrade.sh` passes in a throwaway sysbox container with 1.0's
  units and binary (not on runners: no nested sysbox). The live 1.0 config loads under runbox1
  without warnings (read-only `-print-config`). Not yet: a GitHub job before/after (needs a
  fake or real GitHub in the container), the soak-host trial. `scripts/check-units.sh` also
  stubs `/usr/local/bin/runbox` (CI failed on runbox-server.service: no runbox on runners);
  install.sh's dry run prints the full `-setup-network` command (CI's dry-run check). Q47:
  `.github/workflows/cleanup.yaml` (manual; dry run by default).
- First full release (2026-12-16, run 49825563127, bc7152a): pre-release
  `v0.0.1-claude-job-spec-20261216145431-bc7152a` (tag on bc7152a; assets install.sh, schema,
  linux-amd64/arm64 tarballs, SHA256SUMS — all verify), image `gha-runner:<version>` for
  linux/amd64 + linux/arm64. The release's refuse step, run against it, fails on tag, image
  and release (the PAT can't re-run a workflow: 403). The image's apt update now retries a
  syncing mirror (run 49821638698 failed on one).

## Acceptance criteria
- [x] A push to `claude/job-spec` publishes `0.0.1-claude-job-spec-<ts>-<sha>`: image (2
      arches), binaries (2 arches), tarball, `install.sh`, `SHA256SUMS`, tag, pre-release; a
      second run for the same commit/version publishes nothing and fails clearly.
- [ ] PRs and branch pushes run the gate, lint, schema, cross-build, image build and the
      install smoke test on our runners; red on any failure.
- [ ] On a clean Docker+sysbox host (throwaway sysbox container), the one-line install with a
      token gives a listening scale set; with `--server`, a YAML job runs; `uninstall.sh`
      leaves nothing behind.
- [ ] `upgrade-from-1.0.sh --apply` on a throwaway 1.0 install keeps config, network,
      firewall, volumes, DNS/cache and metric names, and runs a GitHub job; `--rollback`
      restores 1.0 and it runs a job again.
- [ ] Gate green; caps; ≥ 90 % coverage; README, PROJECT, adapter README and SWITCH.md updated.

## Open questions
- Q45 (non-blocking): one name scheme — runbox 1.0's — for fresh installs too (default), or
  keep gha-scaleset's names for fresh installs?
- Q46 (non-blocking): darwin/arm64 binaries (1.0 shipped them; the adapter can't run there,
  the CLI can) — default: linux only, CLI for darwin later if wanted.
- Q47 (non-blocking): branch pre-releases accumulate tags/images; default: keep them, and a
  manual cleanup workflow deletes pre-releases older than 30 days.
