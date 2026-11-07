# gha-scaleset

GitHub Actions **runner scale sets** backed by plain Docker + **Sysbox**. No Kubernetes.

- A small Go daemon (`gha-scaleset`) uses GitHub's
  [`actions/scaleset`](https://github.com/actions/scaleset) client (v0.5.0) to register
  scale sets, long-poll for jobs and start runners on demand. One daemon can serve
  several GitHub orgs/repos/clients ("profiles"), within server-wide limits.
- **One container per job.** Each runner gets a just-in-time (single-use) registration,
  runs exactly one job, exits, and its container is deleted.
- Each runner container runs under `sysbox-runc` with **its own `dockerd`**: no
  `--privileged`, no host `docker.sock`, root inside maps to an unprivileged host uid.
  `docker build`, `buildx`, `compose`, service containers all work inside the job.
- Runners sit on their own bridge (`gha-ci`) with a firewall: internet + DNS only;
  the host, other Docker networks (medo, twenty, ...), Tailscale and private ranges are blocked.

```
GitHub ──long-poll──> gha-scaleset (systemd, host)
                         │  JIT config per job
                         ▼
     docker run --runtime=sysbox-runc --cpus 4 --memory 10g --network gha-ci
       └─ bbb-gha-runner: tini → entrypoint → private dockerd → run.sh (1 job) → exit
```

## Layout

| Path | What |
|---|---|
| `cmd/gha-scaleset` | daemon: CLI, one goroutine per profile running its CI pool with independent backoff |
| `internal/ci` | CI-driver contract: `Driver`, `Pool`, neutral `Event`/`Job`/`Registration`, registry |
| `internal/driver/github` | GitHub Actions driver: scale sets, JIT registrations, message sessions, label sync |
| `cmd/labelprobe`, `cmd/volprobe` | diagnostics: GitHub label handling; live volume checks (modes, per-job attach, unsafe socket) on a host |
| `internal/metrics` | Prometheus `/metrics`, `/healthz`, `/readyz` |
| `internal/config` | option table (single source for defaults, flags, env, schema, help), profiles, validation |
| `internal/scaler` | CI-agnostic scaling: accept jobs, keep `min(max, min+assigned)` runners, global budget, timeouts, per-job volumes |
| `internal/runtime` | Docker API (owner-labelled containers), repo-volume slots + ID-mapped mounts (+ fakes for tests) |
| `config.schema.json` | JSON Schema of the config file (generated; CI fails if stale) |
| `examples/` | config examples, each validated by the tests |
| `image/` | runner image: official `actions-runner` + private dockerd entrypoint + job-started hook |
| `deploy/` | `install.sh`, systemd units, `setup-network.sh` (legacy: the daemon sets up network + firewall itself since 0.5.0), optional registry mirror |

## Behaviour

- **Scaling:** target = `min(maxRunners, minRunners + TotalAssignedJobs)`. Scale-down is
  natural (runners exit after their job); runners that never get a job are recycled after
  `idleTimeout` and deregistered from GitHub. `maxLifetime` hard-kills runaway runners.
- **Daemon restart / upgrade:** idle runners are removed, **busy runners keep running** and
  are re-adopted on start (their job is not killed). `-kill-busy-on-exit` changes that.
- **GitHub session drops** (network, GitHub outage, rate limit): only the session is
  reconnected, with backoff. Runners, their capacity slots and housekeeping stay as they
  are; busy jobs keep running and keep exactly one slot. While the session is down no new
  runners are started (they couldn't be registered); timeouts and cleanup continue.
- **Docker restart:** the host has `live-restore: true`, so runner containers survive a
  dockerd restart too.
- **Failed container removal** (e.g. dockerd briefly unavailable): the runner stays
  tracked as *pending removal* and keeps its capacity slot and volume mounts, so no
  replacement can push the host above `maxRunners`. Removal is retried every 10s,
  doubling up to 5 min; capacity, volume slots and the GitHub registration are released
  only after Docker confirms the container is gone. Pending removals survive a daemon
  restart (found again by label).
- **Crash safety:** leftovers are found by label `io.bbb.gha-scaleset.owner=<profile>/<scale set>`;
  exited ones are removed on start, as are stale repo-volume slots. Removal re-checks the
  label first, so a bad ID can never remove an unrelated container. If a container fails
  to start, its JIT registration is removed so no "offline" runner lingers in GitHub.
- The scale set is **reused** across restarts (queued jobs are kept). GitHub ignores label
  edits on existing scale sets, so when the configured labels change the daemon recreates
  the scale set (only while it has no runners) and reads the stored labels back.
  `gha-scaleset -profile <p> -delete-scaleset` removes one from GitHub.

## Configuration

One YAML file (`-config`), and/or flags, and/or environment variables. Every key
has all three forms: `runner.memoryMB` is `--runner.memoryMB 8192` and
`GHA_SCALESET_RUNNER_MEMORYMB=8192`. Precedence: defaults < file < env < flags.

- Schema: [`config.schema.json`](config.schema.json) (also `gha-scaleset -print-schema`).
  Editors pick it up via the `# yaml-language-server: $schema=...` line in the examples.
- Effective config per profile: `gha-scaleset -config x.yaml -print-config`.
- Everything, including the profile rules below: `gha-scaleset -h`.
- [`examples/`](examples): minimal, opt-in label, big warm runners, volumes + mirror,
  restricted runner group, repo-level PAT, flags/env only, multi-client,
  clients-only template, extra volumes (incl. the host Docker socket), macOS, and
  `99-advanced.yaml` with every option plus a fully specified and a minimal client.

Default labels are `[self-hosted, linux, x64]` plus the scale set name, so classic
`runs-on: self-hosted` jobs land here.

## Profiles: one server, several GitHub orgs/repos/clients

The root of the config is the `default` profile (active only when it has a `url`).
`aux.<name>` adds a profile: its own scale set, listener and GitHub credentials,
overriding the root for that profile only (`--aux.gloss.app.installationID 2`,
`GHA_SCALESET_AUX_GLOSS_APP_INSTALLATIONID=2`). Each profile runs and retries
independently: one client's revoked App does not affect the others.

Root values are limits, not just defaults:

| Rule | Options |
|---|---|
| **Global**: root only | `logLevel`, `logFormat`, `metrics.listen`, `runner.runtime`, `runner.network` |
| **Ceiling**: a profile may only lower it | `maxRunners`, `runner.cpus`, `runner.memoryMB`, `runner.pidsLimit`, `runner.maxLifetime`, `runner.idleTimeout` |
| **Floor**: a profile may only raise it | `minRunners` |
| **Free**: inherited, freely overridable | `url`, `name`, `labels`, `runnerGroup`, `app.*`, `token`, `runner.image`, `runner.registryMirror`, `runner.namePrefix`, `volumes.*` (shared, repo, workflow) |

- Root `maxRunners` is also the server-wide total: all profiles together never run
  more (extra jobs wait queued in GitHub). The sum of profiles' `minRunners` must fit in it.
- Checked at startup: no two profiles register the same scale set; no shared
  `volumes.shared.hostPath` across different GitHub owners; runner name prefixes
  don't overlap (`runner.namePrefix` is never inherited, default `gha-<profile>-`).
- Every runner container carries `io.bbb.gha-scaleset.owner=<profile>/<scale set>`;
  a profile only ever lists, adopts or removes its own containers.

## Volumes

`volumes` is a map of named host mounts. Every volume has the same fields:

| Field | Meaning |
|---|---|
| `hostPath` | host path; empty disables the volume |
| `mountPath` | path inside the runner |
| `mode` | `r`/`w`/`x` letters or one octal digit: `rwx`/`7`, `rx`/`5`, `r`/`4`. No `w` = read-only, no `x` = noexec. Read is required. |
| `unsafe` | extra volumes only: required for host paths that break isolation |

**Predefined, managed volumes** (directories owned by uid/gid 1001, the in-container
`runner` user; Sysbox ID-maps them; default mode `rwx`; always `nosuid,nodev`):

| | `shared` | `repo` | `workflow` |
|---|---|---|---|
| Host | `hostPath` | `hostPath/<owner>/<repo>/` | `hostPath/<owner>/<repo>/<workflow>/` |
| In runner | `/mnt/shared`, `$RUNNER_SHARED_DIR` | `/mnt/repo`, `$RUNNER_REPO_DIR` | `/mnt/workflow`, `$RUNNER_WORKFLOW_DIR` |
| Visible to | every job of the profile, all repos | jobs of that repository | jobs of that workflow file in that repository (all runs, branches, matrix legs) |
| Mounted | at container start | when the job starts | when the job starts |

**Extra volumes**: any other name. The host path (directory, file, socket or
device) is bind-mounted as-is at container start, default mode `rx`. They are not
managed: no per-repo split, no ownership changes, so files keep their host
uid/gid. Host paths that give runners access to the host (docker/containerd
sockets, `/`, `/proc`, `/sys`, `/dev`, `/etc`, `/root`, `/home`,
`/var/lib/docker`, ...) are refused unless the volume sets `unsafe: true`; the
daemon logs a warning for each unsafe volume at startup. Mounting the host Docker
socket in particular gives every job root on the server and bypasses Sysbox; see
[`examples/10-extra-volumes.yaml`](examples/10-extra-volumes.yaml).

How `mode` is enforced: `ro` via the bind mount; `noexec` (and `nosuid,nodev` for
managed volumes) via a host-side staging mount under `/run/gha-scaleset/stage`
that the container then binds. Inside the Sysbox container these flags are
locked: root in the job can neither remount them nor re-bind the path without
them (verified with `cmd/volprobe`). For `repo`/`workflow` the flags are set on
the ID-mapped mount when it is attached.

Profiles inherit every volume from the root and can override single fields
(`aux.gloss.volumes.repo.mode: rx` keeps the inherited `hostPath`), disable one
(`hostPath: ""`) or add their own. CLI: `--volumes.<name>.<field>`,
`--aux.<p>.volumes.<name>.<field>`; env: `GHA_SCALESET_VOLUMES_<NAME>_<FIELD>`,
`GHA_SCALESET_AUX_<P>_VOLUMES_<NAME>_<FIELD>` (`_` in a name stands for `-`).

Notes on `workflow`: `<workflow>` is the workflow file name without
`.yml`/`.yaml`, from the job's `jobWorkflowRef`. The key always uses the job's
**own** repository, so a reusable workflow called from several repos gets one
directory per calling repo. It is for separation of concerns and avoiding
collisions between workflows of one repo, not a security boundary.

How per-job volumes (repo, workflow) are attached: the job is only known once
GitHub assigns it, after the runner container is up. Each runner starts with an
empty slot per volume (`hostPath/.slots/<runner>`, bound with `rslave`
propagation); on `JobStarted` the daemon mounts the job's directory onto it,
ID-mapped into the container's user namespace. The image's
`ACTIONS_RUNNER_HOOK_JOB_STARTED` hook waits (up to 60 s) for all of them before
the first step and **fails the job** rather than letting it run without them.
Slots are removed with the runner; the data stays. Owner/repo/workflow names are
validated, so a job can't name a path outside `hostPath`.

Things to know:

1. **Concurrent jobs share them.** Two jobs of the same workflow (matrix legs,
   overlapping runs), the same repo, or of any repo (shared, extra volumes) can
   write the same file at once. Use per-key subdirectories and atomic writes
   (`write tmp && mv`) or `flock`.
2. **They are the only state that crosses jobs**, so a writable volume lets a job
   poison what later jobs read. The repo and workflow volumes limit that to one
   repository; `shared` and writable extra volumes do not. Prefer `mode: r`/`rx`
   where jobs only need to read, and runner groups to keep untrusted repos away.
3. **Root in a job writes them as the owner.** Keep managed volumes on dedicated
   directories; the config refuses system paths for them and requires them not to
   nest in each other.
4. **Not for Docker images.** Each runner's `dockerd` keeps images in its own
   container storage, deleted with the runner. Use the registry mirror
   (`deploy/registry-mirror`) and BuildKit caches, e.g.
   `--cache-to type=local,dest=$RUNNER_REPO_DIR/bk,mode=max`.
5. **No size limit or eviction.** Add a timer such as
   `find /srv/gha -xdev -path '*/.slots' -prune -o -type f -atime +14 -print -delete`,
   or put them on their own filesystem.
6. **Not an artifact store.** Use `actions/upload-artifact` / `download-artifact`
   to pass data between jobs of one run.

## Metrics

`/metrics` has segments, selectable with `?segments=` (default: all):
`core` (runners, jobs), `go` (Go runtime, process), `registry_cache`
(fetched over its control socket on each scrape;
`gha_scaleset_registry_cache_up 0` when it doesn't answer), `runners`
(per-runner resources, below). Prometheus: `params: {segments: [core,registry_cache]}` in the
scrape config.

**Per-runner resources** (segment `runners`, Linux/cgroup v2), labelled
`profile, scale_set, runner, repo, workflow, job`:

| Series | Meaning |
|---|---|
| `gha_scaleset_runner_cpu_seconds_total{mode="user\|system"}`, `..._cpu_throttled_seconds_total`, `..._cpu_limit_cores` | CPU from the runner's cgroup |
| `gha_scaleset_runner_pressure_seconds_total{resource="cpu\|memory\|io",kind="some\|full"}` | time stalled waiting for a resource (the per-container stand-in for idle/iowait, which only exist host-wide) |
| `gha_scaleset_runner_memory_bytes{type="anon\|file\|kernel\|sock\|shmem"}`, `..._memory_peak_bytes`, `..._memory_limit_bytes`, `..._oom_kills_total` | memory (`anon` is the RSS-like part; per-process RSS/VSZ are not tracked) |
| `gha_scaleset_runner_io_bytes_total{device,op}`, `..._io_ops_total{device,op}` | block I/O |
| `gha_scaleset_runner_network_{bytes,packets,errors}_total{direction="rx\|tx"}` | network (all interfaces but lo) |
| `gha_scaleset_runner_disk_used_bytes{mount="/\|/var/lib/docker"}` | writable layer and the runner's own Docker data, every 60 s |
| `gha_scaleset_runner_job_info{run_id}` | 1 for the running job |

Runner series disappear with the runner. For history, every finished job
adds to `gha_scaleset_job_{cpu_seconds,memory_peak_bytes,io_bytes,network_bytes,disk_used_bytes}`
histograms (labels `profile, scale_set, repo, workflow, job`), e.g. the p95
peak memory of a workflow:
`histogram_quantile(0.95, sum by (le) (rate(gha_scaleset_job_memory_peak_bytes_bucket{workflow="ci.yml"}[7d])))`.

`metrics.listen` (root only, e.g. `127.0.0.1:9464`; empty disables) serves:

- `/metrics`: Prometheus text format
- `/healthz`: process alive
- `/readyz`: 200 once every profile passed preflight

Per-profile series carry `profile` and `scale_set` labels:

| Metric | Type | |
|---|---|---|
| `gha_scaleset_build_info{version}` | gauge | always 1 |
| `gha_scaleset_global_max_runners`, `gha_scaleset_global_runners` | gauge | server-wide cap (root `maxRunners`) and usage |
| `gha_scaleset_min_runners`, `gha_scaleset_max_runners` | gauge | configured bounds |
| `gha_scaleset_desired_runners` | gauge | `min(max, min + assigned jobs)` |
| `gha_scaleset_runners{state="idle\|busy"}` | gauge | runner containers |
| `gha_scaleset_listener_up` | gauge | 1 while the GitHub session is active |
| `gha_scaleset_runners_started_total`, `gha_scaleset_runner_start_failures_total` | counter | |
| `gha_scaleset_runners_removed_total{reason}` | counter | confirmed removals: `job_completed`, `exited`, `timeout`, `shutdown`, `other` |
| `gha_scaleset_runner_remove_failures_total` | counter | failed removal attempts (retried) |
| `gha_scaleset_runners_pending_removal` | gauge | runners waiting for a retried removal (still hold a slot) |
| `gha_scaleset_jobs_acquired_total`, `gha_scaleset_jobs_started_total` | counter | |
| `gha_scaleset_jobs_completed_total{result}` | counter | GitHub job result |
| `gha_scaleset_global_cap_deferrals_total` | counter | starts deferred by the server-wide cap |
| `gha_scaleset_volume_attach_total{kind,result}` | counter | repo/workflow attachments, `ok`/`error` |
| `gha_scaleset_profile_restarts_total` | counter | GitHub session reconnects after errors |
| `gha_scaleset_runner_startup_seconds` | histogram | container start until job start |
| `gha_scaleset_job_duration_seconds` | histogram | job start until completion |
| `gha_scaleset_job_queue_seconds` | histogram | queued until a runner was assigned (GitHub timestamps) |

Plus the standard `go_*` and `process_*` collectors. Useful alerts:
`gha_scaleset_listener_up == 0` for 5m, `increase(gha_scaleset_volume_attach_total{result="error"}[15m]) > 0`,
`gha_scaleset_global_runners >= gha_scaleset_global_max_runners` for 30m (saturation),
`gha_scaleset_runners_pending_removal > 0` for 10m (Docker can't remove containers).

## Registry cache (caching public and private images)

Every runner starts with an empty Docker, so every job pulls every image again.
The registry cache (`gha-scaleset registry-cache`, its own service) caches images for
all runners, **including private ones**, without ever handing a private image
to a runner that couldn't pull it itself. Design and test evidence:
[rfc GHA-006](../../rfc/archive/GHA-006-registry-caches.md).

**How access works.** Each runner gets a random token. For every image a runner
asks for, the registry cache asks the upstream registry first, *as that runner*: with
the credentials the job logged in with (`docker login`, `docker/login-action`,
the runner's own login for `container:`/`services:`), or anonymously. Upstream's
answer (200/401/403/404) is the answer. Only after upstream said yes does the
runner get the cached layers of that image. A runner without credentials gets
exactly what anonymous access allows, even if the private image is fully cached.

**What jobs need to do: nothing**, except for buildx:

| Job does | Through the registry cache? |
|---|---|
| `docker pull/run`, `services:`, `container:`, `docker://` actions | yes, for every registry in `runner.registries` |
| `docker build` (default builder) | yes |
| `docker/setup-buildx-action` (docker-container builder) | only with `buildkitd-config: /etc/gha-scaleset/buildkitd.toml` |
| image names with a registry not in `runner.registries` | no, direct |

The registry comes from the image name: `busybox` is `docker.io`,
`quay.io/x/y` is `quay.io`. Each image only ever goes to its own registry
(directly, or through the registry cache); there is no fallback to *other*
registries.

**Private images**: log in as usual; the runner image's credential helper
(`docker-credential-gha`) stores the login locally (so direct pulls keep working)
and relays it to the registry cache for this runner. Credentials stay in the registry cache's
memory, per runner, until the runner is gone; never on disk, never logged.

**Bypass**: per profile with `runner.registries: ~`; per job with
`sudo gha-registries off` as the first step (`gha-registries show` lists the
routing).

**Failures**:
- registry cache down or unreachable → Docker falls back to the registry directly
  with the job's own credentials.
- **registry down** (timeout, connection error, 5xx; never on 401/403/404) →
  with `registryCache.staleOnError` (default on) the registry cache serves the cached
  image: public images (ones it once fetched without credentials) to any
  runner, private ones only to a runner that already pulled them, as long as
  the last successful check is within `registryCache.staleMaxAge` (default 7 days).
  Counted as `gha_scaleset_registry_cache_stale_served_total`.
- cache full (hard cap) → images pass through without being stored. The cap
  is exact: committed plus in-flight bytes, checked per written chunk, so
  neither one large layer nor parallel pulls overshoot it.

**Storage**: limit `registryCache.storage.limit`, default
`min(50 GiB, 30 % of the filesystem, 50 % of its free space at first start)`
(the decision is logged). `cap: hard` (default) puts the cache on an ext4
image of exactly the limit (`storage.image`, default `<dir>.img`, sparse unless
`preallocate`), loop-mounted at `registryCache.dir` by the unit's root
`ExecStartPre` (`gha-scaleset registry-cache-storage`), so it can never use more
disk; the cache itself also never stores beyond the limit. This needs an
explicit `storage.limit` (the free-space default would change the image size).
A larger limit grows the image online; a smaller one is refused. An existing
plain-directory cache is moved into the image on the first start.
`storage.image: none` keeps a plain directory (limit enforced by the cache
only); `cap: soft` lets the sweeper enforce it. The sweeper evicts `lru`/`oldest`/`ttl` from `highWater`
to `lowWater` every `sweepInterval`; `exclude` regexes are never evicted.

**Setup** (once, after `deploy/install.sh`):
```bash
# config: registryCache.enabled: true, runner.registries: [docker.io, ghcr.io, ...]
sudo ./deploy/install-registry-cache.sh /etc/gha-scaleset/config.yaml   # user, unit, config copy
sudo systemctl enable --now gha-registry-cache
sudo systemctl restart gha-scaleset   # opens the port for runners; -check probes the registry cache
```
Re-run `install-registry-cache.sh` after config changes (the registry cache reads a copy,
`/etc/gha-scaleset/registry-cache.yaml`, so the main config stays root-only).
The unit uses `ProtectHome=yes`: the registry cache binary must live outside `/home`
(the installer's `/usr/local/bin/gha-scaleset` is fine).
The registry cache runs as `gha-registry-cache` with no Docker access, no capabilities and a
read-only filesystem except its cache dir (`deploy/gha-registry-cache.service`). The
daemon reaches it only over the control socket; runners only over
`registryCache.listen` on the runner network.

**Renamed in 0.6.0** (was "registry gateway"): config `gateway:` →
`registryCache:` (also `--gateway.*` flags and `GHA_SCALESET_GATEWAY_*` env;
the old names still work until 0.7.0 with a warning), subcommand
`gha-scaleset gateway` → `registry-cache`, unit `gha-gateway` →
`gha-registry-cache` (user, `/run/gha-registry-cache/`), default dir
`/srv/gha/cache` → `/srv/gha/registry-cache`, metrics
`gha_scaleset_gateway_*` → `gha_scaleset_registry_cache_*` (segment
`registry_cache`), runner env `GHA_GATEWAY_*` → `GHA_REGISTRY_CACHE_*`.

## The runner image

`runner.image` must be built from [`image/`](image): the official
`ghcr.io/actions/actions-runner` plus a startup script that launches a private
`dockerd` before the runner (the official image ships Docker binaries but expects
an external daemon), Compose, `iptables`/`nftables`, `tini`, a few build tools, and
the job-started hook for repo volumes, and the registry cache client
(`docker-credential-gha`, `gha-registries`). It is built from the tool root
(`docker build -f image/Dockerfile .`), because the credential helper is built
from `cmd/`. Any image with the same contract works, but
the release workflow publishes this one as
`ghcr.io/bigbadbyte/lib-devops/gha-runner:<version>`, and each binary's default
`runner.image` is the image of the same release.

## GitHub authentication

| Method | Config | Notes |
|---|---|---|
| **GitHub App** (recommended) | `app.clientID` (or numeric App ID), `app.installationID`, and the key as `app.privateKeyFile` **or** inline `app.privateKey` | Org permission *Self-hosted runners: Read & write*. Short-lived installation tokens, rotatable key, not tied to a person. |
| Personal access token | `token` (prefer env `GHA_SCALESET_TOKEN`) | Org: classic PAT with `admin:org` (an org owner's); repo-level: fine-grained PAT with *Administration: Read & write* on the repo. Tied to a user; expires. |

The private key: set exactly one of `app.privateKeyFile` (path, read at startup)
and `app.privateKey` (inline PEM in YAML, `--app.privateKey`, or
`GHA_SCALESET_APP_PRIVATEKEY`). Both are refused; a profile that inherits the
root's file and wants an inline key sets `privateKeyFile: ""`. Inline keys are
never printed by `-print-config`, but they live wherever the config lives
(backups, copies, process list when passed as a flag); the env variable or a
0600 file keeps them out of the config.

A profile inherits the root's credentials. To switch a profile from the
root App to a token, clear the App with an explicit null - App and token
together are refused:

```yaml
aux:
  acme:
    url: https://github.com/acme-corp
    app: ~            # don't inherit the root App
    # token from env: GHA_SCALESET_AUX_ACME_TOKEN=github_pat_...
```

In general `key: ~` in a profile resets an inherited value to its default
(`labels: ~`, `runner.cpus: ~`, `volumes.<name>: ~` drops a volume,
`volumes.<name>.<field>: ~`). Nulls work in YAML only; on the CLI/env set
the empty value instead (e.g. `--aux.acme.app.clientID=`).

## CI drivers

`driver:` (per profile, default `github`) selects the CI system. The daemon is
split so that only `internal/driver/<name>` knows a CI system: it turns a profile
into a `ci.Pool` that reports demand and job events and issues single-use runner
registrations; the scaler, container runtime, volumes, profiles and metrics are
shared. Each driver also defines a runner-image contract, declared by the image
label `io.bbb.gha-scaleset.contract` (`github/v1` for `image/`) and checked at
startup: an image declaring a different contract is refused (images without the
label are accepted unchecked).

Today only `github` is implemented. The plan for GitLab, Bitbucket and Jenkins,
including version pinning of driver libraries and in-image agents, is
[`rfc/backlog/GHA-002-multi-ci-drivers.md`](../../rfc/backlog/GHA-002-multi-ci-drivers.md).

## Platforms

Release binaries: `gha-scaleset-<ver>-linux-amd64`, `-linux-arm64`, `-darwin-arm64`.
(One file per platform: an executable is either ELF or Mach-O, so a single
multi-arch file isn't possible.) The runner image is one multi-arch image
(`linux/amd64`, `linux/arm64`); Docker picks the right one.

| Feature | Linux (amd64, arm64) | macOS (arm64) |
|---|---|---|
| Profiles, labels, limits, metrics | yes | yes |
| `volumes.shared`, extra volumes, read-only modes (`rx`, `r-x`...) | yes | yes |
| `nosuid,nodev` on `volumes.shared` | yes | **no** (warning logged) |
| Volume modes without `x` (noexec) | yes | **no**: rejected at startup |
| `volumes.repo`, `volumes.workflow` (per-job volumes) | yes | **no**: rejected at startup |
| network + firewall (the daemon as root; `deploy/setup-network.sh` legacy) | yes | runs inside the Docker VM |

Why: those features mount into the kernel that runs the runner containers
(`open_tree`/`mount_setattr` ID-mapped mounts, noexec staging mounts). On macOS
there is no container kernel: Docker engines (OrbStack, Colima, Lima, Docker
Desktop) run in a Linux VM, which a macOS process can't mount into. `-h` prints
the matrix for the binary you run.

**On macOS, runners are Linux arm64 containers**, not macOS: target them with
`runs-on: [self-hosted, linux, arm64]` (see
[`examples/11-macos.yaml`](examples/11-macos.yaml)). Sysbox has the same
contract on arm64 (official `sysbox-ce_<ver>.linux_arm64.deb`, supported since
v0.5.0): install it inside the VM for the same isolation as on Linux servers.
If you need the features above on a Mac, run the `linux-arm64` binary inside
the VM instead of `darwin-arm64` on the host. Native macOS jobs (Xcode, signing)
would need a different runtime (one macOS VM per job); see `rfc/backlog`.

## CI/CD and versioning

Same conventions as the rest of `lib-devops` (charts, `tools/j2`):

- **Version**: [`VERSION`](VERSION), SemVer, checked with `tools/semver/semver.bash --check`.
- **PR checks** (`.github/workflows/tools-gha-scaleset-pr.yaml`, on changes under
  `tools/gha-scaleset/**`, `tools/semver/**` or the workflows): VERSION is valid
  SemVer, a warning when the tool changed without a VERSION bump or the version is
  already tagged; gofmt, vet, race tests, schema freshness, build, shellcheck, and
  a build (no push) of the runner image.
- **Release** (`.github/workflows/tools-gha-scaleset-release.yaml`, on `main` for
  the same paths): runs the tests; releases only when `VERSION` differs from the
  latest `gha-scaleset-v*` tag (or on manual dispatch). Versions are immutable
  (rfc BASE-001): if the git tag, the GHCR image tag or the GitHub Release of that
  version already exists, it fails **before** publishing anything.
- **Artifacts of version V**:
  - git tag `gha-scaleset-vV` on the released commit
  - runner image `ghcr.io/bigbadbyte/lib-devops/gha-runner:V` (+ `:V-<ts>-<sha>`, `:latest`),
    multi-arch `linux/amd64` + `linux/arm64`
  - GitHub Release `gha-scaleset-vV`: `gha-scaleset-V-{linux-amd64,linux-arm64,darwin-arm64}`
    (default `runner.image` = the image of the same release), the config schema, a
    deploy tarball (deploy/, examples/, schema, README) and `SHA256SUMS`
- PR checks also cross-compile every release platform, vet for darwin, and build
  the runner image for both architectures.

To release: bump `VERSION` in the PR, merge.

## Deploy (bbb-invoices)

Prereqs already on the host: Docker 29 with `live-restore`, Sysbox 0.7.1 (`sysbox-runc`).
**Nothing below restarts Docker.**

1. **GitHub App** (org `bigbadbyte`): Settings → Developer settings → GitHub Apps → New.
   Permissions: *Organization → Self-hosted runners: Read & write* (nothing else). Install it
   on the org. Note the **Client ID** (or App ID), the **Installation ID** (URL of the
   installation page), and generate a **private key**.
2. Build locally and copy:
   ```bash
   make dist                       # bin/gha-scaleset (static), tests run first
   rsync -a --exclude .git ./ bbb-invoices:/opt/gha-scaleset-src/
   ```
3. On the host:
   ```bash
   cd /opt/gha-scaleset-src && sudo ./deploy/install.sh   # installs binary/unit, builds image, creates /srv/gha/{shared,repos}
   sudo install -m 0600 app.pem /etc/gha-scaleset/app.pem
   sudo $EDITOR /etc/gha-scaleset/config.yaml        # add `user: gha-scaleset` to run unprivileged
   sudo systemctl enable --now gha-scaleset          # first start creates network + firewall
   sudo gha-scaleset -config /etc/gha-scaleset/config.yaml -check
   journalctl -fu gha-scaleset
   ```
4. Point workflows at it: `runs-on: bbb-ci`. Keep host-deploy workflows on the old
   `[self-hosted, nt-broker]` runner.

### Smoke test workflow

```yaml
name: bbb-ci smoke
on: workflow_dispatch
jobs:
  smoke:
    runs-on: bbb-ci
    steps:
      - run: id && nproc && free -g
      - run: docker run --rm hello-world
      - run: docker buildx version && docker compose version
      - run: |                      # must FAIL: no host access
          ! curl -s -m 3 http://10.213.0.1:8080/
          ! curl -s -m 3 http://172.17.0.1/
      - run: echo "$GITHUB_RUN_ID" > "$RUNNER_REPO_DIR/last-run" && cat "$RUNNER_REPO_DIR/last-run"
```

## Privileges, network and limits (rfc GHA-009)

The daemon starts as root and does all privileged setup itself:

1. **Network + firewall, detected.** The runner network (`runner.network`) is
   adopted if it exists, else created on the first free /24 in 10.213.0.0/16.
   Bridge, gateway IP and upstream DNS servers (systemd-resolved, else
   `/etc/resolv.conf` without loopback stubs, else Docker's `dns`) are
   detected. Runners reach the internet and the detected DNS servers; every
   private/special range (RFC1918, CGNAT incl. Tailscale, link-local,
   loopback, multicast) and the host itself are blocked, except the registry
   registry cache port. The **only** setting is the exception list:

   ```yaml
   network:
     allow: [10.20.0.15:5443, 10.30.0.0/24, 192.168.1.5:53/udp]   # <ip|cidr>[:port[/tcp|/udp]]
   ```

   Hostnames are refused (they would be resolved once and go stale), as are
   `0.0.0.0/0` and entries covering the runner subnet. If something can't be
   detected (no free /24, no DNS server, IPv6 on the network) the daemon
   refuses to start and says what. Rules are swapped in with no moment
   unfiltered; `-check` compares the installed rules with what the config
   generates. One summary line is logged, e.g. `firewall set up
   summary="network gha-ci (adopted) subnet=... bridge=... dns=... hostPorts=5500 allow=..."`.
2. **Slices** (`limits.cpus`, `limits.memoryMB`): `gha-runners.slice` caps all
   runners together; each profile gets `gha-runners-<profile>.slice` (its own
   `limits`, may only lower the root's). Created only when a limit is set.
3. **Directories** the unprivileged daemon writes to, owned by `user:`.
4. **Drop**: with `user: gha-scaleset` the daemon re-runs itself as that user
   (Docker via the `docker` group; `deploy/install.sh` creates the user), with
   the bounding set reduced to what it keeps and `no_new_privs`:

   | Configured | Capabilities kept |
   |---|---|
   | no volumes, no `runner.diskMB` | none |
   | volumes or `runner.diskMB` | `sys_admin` (mounts), `sys_ptrace` (ID-mapped attach into a runner's user namespace), `dac_override` + `chown` (dirs owned by runner uid 1001) |

   Root-only files (config, App key) are read by the root parent and handed
   over; the unprivileged daemon can't read them from disk. The root parent
   only waits and forwards signals. The binary itself must be reachable by
   that user (e.g. `/usr/local/bin/gha-scaleset`, as `deploy/install.sh`
   does); otherwise the daemon stops with "privilege drop impossible ...
   blocked at <dir>".

**Per-runner limits** (besides `cpus`, `memoryMB`, `pidsLimit`):

| Key | Effect |
|---|---|
| `runner.diskMB` | the runner's own disk (its `/var/lib/docker` and `/home/runner/_work`) is an ext4 image of exactly this size, created at start and deleted with the runner; a job filling it gets "No space left" instead of filling the host |
| `runner.ioReadMBps`, `runner.ioWriteMBps` | bandwidth caps on the disk holding runner data (cgroup `io.max`) |
| `runner.ioWeight` | share under contention, 1-10000 (cgroup `io.weight`) |

Checked on bbb-invoices with a scratch daemon
([script](docs/spikes/gha-009-2026-11/e2e.sh),
[results](docs/spikes/gha-009-2026-11/e2e-results-bbb-invoices-2026-11-06.txt)):
unprivileged child with exactly the four capabilities, runner in its slice
(1.5 CPU / 1.5 GiB), 20 MB/s write cap, 1 GiB disk cap, private address
blocked, internet reachable, allow rule in place, disk image gone with the
runner.

## Operations

| Task | Command |
|---|---|
| status / logs | `systemctl status gha-scaleset`, `journalctl -u gha-scaleset` |
| live runners | `docker ps --filter label=io.bbb.gha-scaleset.managed=true` |
| a runner's job log | `docker logs <container>` |
| drain (finish running jobs, accept no new) | `systemctl stop gha-scaleset` (busy runners finish) |
| change limits | edit config, `systemctl restart gha-scaleset` |
| upgrade runner version | bump `RUNNER_VERSION` in `image/Dockerfile`, rebuild, update `runner.image` |
| remove scale set | `gha-scaleset -config ... -delete-scaleset` |
| registry cache status | `systemctl status gha-registry-cache`, `curl -s --unix-socket /run/gha-registry-cache/control.sock http://c/stats`, `findmnt /srv/gha/registry-cache` |
| registry cache routing in a job | `gha-registries show` |

## Security model (what this does and doesn't protect)

Protects against: jobs touching the host filesystem, host Docker daemon (medo/twenty
containers), host services/ports, other Docker networks, each other's files and images,
leftover state between jobs, unbounded CPU/RAM/PIDs.

Does not protect against: kernel exploits (shared kernel; VMs need KVM which this VPS
lacks), poisoning via the persistent volumes (see above), exfiltration of the job's own
secrets to the internet, abuse of outbound internet.

The daemon itself has the host Docker socket (root-equivalent) and the GitHub App key;
it never runs job code. The registry cache holds relayed job registry
credentials in memory (per runner, dropped when the runner is gone) and parses
input from every runner, so it runs as its own unprivileged, sandboxed user
without Docker access. A runner can only get cached content that the upstream
registry lets *it* read.
