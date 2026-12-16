# sandbox-adapter-gha

GitHub Actions runners as sysbox sandboxes, through runbox's `hub`. This is gha-scaleset's CI
side, ported from gha-scaleset 0.21.3 plus 0.23.0's capacity advertising, running on the shared
module instead of gha-scaleset's own `internal/runtime`. One process serves every profile's
scale set (the root profile and each `aux.<name>`), over one hub and one admission.

Status: **in development** on its own branch of `github.com/bigbadbyte/runbox` until tested and
ready for release. Parity with gha-scaleset: [PARITY.md](PARITY.md). Moving a host from
gha-scaleset, and back: [SWITCH.md](SWITCH.md).

## Layout

| Package | What it does |
|---|---|
| `../ci/ci` (module `adapters/ci`) | CI driver registry and types (ported verbatim; moved by RFC 002). |
| `driver/github` | GitHub scale-set driver: session, job offers, JIT registrations (ported). |
| `../ci/scaler` | Runner count, idle timeout, revoke, adoption after a restart. |
| `../ci/config` | gha-scaleset 0.23.0's config, ported verbatim (keys, env, flags, aux, schema), plus `adapter.go` (helpers) and `ported.go` (refuses features not ported yet). The CI driver adds its own keys (GitHub: `app.*`, `token`). |
| `configtest` | Tests only: the config against what this binary ships, with the real GitHub driver (committed schema, examples, deploy example, PARITY.md runtimes table, golden flags/env/`-print-config`), and the deps guard of this module. |
| `../ci/runtime`, `../ci/clonevol` | Runtime capability registry and cloned volumes (ported from gha-scaleset). |
| `../ci/app` | Hub profile/client for runners, session loop with backoff, tick loop. |
| `../ci/metrics` | Prometheus series under gha-scaleset's names; `/metrics`, `/healthz`, `/readyz`. |
| `../ci/netfw`, `../ci/hostnet` | Firewall rules and host detection (ported verbatim from gha-scaleset). |
| `../ci/netsetup`, `../ci/netsetup/dockernet` | `-setup-network`: adopt/create the runner network, install the firewall. |
| `../ci/slices` | systemd runner slices for `limits.*` and mins (ported verbatim). |
| `../ci/stage` | Staging mounts for volume flags (gha-scaleset's stager): `Host` mounts (root phase), `Checker` only verifies (main process). |
| `../ci/jobvol`, `../ci/rundisk` | Per-job volumes: slots, ID-mapped attach, release (ported from gha-scaleset); capped runner disks. |
| `../ci/privdrop` | Privilege drop for `user:` (ported from gha-scaleset). |
| `../ci/privhelper` | The root parent's service for the dropped child: per-job volumes, runner disks, cloned volumes (socket pair, validated requests). |
| `../ci/clonemgr` | Root side of cloned volumes: pools, managed images, staging, promotion, base swaps, rollback. |
| `cmd/sandbox-adapter-gha` | `main`: Docker engine, runtime backends (sysbox, confined runc), preflight, hub, GitHub. |
| `../ci/profile` | A CI system's user-visible names (RFC 002); `profile.GitHub` is the only built-in. |
| `../ci/instance` | Host-wide names of one install (`-instance <name>`; RFC 002). |

## CI profiles and drivers (RFC 002)

The generic layer is moving into the `adapters/ci` module, one package at a time ([its
README](../ci/README.md)). The generic layer knows no CI system. Two things pick one:

- **Profile** (`profile.Profile`, set once at startup by `applyProfile`). It holds every name the
  binary shows its users. `profile.GitHub` has gha-scaleset's values, byte for byte; golden tests
  in `configtest/testdata` and `../ci/metrics/testdata` pin them.

  | Field | GitHub | Used for |
  |---|---|---|
  | `MetricNS` | `gha_scaleset` | every metric (`metrics.Options.Namespace`) |
  | `EnvPrefix` | `GHA_SCALESET_` | env names and help (`config.SetEnvPrefix`); also `<prefix>JOB_MOUNTS`, `CONFIG_DOC`, `INSTANCE` |
  | `LabelPrefix` | `io.bbb.gha-scaleset.` | image labels `contract`, `runtimes`, `runner-version` |
  | `PhasesFile` | `/run/gha-phases` | the image's phase marks (`job_claim`, `runner_start`) |
  | `NamePrefix` | `gha-` | runner name default `<prefix><profile>-` |
  | `DefaultDriver` | `github` | default of `driver:` |

- **Driver** (`ci.Driver`, registered in `init`). The `driver:` key opens a pool through the
  `ci` registry. The driver's `Image().Contract` is the value the runner image must declare in
  `<LabelPrefix>contract`, and the driver name is the metric `driver` label.
  `cmd/.../profile_test.go` runs the daemon end to end with a test-only `ci_test`/`CITEST_`
  profile and a fake driver, and checks that no `gha_scaleset` name shows up.

`config/deps_test.go` checks that only `driver/github` and the binary import GitHub code
(`actions/scaleset`, `driver/github`).

## Run

```sh
sandbox-adapter-gha [-config file.yaml] [--<key> value ...]          # serve
sandbox-adapter-gha ... -check                                       # check and exit
sandbox-adapter-gha ... -check-runtimes                              # probe runtimes, print, exit
sandbox-adapter-gha ... -setup-network [-check]                      # as root
sandbox-adapter-gha -version | -print-schema | ... -print-config     # print and exit
```

The config is gha-scaleset's: the same keys, defaults, validation and JSON Schema. Each value
comes from (later wins) the default, the file, the env `GHA_SCALESET_<KEY>`, then the flag
`--<key>`. Deprecated keys are renamed with a warning, removed ones are errors, as in
gha-scaleset. Example with comments: `deploy/config.example.yaml`. Next to it: `runbox.service` and the
host service units, installed by runbox's one-command installer (`deploy/install.sh` in the
release tarball, RFC 012), `upgrade-from-1.0.sh` for a runbox 1.0 host (SWITCH.md), and
`sandbox-adapter-gha.service` with `install-switch.sh` for switching a gha-scaleset host.

```yaml
url: https://github.com/acme            # org or repo
name: bbb-ci                             # scale set name; also a label
maxRunners: 4
app: {clientID: Iv1.x, installationID: 1, privateKeyFile: /etc/sandbox-adapter-gha/app.pem}
runner:
  network: gha-ci                        # made by -setup-network or the operator
  registries: [docker.io, ghcr.io]       # pulled through the registry cache
  resources:
    max: {cpus: 4, memoryMB: 10240, pids: 16384}   # limits
    min: {cpus: 2, memoryMB: 4096}       # optional: admission and floors, see below
    advertise: admittable                # max (default) | admittable
  timeouts: {idle: 30m, lifetime: 6h, start: 0s, job: 0s, stop: 30s}
host: {reserve: {cpus: 2, memoryMB: 8192}}
registryCache: {enabled: true}
```

**gha-scaleset still running.** The adapter refuses to start (and `-check` fails) while any
container gha-scaleset started is running (label `io.bbb.gha-scaleset.managed=true`): it can't
adopt them, and they share its name prefix, volume slots and clone pools. See SWITCH.md.

**A second install on one host** (`-instance <name>` or env `GHA_SCALESET_INSTANCE`; RFC 002).
It runs a dev or test install next to the production one, and the two share no host-wide
name. With no instance, the names are gha-scaleset's. With `-instance dev`, every name
changes:

| What | Default | `-instance dev` | `-instance runbox1` (runbox 1.0) |
|---|---|---|---|
| Container prefix | `sandbox-` | `dev-` | `runbox-` |
| Sticky state | `gha-sticky` | `dev-sticky` | `runbox-sticky` |
| Slices | `gha-runners*.slice` | `dev-runners*.slice` | `runbox-runners*.slice` |
| Host runner units | `gha-host-runner-*` | `dev-host-runner-*` | `runbox-host-runner-*` |
| User ids (subuid) | `gha-host-runners`, `0x70000000` × 64 | `dev-host-runners`, `0x72000000` × 16 | `runbox-host-runners`, `0x70000000` × 64 |
| Firewall chains | `GHA-CI`, `GHA-CI-IN` | `DEV-CI`, `DEV-CI-IN` | `RUNBOX`, `RUNBOX-IN` |
| Network, label | `gha-ci`, `io.bbb.gha-scaleset.managed` | `dev-ci`, `io.bbb.dev.managed` | `runbox`, `io.github.bigbadbyte.runbox.managed` |
| Stage, state, run dirs | `/run/sandbox-adapter-gha/stage`, `/var/lib/sandbox-adapter-gha`, `/run/sandbox-adapter-gha` | `/run/dev/stage`, `/var/lib/dev`, `/run/dev` | `/run/runbox/stage`, `/var/lib/runbox`, `/run/runbox` |
| Host runner dir | `/var/lib/gha-host-runners` | `/var/lib/dev-host-runners` | `/var/lib/runbox-host-runners` |
| DNS, registry cache | `/run/gha-dns/…`, `/run/gha-registry-cache/…`, `/srv/gha/registry-cache` | `/run/dev-dns/…`, `/run/dev-registry-cache/…`, `/srv/dev/registry-cache` | `/run/runbox-dns/…`, `/run/runbox-registry-cache/…`, `/srv/runbox/registry-cache` |
| Config env | `GHA_SCALESET_<KEY>` | profile | `RUNBOX_<KEY>` (1.0's; wins), then `GHA_SCALESET_<KEY>` |
| Metrics, runner names | profile (`gha_scaleset_*`, `gha-<name>-`) | profile | `runbox_*` (and `gha_scaleset_*` while `metrics.legacyNames`, default on), `rbx-<name>-` |

A name is 1–12 lower-case letters and digits, starting with a letter. The names `gha`,
`runbox`, `rbx`, `sandbox` and `default` are reserved. A named install skips the
gha-scaleset switch check below, because it shares nothing with gha-scaleset. Every named
install uses the same user id block, so only one of them per host may use
`runner.sandbox.host.userns`. Give it its own systemd unit, with its own `StateDirectory`.

`runbox1` is not a second install but runbox 1.0's names (RFC 012): a host upgraded from 1.0
keeps its chains, network, slices, sockets and metric names, and fresh installs use them too.
Like the default it shares names with a production install, so the switch check stays on.
`deploy/runbox-dns.service`, `runbox-registry-cache.service` and
`runbox-registry-cache-storage.service` run the host services with it (1.0's units, users and
sockets).

**Isolation per profile (RFC 011).** `runner.runtime` (root = default profile, each `aux.<name>`
may override) names a runtime or is `auto`, the default. At boot the daemon probes each runtime
a profile needs once (backend preflight plus the runner image's runtime label) and logs the
report. `auto` becomes the first runtime of the root `runner.runtimePrecedence` (default
`sysbox-runc, runc, host`) that the host can run and `runner.allowedRuntimes` (default
`sysbox-runc`) allows. So a host with sysbox runs as before, and a host without it fails to start
instead of silently weakening isolation. A profile that names a runtime the host can't run fails
the start; the error lists every such profile, plus the probe report. `-check-runtimes` probes the
whole precedence list, prints the report and what each profile resolves to, then exits. A
config reload resolves `auto` from the boot probe; using a runtime that wasn't probed needs a
restart.

**runbox's hub runner (RFC 011).** `runbox run|worker|server start -runner hub -config
config.yaml` reads this same file to run runbox jobs in sandboxes: no CI driver, `url` or
credentials are needed or read. `runner.jobImages` (per profile) lists the images its jobs may
use for `container:` and `services:` besides `runner.image`; CI runners ignore it. A job goes to
the first aux profile whose labels hold all its `runs-on` labels, else the root: an aux profile
labelled `[linux, big]` also takes every plain `runs-on: linux` job, so give it a label of its
own (`[big]`). `maxRunners` caps the sandboxes at once (a job with services holds more than
one); jobs past it wait. Examples: [examples/hub](../../examples/hub), `deploy/soak/config.yaml`. See the
[runbox README](../../README.md#running-workflows-run-runbox-run).

**Fail closed.** A key whose feature isn't ported yet (`config.Unported`, empty today: every
gha-scaleset 0.23.0 key is ported) must stay at its default, in every profile.
Otherwise load fails and names the key. The same goes for features the runtime registration
(`../ci/app/runtime.go`) doesn't declare. So a config never runs with a feature quietly missing.

Credentials: `app.*` (the key file is read at load) or `token` (best given as
`GHA_SCALESET_TOKEN`). The job store lives in `$STATE_DIRECTORY` (systemd's `StateDirectory`),
else `/var/lib/sandbox-adapter-gha` if it can be created, else memory only (as in gha-scaleset).
Logs go to stdout per `logLevel` / `logFormat`.

**Config reload** (gha-scaleset rfc GHA-029). The document (`-config`, or `config.src`: a git
repository mirrored to `-config`) is re-read every `config.interval` and on SIGHUP
(`systemctl reload`). Live keys apply in place, a changed profile restarts on its own (busy
runners keep running), added profiles start and removed ones stop. A key the running process
can't apply (root phase, privilege drop, host services) ends it gracefully with exit code 75;
systemd starts it again (`Restart=always`). With `user:` only the root parent reads the source
and its secret; the child gets a resolved copy.

**Floors.** With `runner.resources.min` set, each runner also gets gha-scaleset's floors:
`cpu.weight` of 1024 per min CPU (0.1 CPU when only a memory min is set), `memory.low` =
`min.memoryMB`, and an IO weight of 100 per CPU when the BFQ disk scheduler is active (Docker
fails the start without it, so it's skipped then). These pass through the sandbox module as
`sandbox.Limits` floors (feature `limits.floors`).

**Filesystem and IO.** `runner.sandbox.{tmpMB,tmpNoexec,shmMB,readOnly}` become the module's
`sandbox.FS`: a tmpfs `/tmp` (counts against memory), the `/dev/shm` size, and paths made
read-only even for the runner's root. `runner.resources.max.io*` throttle reads and writes on
the whole disk holding `/var/lib/docker` (found at start, as gha-scaleset does; a start
fails if it can't be found), or the disk holding the disk images when the disk is capped.

**Capped disk.** With `runner.resources.max.diskMB` each runner gets its own ext4 image of
exactly that size (`<state dir>/disks/<runner>.img`, loop-mounted), and its `/var/lib/docker`
and `/home/runner/_work` live on it: a job that fills its disk fails, the host doesn't. The
image is made before the runner starts and deleted once it is gone; images of runners that no
longer exist are removed at start. Loop mounts need root: with `user:` the root parent makes
them on request (see below). `runner.resources.min.diskMB` is booked against
`host.capacity.diskMB` (default: free space of the state dir) minus `host.reserve.diskMB`.

**Runner slices.** With `limits.*` or a `runner.resources.min` set, `-setup-network` (root) also
writes gha-scaleset's systemd slices, `gha-runners.slice` and `gha-runners-default.slice`
(same names and units as gha-scaleset, so they replace each other), and runners start under
the profile's slice (module `Limits.Parent`). With a min, the root slice gets `memory.low` =
allocatable memory and a CPU weight against `system.slice`.

## How it maps onto the hub

- Hub client, profile and owner are all `gha`. Runner containers are named
  `sandbox-gha.gha.<runner>`, and runner names are `namePrefix` + 8 hex digits.
- The profile is agent mode on the `sysbox` backend. Its `Prepare` hook sets the init to the
  image entrypoint (`tini -- gha-entrypoint`), adds `GHA_RUNNER_DNS` when runners use the DNS
  forwarder, and keeps the runner's registry cache token as the sandbox label
  `registry-cache-token`. The JIT config and the cache env go in as the init's environment.
- **The hub** handles admission (with `runner.resources.min` set: the min is booked against
  `host.capacity - host.reserve` and needs MemAvailable, as in gha-scaleset), `maxRunners` (client `MaxSandboxes`), `timeouts.lifetime`
  (profile `Max`), `timeouts.stop` (`StopGrace`), and removing a runner when its init exits.
- **The scaler** handles the CI side: target = min(max, min + demand), the idle timeout (a busy
  runner is never idle), the job timeout, and revoking registrations of runners that never took
  a job.
- Restart: the hub adopts the running containers. The scaler takes them over as busy, so they
  are never idle-removed or revoked. They go when their runner exits, or `timeouts.job` after
  adoption (gha-scaleset's rule). The job store (`<state dir>/jobs-root__<name>.json`,
  gha-scaleset's file) keeps each runner's job (repo, workflow, job, run id, event, result)
  across restarts, so an adopted runner still knows its job. On shutdown, idle
  runners are removed. Busy ones, and idle ones younger than 2 minutes (a job may already be
  assigned), are left for the next process.

## Advertising what fits

`runner.resources.advertise: admittable` is gha-scaleset 0.23.0's capacity advertising (rfc
GHA-041). GitHub keeps assigning jobs to a scale set while it reports capacity, and an assigned
job is never handed back. With the default `max`, a full host keeps reporting `maxRunners` and
gets jobs that only wait there, while another host with the same labels sits idle. With
`admittable`, after every GitHub message the scale set reports its runners (or the jobs it was
given, whichever is more) plus how many more mins fit on the host now, capped at `maxRunners`.
GitHub then sends the rest to the other hosts. It needs `runner.resources.min`; without one it
is the same as `max`. The GitHub driver passes the number to the listener, which sends it on the
next poll. Gauge: `gha_scaleset_advertised_capacity`.

## Metrics

With `metrics.listen` set, the adapter serves `/metrics`, `/healthz` and `/readyz`. `/readyz`
turns 200 once leftover runners are adopted. The series use gha-scaleset's names and labels
(`gha_scaleset_*`, labels `profile="root"`, `scale_set`, `driver`), so its dashboards keep
working: runners started/removed (by `reason`)/failed, jobs started/completed (by `result`),
job duration, desired/min/max runners, runners by state, pending removals, listener up,
advertised capacity, build info, admission, prep phases, volumes, plus Go and process metrics.
As in gha-scaleset, `/metrics?segments=core,go,runners,per_run,clonevol` selects parts (default:
all): `runners` has the per-runner resources and per-job summaries, `per_run` the
`metrics.perRun` histograms, `clonevol` the cloned volume pools. With `user:` the root-only reads
(Docker disk usage, nested containers, pool state) go through the root parent, for the
profiles' own runners only. The registry cache and DNS forwarder export their own series, as
with gha-scaleset. Full list: [PARITY.md](PARITY.md#metrics-gha_scaleset_).

## Firewall drift check

Another daemon on the same runner network can rewrite the `GHA-CI-IN` chain from its own config
and drop the rules that let runners reach the DNS forwarder (rfc GHA-015). As in gha-scaleset,
the adapter checks every `dns.checkInterval` (default `2m`, at least `10s`) that the tcp and udp
rules for the forwarder's port are still there. It only reads; it never re-adds rules (rerun
`-setup-network` or restart to restore). A missing rule logs a warning and sets
`gha_scaleset_dns_firewall_ok` to 0 (absent until the first check). If the adapter can't read
the chain (no CAP_NET_ADMIN, the usual case for the unprivileged service), the check logs that
once and turns itself off.

## Start timeout

`runner.timeouts.start` (default `0s` = off, else 1m..lifetime) is gha-scaleset's rule (rfc
GHA-026): a runner whose image hasn't written a `runner_start <unix seconds>` line to
`/run/gha-phases` that long after it was created is stuck at boot (image pull, registration,
inner dockerd) and is replaced. Removal reason `start_timeout`. Every tick the scaler reads the
file of runners that haven't booted yet, through the hub (`hub.ReadFile`, Docker's archive API;
5s per read, no capabilities needed). Busy and adopted runners count as booted. The adapter
refuses to start with the timeout on if the backend can't read files. gha-scaleset's fallback
through `/proc/<pid>/root` (needs root) is not ported; it matters only with volume mounts.

## Volumes

`volumes.shared` and extra volumes work as in gha-scaleset (its README §Volumes: keys, modes,
`flags`, `unsafe`). Every runner gets them at start; `shared` sets `RUNNER_SHARED_DIR`.
Read-only alone is Docker's bind option. `noexec`, and `nosuid,nodev` on `shared`, need a
staging mount: the host path bound once with the flags under `/run/sandbox-adapter-gha/stage`,
which the runner then binds (sysbox keeps the flags locked inside). Mounting needs root, so the
root phase (`-setup-network`) makes them; the unprivileged main process only checks that each one
is there and still binds its source, and refuses to start otherwise ("restart to re-stage").
Host dirs must exist (`shared`: owned by 1001:1001); unsafe volumes log a warning.

Cloned volumes (`source.clone`) work as in gha-scaleset (rfc GHA-032): each runner gets a
writable btrfs/zfs snapshot of the volume's active base, bound at its `mountPath` (through a
staging mount, as they are always nosuid,nodev). A finished job that matches `refresh.when`
makes its clone the next base; it becomes active at most once per `refresh.interval`. Below
the free-space reserve new runners wait (jobs stay queued) and nothing is promoted. Snapshots,
quotas and mounts need root: the root phase makes the managed image (`source.clone.image`)
and enables quotas; with `user:` the root parent does the clones for the child (below). Rules
on refs read the run from GitHub, so they need `actions:read`; `-check` verifies it.
`-volume-rollback <volume>` (as root) makes the previous base active again.

Per-job volumes (`repo`, `workflow`) work as in gha-scaleset: each runner starts with an empty
receiving slot per volume (`<hostPath>/.slots/<runner>`, propagation rslave), and when a job
starts the adapter mounts `<hostPath>/<owner>/<repo>` (or `.../<workflow>`) into it, ID-mapped
to the runner's user namespace. That needs root, so they need the service started as root.
The repo volume (and the workflow volume when the run has one workflow) is attached early, on
the job's own claim (`job_claim` in `/run/gha-phases`), when it matches a job this pool was given;
the start message then confirms it, and a contradiction or no start message within 2 minutes
kills the runner (gha-scaleset rfc GHA-038).

## Privileges (`user:`)

Like gha-scaleset, the service starts as root: the root phase (firewall, slices, staging mounts)
runs in-process. With `user:` set, the adapter then re-runs itself as that user with no
capability at all. The root parent stays only to do per-job volume mounts, runner disks,
cloned volumes and the root-only metrics reads for it, over a private socket; it checks every request (runner name prefix,
volume name or kind, key, pid) first, and refuses operations of features the config doesn't use.
The child only says which runner's clone may become the next base; it can't name paths.
The user needs the groups `docker`, `gha-dns` and `gha-registry-cache`, and must be able to
execute the binary (install it in `/usr/local/bin`). See `deploy/sandbox-adapter-gha.service`.

## Not yet checked live

Every gha-scaleset 0.23.0 feature is ported. Two still need a live check on a real host (not
possible inside the development sandbox): per-job volume attach into a running sysbox runner,
and the `host` runtime under systemd. See [PARITY.md](PARITY.md) (QUESTIONS Q13).

## Runner network and firewall

`sandbox-adapter-gha -setup-network`, run as root, is gha-scaleset's network step (`netfw` and
`hostnet` are ported verbatim). It adopts `runner.network`, or creates it as a bridge with no
container-to-container traffic and no IPv6. Then it installs the `GHA-CI` / `GHA-CI-IN`
iptables chains:

- Runners may reach the internet, the host's upstream DNS servers (port 53), and the
  `network.allow` entries.
- Every other private or special range (LAN, host, link-local) is refused straight away. A
  blocked connection fails at once instead of hanging.
- On the host, runners reach only the gateway ports of the services they use (registry cache
  tcp 5500, DNS forwarder udp+tcp 53), replies, and `network.allow` entries that are host
  addresses. A `listen` address that isn't the network's gateway stops the setup.

The rules are swapped in with no moment where runners are unfiltered, and running it again is
safe. With `-check` it only verifies. The systemd unit runs it as root before every start, and
the adapter itself runs without root. **Without this step a CI job can reach the LAN and
services on the host.**

```yaml
network:
  allow: [192.168.1.5:443, 10.0.5.0/24]   # <ip|cidr>[:<port>[/tcp|/udp]]
```

## Registry cache and DNS forwarder

The services run from the adapter's own binary (ported from runbox 1.0, RFC 012), each as
its own unprivileged unit; gha-scaleset's `gha-registry-cache` and `gha-dns` work as well. They
read the same config as the adapter (file, env, flags) but never read secrets and need no CI
URL or credentials. A subcommand comes first, or after `-instance` / `-config`:

```sh
sandbox-adapter-gha [-instance n] [-config f] dns                    # the DNS forwarder
sandbox-adapter-gha [-instance n] [-config f] registry-cache         # the registry cache (alias gateway)
sandbox-adapter-gha [-instance n] [-config f] registry-cache-storage [-owner u]  # root: cache dir or disk image
sandbox-adapter-gha [-instance n] [-config f] dns-config -key dns.control         # one value, for scripts
sandbox-adapter-gha [-instance n] [-config f] registry-cache-config -key registryCache.dir  # (alias gateway-config)
```

The adapter process is their daemon side, like gha-scaleset:

- **Listen address.** `listen: auto` means the runner network's gateway (e.g. `10.213.0.1:53`).
  The adapter tells each service that address over its control socket at start and every 30 s
  (rfc GHA-020), so a restarted service binds again.
- **Registry cache** (`registryCache.enabled`, default off, plus `runner.registries`). Each
  runner gets its own random token. It is registered with the cache before the runner starts
  and removed when the runner is gone, and the whole set is re-sent every 30 s. The runner gets
  `GHA_REGISTRY_CACHE_URL/TOKEN/REGISTRIES` (and the old `GHA_GATEWAY_*` names). The token is
  also a sandbox label, so a restarted adapter re-registers the runners it adopts. If the cache
  is down, runners pull directly.
- **DNS forwarder** (`dns.enabled`, default on; `runner.dns.use: auto|forwarder|host`). Runners
  resolve through the forwarder, then (`fallback: true`) the host's upstream servers. The adapter
  tells the forwarder its runners' IPs, with labels `profile="root"`, `scale_set`,
  `driver="github"` and the `aaaa` policy, at every runner change and every 30 s. A runner the
  forwarder doesn't know yet still gets answers (any address on the runner subnet).
  `use: host` keeps the engine's default DNS.

The control sockets are `0660`, group `gha-registry-cache` / `gha-dns`, so the adapter's user
needs those groups (the unit in `deploy/` has them). Service-side settings (upstreams, cache
sizes, storage) stay in gha-scaleset's service config.

## Gate

`scripts/gate.sh` (repo root) builds, vets and formats this module (and the other two), checks it imports
neither wisp nor gha-scaleset, and runs `-race` tests with the 90 % per-package coverage floor.
`scripts/test-gha-adapter-live.sh` runs one real runner (the runner image, sysbox, host daemon,
network `gha-ci`) through the hub and scaler with a fake CI pool. The runner rejects the fake JIT
config and exits, then the test checks that the hub removed it and the scaler revoked it. Its
containers are named `sandbox-live-gha-live.gha.*` and are removed afterwards.
`scripts/test-gha-adapter-live.sh firewall` runs the real iptables in a throwaway container. It
has its own network namespace and only `NET_ADMIN`/`NET_RAW`, so the host firewall is never
touched. The test applies the rules twice, checks them, and checks that a missing jump is
caught.

The module needs Go 1.27.3 (`github.com/actions/scaleset` v0.5.0); the sandbox module stays on
1.25 and is used through `replace` lines.
