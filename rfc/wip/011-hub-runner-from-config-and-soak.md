---
id: "011"
title: "Sandboxed runbox jobs from config.yaml, per-profile isolation with a boot precheck, and a soak on the server"
state: WIP
owner: claude
depends: ["010"]
---

# RFC 011 — sandboxed runbox jobs from config.yaml, isolation precedence, soak

## Status
WIP since 2026-12-15 (owner claude). Owner answers 2026-12-15: Q25 "the same config.yaml";
isolation is a per-profile setting (root/default profile included) that defaults to the first
runtime the host can run from a precedence list (sysbox first), checked at boot; Q32
"enforce"; Q20 "proven stable" = bundled, deployed on the server, given runbox YAML work
covering every feature and handling it flawlessly, then the same with GitHub jobs.

## Problem
- `runbox run|worker|server` offer only `-runner local` (no sandbox): the hub runner
  (`run/hubrun`, RFC 004/008/010) has no configuration source, so runbox's own workflows can't
  run sandboxed outside tests.
- `runner.runtime` defaults to `sysbox-runc` with no fallback and no single boot report: a host
  without sysbox fails on the first profile, and nothing says which runtimes the host has.
- Untrusted runs (fork pull requests) rely on the worker's label only (Q32).
- Nothing has run on the server as a deployed bundle (Q20).

## Goal / scope
1. **Isolation precedence and boot precheck** (`adapters/ci`):
   - `runner.runtime` (per profile, root = default profile) takes a runtime name or `auto`
     (the new default). Root-only `runner.runtimePrecedence` (default
     `[sysbox-runc, runc, host]`) orders the candidates, strongest isolation first.
   - At boot every runtime in the precedence list and every runtime a profile names is
     probed once (backend `Preflight`). `auto` resolves to the first available runtime
     that is also in `runner.allowedRuntimes` (default `[sysbox-runc]`, so a host without
     sysbox fails rather than silently weakening isolation). A profile naming a runtime the
     host can't run fails the boot with one error listing every such profile, plus the
     probe report (`runtime: available | why not`).
   - The report is logged at boot and printed by a `-check-runtimes` flag.
   - GitHub defaults stay unchanged on a host with sysbox (Q13): `auto` = `sysbox-runc`.
2. **Hub runner from config.yaml** (Q25): `runbox run|worker|server -runner hub -config
   <config.yaml>` builds the hub from the same file (profiles, runtimes, resources, volumes,
   images) through the adapter's loader and `app.HubProfile`. A job picks a profile by its
   `runs-on` labels, as GitHub jobs do (profile `labels`); no match = the root profile.
   Shipped as a `runbox` binary that links the adapter module (the core module's
   `cmd/runbox` stays free of Docker and SQLite).
3. **Untrusted runs enforced** (Q32): a worker whose runner has no sandbox (`local`) refuses
   untrusted runs; the hub runner runs them under the `untrusted` preset (profile
   requirement raised, never lowered) or fails if no backend has it.
4. **Soak on the server** (Q20): a bundle (binaries, config, unit files) deployed as a
   separate instance that can't clash with live runbox 1.0 (own names, network, state
   dirs, ports, unit prefix); a workflow suite under `testdata/soak/` that uses every
   feature (matrix, needs, outputs, services, volumes, caches, artifacts, credentials
   where possible, options, timeouts, cancel, re-run, environments, triggers, untrusted);
   run it until it passes cleanly; fix every failure found.
5. **GitHub jobs** on the same instance: needs a GitHub App or token for a test scale set
   (Q24); not started until then.

## Design
- Slice 1 touches `adapters/ci/config` (option, validation: `auto` and the precedence list
  name registered runtimes; precedence is root-only) and the adapter command's
  `newBackends` (probe all, resolve `auto` per profile before `HubProfile`, aggregate the
  errors). Resolution is a pure function over the probe results, tested without a daemon.
- Slice 2 adds `cli.RegisterRunner("hub", …)` in a package of the adapter module, plus the
  config flag; the server's in-process workers and `runbox worker` use it the same way.
- Slice 4: `deploy/soak/` (`bundle.sh` builds static `runbox` + `runbox-agent` and packs them
  with `config.yaml`, `rbxsoak.service`, `install.sh`, `uninstall.sh`, `soak.sh` and the suite).
  Instance `rbxsoak`: unit `rbxsoak.service`, API `127.0.0.1:18740`, `/opt/rbxsoak`,
  `/etc/rbxsoak` (tokens, secrets key, hooks, environments), `/var/lib/rbxsoak(-hub)`, network
  `rbxsoak-ci`, containers `rbxsoak-*`; no host firewall rules. `soak.sh [rounds]` drives the
  suite over the API (submit, webhooks, cancel, rerun, approve) and checks states, logs and
  leftovers. The runner reads its own settings (`RUNBOX_INSTANCE`, `RUNBOX_AGENT`) from
  `RunContext.HostEnv` (the process environment; steps never see it).
- Each slice gated, committed and pushed on `claude/job-spec`.

## Soak findings (fixed, 2026-12-15)
- Server workers ignored `RUNBOX_INSTANCE` (they get an empty step env): `RunContext.HostEnv`.
- A missing `-workdir` failed every run (`stat …: no such file`): the worker makes it (0700).
- Runner errors (`create sandbox: …`) never reached the server's run log: the run's end
  event `error` now lists them (`<instance>: <err>`, after the timed-out jobs).
- A run with more parallel jobs than the hub's sandbox quota failed the extra jobs
  (`admission refused`): hubrun waits for room (the refusal's retry-after, 0.1–5 s) until the
  job's context ends.
- Job `timeout-minutes` and cancel left the job running (and its sandbox) on Docker, which
  can't signal an exec'd process: hubrun removes the sandbox when the signal is unsupported;
  an instance stopped before its report ends cancelled (exec turns a timeout into failure).
- Soak config: an aux profile labelled `[linux, big]` took every `runs-on: linux` job, so it
  is `[big]`; `maxRunners: 12` fits a round.
- Live example runs (`deploy/soak/examples.sh`, examples/workflows): a `container: golang`
  job found no `go`: hubrun gave the agent a fixed `PATH`, hiding the image's; it now sends
  none (the engine keeps the image's; the agent falls back to the usual one). The box's
  workspace started empty, so `runbox run -runner hub` couldn't build the directory it ran in:
  hubrun copies `Seed` (the run's `-workdir`) into it first, as `-runner local` uses it.
- 20-round soak: a second hub process with the same owner (a `runbox run` under the soak's
  instance name) reaped the server's sandboxes that were created but not started yet (only
  running held ones were spared), failing their jobs mid-start: `hub.Adopt` now leaves every
  sandbox another live process holds, running or not.
- Not exercised: private-registry `credentials` (no registry on the host; covered by the
  RFC 010 unit and live tests).

## Acceptance criteria
- [x] `auto` resolves to the first available allowed runtime; a host without any fails with
      the probe report; an explicit unavailable runtime fails the boot naming every profile.
- [x] `runbox run -runner hub -config …` runs a workflow in sysbox sandboxes (live, 2026-12-15:
  matrix + outputs + masked secret on the root profile, `container: alpine:3` routed to an aux
  profile by `runs-on`, instance `rbxtest`, no leftovers).
- [x] Untrusted runs: refused by `local`, run under the `untrusted` preset by `hub` (each
  profile has an untrusted twin `<name>_u`: preset required, any backend incl. gvisor/kata, no
  host volumes; hub workers carry `untrusted` by default).
- [x] Soak suite passes on the deployed instance, every feature exercised; failures fixed
  (2026-12-15: `soak.sh 3`, 126 checks, 0 failed, no sandbox left; on `5897cca`
  `soak.sh 20`, 840 checks, 0 failed); the four examples run
  live (`examples.sh`: Go CI with Postgres, matrix release, deploy, nightly on node:22).
- [ ] GitHub jobs on the instance (after Q24).
- [ ] Gate green; caps; ≥ 90 % coverage; docs (README, examples, config schema) updated.

## Open questions
- Q24 (credentials for a GitHub test scale set) blocks goal 5 only.
