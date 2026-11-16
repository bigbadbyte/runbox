---
id: GHA-029
title: Config from a remote source (git first), kept in sync, reloaded in-process
state: TODO
owner: ""
priority: medium
depends: [GHA-028]
created: 2026-11-16
found-in: owner request 2026-11-16 (bootstrap by scp + CLI args; gitops; reloadable config)
---

# GHA-029 — Config from a remote source (git first), kept in sync, reloaded in-process

> **Revision 2, 2026-11-16.** Folds in the owner's answers to revision 1
> (see "Decisions"). Two items still need acceptance: the reload contract
> (§3) and the restart-only key set (§3.3).
>
> `depends: GHA-028` only for ordering (both touch secret handling; GHA-028
> is small and goes first). There is no code dependency.

## Context

Today the config is a local file (`-config`), read once at start. It is
overlaid by env (`GHA_SCALESET_*`) and CLI flags (`--<key>`): defaults <
file < env < flags (`cmd/gha-scaleset/load.go`). Changing it means editing the
file and running `systemctl restart gha-scaleset`.

Facts the design must respect (code survey 2026-11-16):

- **Read once.** With `user:` the root parent reads the config file and the
  App keys and hands them to the dropped child in env (`privdrop.HandoffEnv`).
  The child never reads them from disk again.
- **Root-only work, once, before the drop** (`rootphase.go`):
  - runner network and iptables firewall (`network.allow`, and the ports for
    the registry cache, mirror and DNS forwarder);
  - systemd slices (`limits.*`, `runner.resources.min`);
  - state dirs and the kept capability set;
  - the privilege helper's policy (allowed bind paths, slices).
  After the drop, the child cannot redo any of this.
- **Values are copied at start.** `runAll` starts one goroutine per profile.
  `scaler.New(Options)` copies `MinRunners`, `MaxRunners`, the runner
  `Template` (image, resources, sandbox, timeouts…) into its struct. The
  global `Budget` has a fixed size. There is no per-profile stop or start,
  no SIGHUP handling, and no `ExecReload`.
- **Restarts are already job-safe.** On stop, busy runners keep running and
  the next process adopts them.

## Goal

1. **Bootstrap from a URL.** Copy the binary to a host and start it with only
   CLI args (or env) that say where the config lives and how to authenticate.
   The daemon fetches the config, writes it to `-config`, and runs with it.
2. **Gitops.** A syncer re-fetches every `interval`. A changed, valid config
   takes effect **in the running process, without a restart**. A restart is
   only for the few host-wide keys that physically can't change in-process
   (§3.3), and even those never kill a job.
3. First source type: **git**, fetching one file at a ref, over HTTPS or SSH.
4. Every secret can come from a file **or an env var**.

## 1. Options (CLI / env only)

| Option | Meaning |
|---|---|
| `--config.src.type` | `git` (more later) |
| `--config.src.url` | `https://host/owner/repo(.git)`, or `ssh://git@host/owner/repo`, or `git@host:owner/repo` |
| `--config.src.ref` | branch or tag (default: the remote's default branch) |
| `--config.src.path` | file in the repository, e.g. `hosts/bbb-invoices/gha-scaleset.yaml` |
| `--config.src.identity` | HTTPS: username (GitHub: any, e.g. `x-access-token`); SSH: user (default `git`) |
| `--config.src.secretFile` | HTTPS: token file; SSH: private key file |
| env `GHA_SCALESET_CONFIG_SRC_SECRET` | the same secret inline (token, or PEM key) |
| `--config.src.knownHosts` | SSH: `known_hosts` file; required, no trust-on-first-use |
| `--config.interval` | re-fetch period, default **5m** (0 = fetch at start only) |
| `--config.timeout` | one fetch attempt, default 30s |

- The source options are **refused inside a config file**: the fetched config
  can't redirect where it comes from or with what credentials.
- `secretFile` and the env secret are mutually exclusive.
- Each option has its standard env twin (`GHA_SCALESET_CONFIG_SRC_URL` …), so
  a systemd drop-in can carry everything.
- Secrets never appear in argv.

**Secrets in the fetched config** (App key, GHA-028 `imageAuth`) are never
inline. A fetched file with inline `app.privateKey`, `token`,
`runner.imageAuth.password` or `config.src.*` is refused. Secrets come from:
- **files on the host** (`app.privateKeyFile`, `imageAuth.passwordFile`); or
- **env vars**, already supported for every secret key (`GHA_SCALESET_APP_PRIVATEKEY`,
  `GHA_SCALESET_TOKEN`, `GHA_SCALESET_RUNNER_IMAGEAUTH_PASSWORD`, and the aux
  forms `GHA_SCALESET_AUX_<P>_…`).

Env overlays the fetched file as it overlays a local file today. So a host
can be fully bootstrapped with the binary plus a unit file carrying env
secrets and no secret files at all.

## 2. Fetching one file without go-git

Measured 2026-11-16, static linux/amd64 binaries, `-s -w`:

| Option | Binary growth | New modules |
|---|---|---|
| go-git v5 (clone depth 1 + read file) | +5.2 MiB (gha-scaleset is 13.8 MiB today, so +38%) | 44 |
| `golang.org/x/crypto/ssh` + `knownhosts` | +0.5 MiB | 1 (`x/crypto`, already a Go-team module) |
| HTTPS | 0 (stdlib `net/http`) | 0 |

go-git would bring in a whole git implementation (object store, packfile
resolver, worktree, ssh_config, PGP) to read one file. Instead:

- **Git protocol v2 directly**, with a small client in a new package
  `internal/configsrc/git`. It speaks only what fetching one file needs:
  1. `ls-refs`: resolve the ref to a commit.
  2. `fetch` with `want <commit>`, `deepen 1` and `filter blob:none` (partial
     clone): returns the commit and its trees only, kilobytes.
  3. Walk the trees along `path`.
  4. Second `fetch` of just that blob.
  5. Parse a packfile, which only has to support the object types those
     replies contain: commit, tree, blob, with zlib and `ofs_delta`/`ref_delta`.
- **Transports:**
  - HTTPS: `POST <url>/git-upload-pack` with `Git-Protocol: version=2` and
    basic auth.
  - SSH: `git-upload-pack '<path>'` over `x/crypto/ssh` with key auth and
    `known_hosts` checking.
  Both carry the same pkt-line stream, so the protocol code is shared.
- **Integrity:** the object hash is verified for everything the client
  decodes (SHA-1, or SHA-256 repositories), and the tree walk checks every id.
- **Fallback, documented and not built:** on servers without protocol v2, or
  without `filter` support, the client fails with a clear error. GitHub,
  GitLab, Gitea and Bitbucket all support both.

Why not the provider "raw file" HTTP APIs (GitHub contents API,
`raw.githubusercontent.com`)? They are simpler, but provider-specific and
HTTPS only. The git protocol works for every git host and over SSH.
If wanted, a `type: http` source (plain URL + bearer token) is additive later
behind the same interface.

The source sits behind an interface for extensibility (AGENTS.md rule 1):

```go
type Source interface {
	Fetch(ctx context.Context) (content []byte, version string, err error)
}
```

- The git source returns the file and the commit id as `version`.
- New types are added by registration, not by editing a switch.
- Tests run the client against an in-process git HTTP server, and against a
  real `git upload-pack` where available.

## 3. Reloadable configuration in-process

### 3.1 The config object

A `config.Live` holds the current `config.Resolved`. It is immutable once
published and swapped atomically (`atomic.Pointer`).

- **Hot reads** go through it at the point of use: every decision reads
  `live.Profile(id)` (or the root view) when it needs a value, instead of a
  copy taken at start. A reload is then just a pointer swap, and the next
  decision sees the new value.
- **Per-key access.** The table of options already knows every key. `Live`
  offers typed per-key reads through generated accessors, so the "consult by
  key" shape the owner asked for is checked at compile time.
- **One snapshot per decision.** A scaling step takes one snapshot and uses
  it for the whole step, so it never mixes old and new values (e.g. old
  `maxRunners` with new `minRunners`).
- **Subscriptions.** Components whose state isn't just a value register a
  callback for a reload. The callback gets the old and new snapshot and the
  list of changed keys. Examples: the scale set's labels; listener
  credentials; the global budget size.

Each option gets a **reload class** in the option table, next to `.root()`.
`-h` and the README list it per key. A test enforces that every option has
exactly one class.

### 3.2 Reload classes

| Class | Keys (examples) | Applied how |
|---|---|---|
| `live` | `minRunners`, `maxRunners`, all `runner.timeouts.*`, `runner.image`, `runner.imageAuth`, `runner.resources.max.*`, `runner.sandbox.*` (not `host.*`), `runner.priority`, `runner.registries`, `runner.namePrefix`, `runner.sticky`, `metrics.runLabels`, `metrics.perRun.*`, `logLevel`, root `maxRunners` (global budget), `limits.cpus`/`memoryMB` (slice limits, see below) | Next decision reads the new snapshot. New runners use the new template; **running runners keep theirs** (a runner's image or resources never change under a job). `runner.image` is preflighted (pulled, contract checked) **before** the swap. |
| `profile` | `driver`, `url`, `name`, `labels`, `runnerGroup`, `app.*`, `token`, `runner.runtime`, `volumes.*` (if within the paths the helper allows, §3.3), `runner.dns.*` (if no new firewall port) | Only that profile's listener is re-opened. Its runners are kept (they are adopted by the profile's new instance, as across a restart). Label changes recreate the scale set as today (only when idle). |
| `topology` | add or remove an aux profile | Added: preflight, then start. Removed: stop like `-delete-scaleset` without `-kill-busy-on-exit`. Busy runners finish, and the scale set is deleted once empty. |
| `restart` | §3.3 | Graceful self-restart (busy runners adopted). |

Slice limits (`limits.*`, `runner.resources.min.*`) are systemd properties.
- A dropped child can't set them. With `user:` they go through a new
  privilege-helper op, validated by the helper's own config check.
- Without `user:` they are applied directly (`systemctl set-property`).
- Creating a **new** slice (a new profile with limits) also goes through the
  helper.

### 3.3 Restart-only keys (need acceptance)

What must stay restart-only, because the dropped child can't do it and
extending the helper for it isn't worth it:

- `user`: changes the process identity itself.
- `network.*` and `runner.network`: the runner network and firewall rules;
  running runners sit on that network.
- `registryCache.*`, `dns.*`: separate services own these. The daemon only
  announces to them; changing them means reconfiguring those services.
- `runner.sandbox.host.{dir,userns}`, `host.*`, `runner.allowedRuntimes`:
  read by the root parent's privilege helper policy and host runtime setup.
- Changes that need **new** capabilities or new helper-allowed paths: a
  `volumes.*` host path outside what the helper allows, or the first
  `runner.runtime: host` profile.
- `runner.registryMirror` / `runner.dns.use`, when they need a new firewall
  port.

**Self-restart.** The process logs which keys forced it, then exits with a
dedicated code. systemd restarts it (`Restart=always`), and the new process
adopts the busy runners. With `user:`, the root parent decides it, since it
owns the syncer.

Everything else reloads in-process.

### 3.4 Validation before apply

A candidate goes through the full pipeline: defaults < file < env < flags,
then `Resolve` (all cross-profile checks). Then a **dry preflight** of what
changed: the image pulled and contract checked, App credentials opened for a
changed `app.*`.

- **Invalid:** the running config stays; the daemon logs one ERROR per bad
  version and increments a metric.
- **Valid:** write `-config` atomically (temp file, fsync, rename; 0600,
  root-owned) plus `<config>.src` (url, ref, commit, time). Then apply.
- The effective config in `-config` is always the last good one. A host can
  start and be debugged without the source.

### 3.5 Who does what with `user:`

The **root parent** owns the source: it holds the secret, fetches, validates
the root-only part, writes `-config`, and decides between restart and
reload. For a reload it sends the new content to the child over the existing
socketpair (a new message type next to the helper ops) or a second pipe. The
child does its own `Resolve` and applies.

Without `user:`, the single process does all of it.

### 3.6 Triggers and observability

- Timer (`interval` ± 10% jitter; backoff on errors).
- **SIGHUP**: sync now. Today a forwarded SIGHUP kills the child; that is
  fixed. `ExecReload=/bin/kill -HUP $MAINPID` is added to the unit.
- Local edits: a changed `-config` without a source (mtime/inode poll every
  interval) reloads the same way. So reload also works without gitops.

Metrics:
- `gha_scaleset_config_reloads_total{result=unchanged|applied|restart|invalid|error}`
- `gha_scaleset_config_version_info{source,version}`
- `gha_scaleset_config_last_sync_timestamp_seconds`

Logs: on apply, the per-key diff of the effective config (secrets masked,
via the `-print-config` machinery) and its class.

## 4. Phases

1. **Fetch at start.** §1, §2, §3.4 write path, and the start fallback:
   - source unreachable and `-config` exists: start on it with a WARN;
   - source unreachable and no `-config`: exit with a clear error.
   Useful alone: bootstrap.
2. **Live config + reload.**
   - §3.1 `config.Live`, with reads moved to the point of use;
   - §3.2 classes `live` and `restart`;
   - syncer, SIGHUP, local-file watch, metrics.
   From here gitops works end to end; `profile`/`topology` changes restart.
3. **Per-profile reload.** Classes `profile` and `topology`, and slice limits
   through the helper. After this phase, restarts happen only for §3.3.

Each phase is released separately with the gate and a live check.

## Acceptance criteria

Phase 1:
- [ ] Options of §1; refused in a config file; `secretFile` xor env secret;
      help, schema (the source options are not in the file schema) and docs.
- [ ] Git client (§2), HTTPS and SSH:
  - [ ] resolves branch, tag and default branch;
  - [ ] fetches one file from GitHub (private repository; fine-grained
        read-only token over HTTPS; deploy key over SSH with `known_hosts`);
  - [ ] verifies object hashes;
  - [ ] gives a clear error for a missing path, a missing ref, auth failure,
        a host-key mismatch, and a server without protocol v2 or filter.
  - Unit tests against an in-process server; an integration test against
    `git upload-pack` when git is present.
- [ ] Secret never in argv, logs, errors or `-print-config`; env secret
      works; `user:`: parent fetches, child never sees the source secret.
- [ ] Atomic write, `.src` file; an invalid config is never written; start
      fallback as in §4.1.
- [ ] Live: bootstrap a scratch profile on bbb-invoices from a private
      GitHub repository, with only the binary and env secrets.

Phase 2:
- [ ] `config.Live` with per-key typed accessors; every option has a reload
      class (test).
- [ ] Scaler, timeouts, image/template, budget and metrics read the live
      snapshot. A test changes each `live` key and checks the next decision.
- [ ] Running runners keep their template; new runners get the new one
      (test and live).
- [ ] Syncer, SIGHUP (no longer kills the child), local-file watch,
      metrics, diff log.
- [ ] Invalid candidate: not applied, ERROR once, metric.
- [ ] `restart` class: self-restart, busy runners adopted (live).
- [ ] Live: change `maxRunners`, `runner.image` and a timeout in git while a
      job runs. Applied without a restart (same PID); the job finishes;
      new runners use the new image.

Phase 3:
- [ ] Per-profile listener restart (`profile` class), runners adopted.
- [ ] Add and remove an aux profile at runtime.
- [ ] Slice limits via the helper with `user:`.
- [ ] Live: change labels and `app.*` of one profile; the other profile's
      jobs are unaffected.

All phases: `make gate`, README and examples, including a bootstrap
example (unit file with env secrets).

## Decisions (owner, 2026-11-16)

1. **Reload in-process**, through a config object consulted at the point of
   use. Restarts only where unavoidable (§3.3).
2. **No go-git.** Measured at +5.2 MiB / 44 modules. Instead, a minimal git
   protocol v2 client over HTTPS (stdlib) and SSH (`x/crypto/ssh`, +0.5 MiB).
3. **Both HTTPS and SSH.**
4. **No secrets in the repository.** Secrets come from host files **or env
   vars**.
5. Default interval **5m**.

## Open (owner)

1. Accept the reload contract: **running runners keep their template**; new
   values apply to new runners only.
2. Accept the restart-only set (§3.3).
3. OK to also reload on a **local** `-config` edit (no gitops), at the same
   interval?

## Completion

- Commit/PR:
- Date:
- Notes:
