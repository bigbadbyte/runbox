---
id: GHA-029
title: Config from a remote source (git first), kept in sync, applied without a restart
state: TODO
owner: ""
priority: medium
depends: []
created: 2026-11-16
found-in: owner request 2026-11-16 (bootstrap by scp + CLI args; gitops)
---

# GHA-029 — Config from a remote source (git first), kept in sync, applied without a restart

> **Draft, 2026-11-16: needs owner acceptance.** Open questions at the end.
> Phases are ordered so that each one is useful and shippable alone.

## Context

Today the config is a local file (`-config`), read once at start. It is
overlaid by env (`GHA_SCALESET_*`) and CLI flags (`--<key>`): defaults <
file < env < flags (`cmd/gha-scaleset/load.go`). Changing it means editing the
file on the host and running `systemctl restart gha-scaleset`.

What happens at runtime today (facts the design must respect):

- **Read once.** With `user:` the root parent reads the config file and the
  App keys, then hands them to the dropped child in env
  (`privdrop.HandoffEnv`). The child never reads them from disk again.
- **Root-only work, done once before the drop** (`rootphase.go`):
  - the runner network and iptables firewall: `network.allow`, plus the
    ports for the registry cache, mirror and DNS forwarder;
  - systemd slices: `limits.*`, `runner.resources.min`;
  - state dirs;
  - the kept capability set;
  - the privilege helper's policy (allowed bind paths and slices).
  The child cannot redo any of this.
- **Profiles run for the process lifetime.** `runAll` starts one goroutine
  per profile, and `scaler.New` takes its options once. The global
  `Budget` has no resize. There is no per-profile stop/start, no SIGHUP
  handling and no `ExecReload`.
- **Restarting is cheap and safe.** On stop, idle runners are retired and
  busy ones keep running; the next process adopts them (`Adopt`). A restart
  never kills a job.

## Goal

1. **Bootstrap from a URL.** Copy the binary to a host and start it with
   only CLI args that say where the config lives and how to authenticate.
   The daemon fetches the config, writes it to `-config`, and runs with it.
2. **Stay in sync (gitops).** A background syncer re-fetches every
   `interval`. When the content changes, the daemon validates it and applies
   it without an operator on the host.
3. First source type: **git** (one file at a ref of a repository).

## Scope and phases

### Phase 1: fetch at start (bootstrap)

New CLI-only options:

| Option | Meaning |
|---|---|
| `--config.src.type` | `git` (more later) |
| `--config.src.url` | repository URL, `https://…` or `ssh://…` / `git@…` |
| `--config.src.ref` | branch, tag or commit (default: the remote's default branch) |
| `--config.src.path` | file in the repository, e.g. `hosts/bbb-invoices/gha-scaleset.yaml` |
| `--config.src.identity` | the user (HTTPS username; for GitHub e.g. `x-access-token`) |
| `--config.src.secretFile` | path to the secret: HTTPS token or SSH private key |
| `--config.src.knownHosts` | SSH only: `known_hosts` file (required for ssh; no TOFU) |
| `--config.interval` | re-fetch period (default 5m; 0 = fetch at start only) |
| `--config.timeout` | one fetch attempt (default 30s) |

- These are **CLI/env only, never in the fetched file**, so the remote cannot
  change where the config comes from or with what credentials. A file that
  contains `config.src.*` is refused.
- **Secrets as files** (`secretFile`), like `app.privateKeyFile`, never on
  the command line (visible in `ps`). Env `GHA_SCALESET_CONFIG_SRC_SECRET` as
  the inline alternative. The root parent reads the file and hands it to the
  dropped child like the App key.
- **Start flow:**
  1. Fetch.
  2. Validate the candidate exactly as the daemon would use it: defaults <
     fetched file < env < flags, then `Resolve`. With `-check`, also the
     preflight.
  3. Only if valid, write it atomically to `-config` (temp file in the same
     directory, fsync, rename; mode 0600, root-owned), together with
     `<config>.src` (source URL, ref, commit, fetch time) for the operator.
  4. Continue as today.
- **Fetch fails at start:**
  - If `-config` exists (last good, written by an earlier run): log a WARN and
    start with it. A daemon must survive a git outage.
  - If it does not exist: exit with a clear error, and systemd retries.
- **App keys and other secrets referenced by the fetched config** stay host
  files (`app.privateKeyFile: /etc/gha-scaleset/app.pem`). The repository
  holds no secrets. Bootstrap therefore needs two files on the host: the
  binary and the secrets (App key, the config source's secret).
- `deploy/` gets a unit variant with `ExecStart=… -config
  /etc/gha-scaleset/config.yaml --config.src.type git --config.src.url …`.

**Git implementation:**

| Option | Dependency | Install | Fetch | Auth handling |
|---|---|---|---|---|
| `git` CLI (`os/exec`) | no new Go dependency | needs git on the host (bbb-invoices: 2.43 present) | shallow, single-ref | `GIT_ASKPASS` / `GIT_SSH_COMMAND` per call; never in argv |
| `go-git` | large Go dependency | none | — | — |

Recommended: the git CLI, per DEVELOPMENT.md §2.7, since it is the standard
tool and needs no new Go dependency.

- The working copy is a cache at `$STATE_DIRECTORY/config-src/`
  (`git fetch --depth 1 origin <ref>`, then `git show FETCH_HEAD:<path>`).
- The source is behind an interface (`configsrc.Source`:
  `Fetch(ctx) (content []byte, version string, err)`), so `http` (plain
  URL + bearer token), `s3` and others are additive.

### Phase 2: periodic sync, apply by restart

- A **syncer** goroutine fetches every `interval` (± 10% jitter; backoff on
  errors; `timeout` per attempt).
- **Unchanged content** (the same commit, or the same bytes with a different
  commit): nothing happens.
- **Changed content:**
  1. Validate as at start.
  2. Invalid: keep running on the current config and log an ERROR with the
     reason, once per bad version. Metric
     `gha_scaleset_config_sync_total{result="invalid"}`.
  3. Valid: write it to `-config` atomically, then **apply by a graceful
     self-restart**: the daemon exits with a dedicated code, systemd starts
     it again (`Restart=always`), and the next process adopts the busy
     runners. Jobs keep running; scale sets stay registered.
- This is correct for **every** key, including root-only ones (firewall,
  slices, helper policy, `user:`), because the new process redoes the root
  phase.
- The cost is a few seconds without the listener: GitHub queues jobs, and the
  new process picks them up.
- With `user:`, the root parent runs the syncer: it holds the secret, owns
  `-config` and re-execs. The dropped child does no fetching.

**Metrics:**
- `gha_scaleset_config_sync_total{result=unchanged|applied|invalid|error}`
- `gha_scaleset_config_version_info{source,version}`
- `gha_scaleset_config_last_sync_timestamp_seconds`

**Logs:** a diff of the effective config by key, secrets masked, using the
`-print-config` machinery.

### Phase 3: hot reload of per-profile keys (no restart)

Not every change needs a new process. Classify each option with a new
`reload` attribute in the option table, next to `.root()`:

| Class | Examples | Apply |
|---|---|---|
| `hot` | `maxRunners`, `minRunners`, timeouts, `runner.image`, `runner.resources.max.*`, `labels` (recreates the scale set, as today on restart) | scaler setters / restart of that profile only |
| `profile` | `driver`, `url`, `app.*`, `runner.runtime`, `volumes.*` | stop that profile (as on shutdown: busy runners kept), start it with the new config, adopt |
| `restart` | everything root-only and anything that changes the root phase: `user`, `network.*`, `limits.*`, `resources.min.*`, `registryCache.*`, `dns.*`, `host.*`, `runner.registryMirror`, `runner.dns.use`, helper policy inputs | the phase 2 self-restart |

- A change set takes the strongest class among its keys.
- Added aux profiles start; removed ones stop (busy runners finish, as on
  `-delete-scaleset` without `-kill-busy-on-exit`).
- This needs, per profile, a handle to stop and start it, plus a resizable
  `Budget` or `GlobalMax`. Today neither exists.

Phase 3 is an optimization of phase 2. Without it, every change restarts
the daemon, which is already safe and job-preserving. It is worth doing only
if restarts turn out to be noticeable, for example many listener reconnects or
very frequent config pushes.

## Design notes

- **Trust boundary.** Whoever can push to the config repository controls
  the runners: images, runtimes (within the root's `allowedRuntimes`), and
  volumes. That is the same power as root on the host today. Recommend
  branch protection or signed commits on the config repository; optionally
  `--config.src.requireSignedBy` (later).
- **No secrets in git.** The fetched config may only reference secret
  files. Inline `app.privateKey` and `token` in a fetched file are refused,
  so a config repository can't accidentally carry them.
- **Effective config is still local.** `-config` always holds the last good
  version, so the host can run, and be debugged, without the source.
- **SIGHUP** (phase 2) triggers an immediate sync instead of killing the
  child. Today a forwarded SIGHUP terminates it. `ExecReload=` gets added to
  the unit.
- **CLI flags and env still win** over the fetched file: one host can
  override, e.g. `--maxRunners`.

## Acceptance criteria

Phase 1:
- [ ] `--config.src.*`, `--config.interval`, `--config.timeout` (CLI/env
      only); help and docs updated; refused inside a config file.
- [ ] Git source: HTTPS with a token, and SSH with a key plus
      `known_hosts`. The secret is never in argv, logs or errors (test with
      a fake `git` on PATH that records its argv/env).
- [ ] Atomic write of `-config` (0600) plus `.src`. An invalid fetched
      config is never written.
- [ ] Start with an unreachable source: last good `-config` is used with a
      WARN; with no `-config`, a clear exit.
- [ ] `user:`: the root parent fetches; the child gets the content via the
      handoff (test).
- [ ] Live: on a scratch host dir, start from a private GitHub repository
      with only the binary, the App key and a fine-grained read-only token;
      runners start.

Phase 2:
- [ ] Syncer with interval, jitter, timeout and backoff; metrics; SIGHUP =
      sync now.
- [ ] Changed valid config: written, self-restart, busy runners adopted
      (live: change `maxRunners` and labels in git while a job runs; the job
      finishes; the new config is in effect).
- [ ] Changed invalid config: not applied, ERROR once, metric; the daemon
      keeps running.

Phase 3: separate acceptance in a follow-up ticket, if wanted after phase 2.

All phases: `make gate` passes; README and examples (bootstrap example and
unit file) updated.

## Open questions (owner)

1. **Apply strategy:** phase 2 (self-restart, every key, small and safe)
   first, phase 3 (true hot reload) later only if needed? Recommended: yes.
2. **Git client:** git CLI (no new dependency; host needs git) or go-git
   (self-contained binary, large dependency)? Recommended: git CLI.
3. **SSH and/or HTTPS** for the first version? Recommended: both. HTTPS
   (token) is simplest for GitHub; SSH (deploy key) is the gitops default.
4. **Secrets:** OK that the repository may only reference secret files (App
   key, imageAuth token) and never carry them? Recommended: yes. Secrets
   from a vault could be a later source type.
5. **Who may change the source:** confirm `config.src.*` is CLI/env only,
   never settable from the fetched file.
6. **Default interval:** 5m?

## Completion

- Commit/PR:
- Date:
- Notes:
