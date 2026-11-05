---
id: GHA-006
title: Registry caches (registry pull-through mirrors per upstream, routed per profile)
state: TODO
owner: ""
priority: medium
depends: []
created: 2026-11-05
found-in: design discussion "preserve docker image cache across CI runs"; routing, zot and footprint spikes in Sysbox runners (2026-11-05)
---

# GHA-006 — Registry caches

## Context

Every runner starts its own `dockerd` from an empty `/var/lib/docker` and is
deleted after one job, so every job pulls every image from the internet:
slow, and Docker Hub rate limits apply per host IP.

What exists today (0.2.0):

- `runner.registryMirror`: one URL, free override per profile, written by the
  image entrypoint into the runner's `daemon.json` as `registry-mirrors`
  (`image/entrypoint.sh`), plus `insecure-registries` for `http://`.
- `deploy/registry-mirror/compose.yml`: one `registry:2` pull-through cache for
  Docker Hub that the **operator starts by hand**; gha-scaleset does not manage
  it. `GHA_MIRROR_PORT` opens its port in the runner firewall
  (`deploy/setup-network.sh`).
- Not enabled on bbb-invoices.

Limits of that: Docker Hub only, one cache shared by every profile that sets
the URL, no per-registry routing, manual lifecycle, no credentials story.

### Routing spike (2026-11-05)

Throwaway Sysbox runner on bbb-invoices (`bbb-gha-runner:0.2.0`, Docker
29.9.2, **containerd image store**, `overlayfs` snapshotter), two `registry:2`
pull-through caches inside it (docker.io, ghcr.io); "via mirror" = the cache
logged a manifest GET for the image. Script:
[`tools/gha-scaleset/docs/spikes/registry-mirrors-2026-11/mirrortest.sh`](../../tools/gha-scaleset/docs/spikes/registry-mirrors-2026-11/mirrortest.sh).

| # | Pull path | Mirror config | Result |
|---|---|---|---|
| A | `docker pull` docker.io | `daemon.json` `registry-mirrors` | via mirror |
| B | `docker pull` ghcr.io | `registry-mirrors` only | direct (only applies to docker.io) |
| C | `docker pull` ghcr.io | `/etc/docker/certs.d/ghcr.io/hosts.toml` | **via mirror**, no dockerd restart needed |
| D | `docker pull` ghcr.io | `/etc/containerd/certs.d/ghcr.io/hosts.toml` | direct (dockerd doesn't read that path) |
| E | `docker pull <cache>/<repo>` | explicit address in image name | via mirror (any registry) |
| F | `docker build` (default builder) `FROM` docker.io | `registry-mirrors` | via mirror |
| G | `docker build` (default builder) `FROM` ghcr.io | none | direct |
| G2 | `docker build` (default builder) `FROM` ghcr.io | `/etc/docker/certs.d/ghcr.io/hosts.toml` | via mirror (**corrected**: the first run counted only `GET` manifest requests; the builder resolves tags with `HEAD`. Rechecked twice with `GET`+`HEAD` counted: via mirror) |
| G3 | `docker create` ghcr.io (as `services:`/`container:` do) | `/etc/docker/certs.d/ghcr.io/hosts.toml` | via mirror |
| H | `docker buildx` docker-container driver, docker.io | none | direct |
| I | `docker buildx` docker-container driver, docker.io + ghcr.io | `buildkitd.toml` `[registry."<host>"] mirrors` | via mirror (both) |
| J | job removes `registry-mirrors` + `SIGHUP` dockerd | — | **still via mirror** (reload doesn't drop mirrors; needs a dockerd restart) |
| K | job sets its own `registry-mirrors` + `SIGHUP` | — | via mirror (reload adds/changes mirrors) |
| L | second pull of the same image | — | served from cache |

Also verified: jobs run as `runner` with passwordless `sudo` (so a job can
edit `/etc/docker/*` and signal or restart its own `dockerd`), and
`registry:2` revalidates tags against upstream (manifest GET by tag on every
pull, blobs from cache).

Conclusions:
- **Plain pulls** (`docker pull/run/create`, `services:`, `container:`,
  `docker://` actions): docker.io via `registry-mirrors`; **any other registry
  via `/etc/docker/certs.d/<registry>/hosts.toml`**. Both written by the
  entrypoint, no job changes.
- **`docker build` with the default builder**: same as plain pulls, every
  registry (`registry-mirrors` for docker.io, `certs.d/*/hosts.toml` for the
  rest; G2 corrected).
- **`docker/setup-buildx-action` without a config ignores every mirror.**
  The image should ship `/etc/gha-scaleset/buildkitd.toml`; the README must
  say so. (Our own workflows use setup-buildx.)
- Mirrors are routing, not enforcement: a job with sudo can change or bypass
  them (bypass needs a dockerd restart, not just `SIGHUP`).

## Goal

1. Image pulls in runners hit a local cache by default, for every registry the
   operator configures, with no job changes for plain pulls.
2. Caches are named, configured individually, selected per profile, and
   started and supervised by gha-scaleset.
3. Private images keep working exactly as today (job credentials, no cache
   involvement), and caches never hold upstream credentials.

## Scope

In:
- `mirrors:` (cache instances) and `runner.registries:` (per-profile routing).
- Managed caches: gha-scaleset runs one container per cache.
- External mirrors (operator-run Harbor/Artifactory/cloud pull-through).
- Entrypoint writes `daemon.json` `registry-mirrors` (docker.io),
  `certs.d/<registry>/hosts.toml` (others) and a `buildkitd.toml` from one env var.
- Firewall: exact allow rules for each reachable cache/mirror.
- Per-job bypass helper; docs on what is and isn't automatic.
- Credentials model (§5): job-side only; caches are anonymous.

Out:
- Per-profile networks (real isolation between profiles): GHA-003 territory;
  prerequisite for credentialed shared caches (§5).
- Keeping Docker's whole storage between jobs (`/var/lib/docker` slots):
  separate ticket if ever needed; cache poisoning across jobs.
- BuildKit layer cache (`--cache-to/--cache-from`): workflow concern.
- Credentialed or access-controlled shared caches (§5c): needs another engine
  or an auth proxy and per-profile networks; separate RFC if ever needed.

## Design notes

### 1. Who runs the caches

Today the operator starts the single mirror by hand. In this design
**gha-scaleset starts and supervises one container per managed cache**,
each a CNCF distribution registry in pull-through (`proxy`) mode for exactly
**one upstream** (create/adopt by label `io.bbb.gha-scaleset.mirror=<name>`,
pinned image digest, plain `runc` on the host Docker, bound to the `gha-ci`
gateway IP, one port each, `--restart unless-stopped` so caches survive daemon
restarts). `hub`, `hub-acme` and `ghcr` are three containers with three
storage directories and three ports. `deploy/registry-mirror/compose.yml` stays as the
manual option for 0.2.x users and is documented as superseded.

External mirrors (`url:` instead of `upstream:`) are not started; gha-scaleset
only routes to them and checks they answer `/v2/` at preflight.

### 2. Engine: distribution (`registry`), one instance per upstream

Decision (2026-11-05): **CNCF distribution in proxy mode, one instance per
upstream registry. zot is out.**

| | distribution (`registry`) | zot v2.1.23 (rejected) |
|---|---|---|
| Upstreams per instance | one (`proxy.remoteurl`); routing by port, no ambiguity | many, but only safe with per-registry path prefixes and `override_path` on every client (§2a) |
| Footprint (§2b) | ~20–50 MiB RSS per instance, 0.1 % CPU idle | ~150–190 MiB RSS, 1.7 % CPU idle |
| Reliability (§2b) | 4 parallel cold pulls ok | one of 4 parallel cold pulls hung indefinitely |
| Expiry | `proxy.ttl` (default 168h): cached content is scheduled for deletion after TTL (to verify, §8) | GC + retention policies |
| Upstream credentials | one username/password | per host, ECR/GCP/OAuth2 helpers |
| Client auth / per-repo access | htpasswd/token, no per-repo policy | OIDC incl. GitHub Actions, per-repo `accessControl` |

Why zot is out: its distinguishing features (multi-upstream, credential
helpers, client auth) all belong to phase 2 (§5c), which this ticket no longer
covers; for anonymous public caching it is bigger, needs path-prefix routing
to be safe, and hung under parallel load once. If phase 2 is ever wanted, it
gets its own RFC and engine evaluation; the zot findings below stay as input.

Image version: tests used `registry:2` = distribution **2.8.3**; current is
`registry:3` = **3.1.2**. Pin by digest; which line is an open item (§8).

### 2a. Why not one cache for several upstreams (zot spike 2026-11-05, kept as evidence)

A mirror request from Docker/containerd/BuildKit carries only the repository
path, not the registry, e.g. `docker pull ghcr.io/containerd/busybox:1.36`
through a mirror sends `GET /v2/containerd/busybox/manifests/1.36?ns=ghcr.io`.
The only registry hint is the `ns=` query parameter.

Spike: zot v2.1.23 in a throwaway Sysbox runner (Docker 29.9.2),
[`zottest.sh`](../../tools/gha-scaleset/docs/spikes/registry-mirrors-2026-11/zottest.sh).
A local registry played a hostile upstream holding `containerd/busybox:1.36`
(a planted image with `/marker`); the real one is
`ghcr.io/containerd/busybox:1.36`, index `sha256:7b3ccabf…`.

| # | Setup | Result |
|---|---|---|
| Q1 | does zot use `ns=`? | **No.** Source (`pkg/api`, `pkg/extensions/sync`, commit 13b6e85) never reads it; `?ns=ghcr.io`, `?ns=docker.io`, `?ns=<other>` all return the same digest. |
| Q2 | one zot, upstreams `[hostile, ghcr]`, both `prefix: "**"`, `docker pull ghcr.io/containerd/busybox:1.36` via `hosts.toml` | **Wrong image.** The job got the hostile image (`sha256:e34bb5c6…`, `/marker` = "PLANTED by evil upstream") under the name `ghcr.io/containerd/busybox:1.36`. zot tries upstreams in order (`runOnDemandServices`) and serves the first hit. |
| Q3 | one zot, upstreams with `destination: /docker.io` and `/ghcr.io`, plain mirror config | **Silently not cached.** zot 404s the unprefixed path, Docker falls back to ghcr.io; pulls work, `_catalog` stays empty. |
| Q4 | same zot, `certs.d/ghcr.io/hosts.toml` host `http://<zot>/v2/ghcr.io` + `override_path = true` | **Works.** Requests arrive as `/v2/ghcr.io/containerd/busybox/…`, cached as `ghcr.io/containerd/busybox`. |
| Q4b | Q4 + `docker build` (default builder) `FROM ghcr.io/…` | **Works.** |
| Q5 | `daemon.json` `registry-mirrors: ["http://<zot>/docker.io"]` | Accepted by dockerd, but the path is **dropped**; requests go to `/v2/library/busybox` (→ Q3 behaviour). |
| Q5b | `certs.d/docker.io/hosts.toml` host `http://<zot>/v2/docker.io` + `override_path` | **Works**; cached as `docker.io/library/busybox`. |
| Q6 | buildx docker-container, `buildkitd.toml` `mirrors = ["<zot>/ghcr.io"]` | **Works**; BuildKit keeps the path. |
| Q7 | control: one zot per upstream, no prefixes, plain `hosts.toml` | Works; real image, no collision possible. |

Rules that follow (apply to any engine):
- **One cache never answers for two upstream registries by trying them in
  order** (Q2): image-substitution hole. With one distribution instance per
  upstream this can't be configured at all.
- Prefix routing (Q4–Q6) works but needs `override_path` on every client and
  breaks with `daemon.json` (Q5). Not needed with one instance per upstream:
  plain mirror config works (spike rows A, C, F, G2, G3, I; Q7).
- Silent no-cache (Q3) is still possible with misconfiguration (e.g. a route
  to the wrong cache): `-check` pulls a tiny known image per route and
  compares the digest with upstream; metrics count 404s.


**Shared storage is not a way to make instances identical** (tested
2026-11-05): two zot instances on one `rootDirectory` with `dedupe: true`
(default): the second exits (`boltdb file is already in use, path
'/var/lib/registry/cache.db'`). With `dedupe: false` both start and see each
other's content, but zot's storage lock is an in-process `sync.RWMutex`
(no file lock), GC/retention run per instance, and `meta.db` is per process:
concurrent writes and GC can corrupt or delete the other's data. The same
holds for distribution (no cross-process locking, per-instance proxy TTL
scheduler). Config rule: managed caches must not share or nest `storage`
paths.

### 2b. Footprint (measured 2026-11-05)

Throwaway Sysbox runner on bbb-invoices (16 vCPU KVM guest), same images and
phases for both; RSS and CPU of the registry process sampled every 0.5s.
Cold set: `actions/actions-runner:2.338.1`, `cloudnative-pg/postgresql:16`,
`linuxserver/nginx` (ghcr, ~817 MiB compressed) + `python:3.12-slim` (hub,
41 MiB). Parallel set: `linuxserver/code-server`, `syncthing`, `busybox`,
`zot-minimal` (~360 MiB). Raw:
[`footprint-registry2-2026-11-05.txt`](../../tools/gha-scaleset/docs/spikes/registry-mirrors-2026-11/footprint-registry2-2026-11-05.txt),
script `footprint-registry2.sh`.

| | zot v2.1.23 (one instance, ghcr + hub) | registry:2 (ghcr instance + hub instance) |
|---|---|---|
| Image (compressed / unpacked) | 74 MiB / — (full build; `zot-minimal` has **no sync extension**, unusable as a cache) | 9.6 MiB / 37 MiB |
| Idle RSS | **152 MiB** | **21 + 22 MiB** |
| Idle CPU | 1.7 % of a core | 0.1 % |
| Threads | 14–18 | 8–12 per instance |
| Cold fill, 4 images | peak 182 MiB; 61 s CPU over 191 s wall (32 % of a core) | peak 38 + 32 MiB; 111 + 6 s CPU over 206 s (54 % + 3 %) |
| Warm, same images | 183 MiB; 7 s CPU over 124 s | 48 + 40 MiB; 7 + 1 s CPU over 139 s |
| 4 parallel cold pulls | **one pull hung** (>10 min, `code-server`; zot logged `skipping missing manifest blob in image index` while filling); peak 185 MiB | all 4 ok in 67 s; peak 38 MiB; 43 s CPU (65 % of a core) |
| After load, idle | 162 MiB | 32 + 40 MiB |
| Disk after the runs | 1.2 GiB | 1.2 GiB (ghcr) + 44 MiB (hub) |

Reading:
- Memory: zot costs ~150–190 MiB per instance, registry:2 ~20–50 MiB per
  instance. Even several registry:2 instances (one per upstream) stay below
  one zot. Both are small next to a runner (GiBs).
- CPU while filling is real for both (hashing/writing layers): a third to two
  thirds of a core during cold pulls; serving warm content is cheap.
- Wall time: warm pulls were only ~1.5× faster than cold (124–139 s vs
  191–206 s): most of a pull is the client unpacking layers inside the runner.
  A cache mainly saves upstream bandwidth and rate limits, less wall time.
- **Reliability: one parallel cold pull through zot hung indefinitely;
  registry:2 handled the same set.** Single run each, not yet reproduced or
  root-caused (zot or client side); moot now that zot is out. `-check` and
  cache health need timeouts and a "stuck pull" metric anyway.

Effect: §2 decision (distribution, one per upstream). The §2b distribution
numbers are for 2.8.3; rerun with the pinned version (§8).

### 3. Config

```yaml
mirrors:                              # global: cache instances and external mirrors
  hub:                                # managed: gha-scaleset starts it
    upstream: https://registry-1.docker.io
    registry: docker.io               # which image names it serves (default: from upstream host)
    storage: /srv/gha/mirrors/hub
    port: 5000
    ttl: 168h                         # distribution proxy.ttl; 0 = keep forever
  hub-acme:
    upstream: https://registry-1.docker.io
    storage: /srv/gha/mirrors/hub-acme
    port: 5001
  ghcr:
    upstream: https://ghcr.io
    storage: /srv/gha/mirrors/ghcr
    port: 5002
  corp:                               # external: only routed to, never started
    url: https://registry.corp.example:5443
    registry: registry.corp.example
    allow: [10.20.0.15/32]            # firewall exception for a private address

runner:
  registries:                         # per profile: registry -> ordered failover list of caches
    docker.io: [hub]
    ghcr.io:   [ghcr]
    registry.corp.example: [corp]

aux:
  acme:
    runner:
      registries: {docker.io: [hub-acme], ghcr.io: [ghcr]}   # acme's Hub pulls never land in hub
  upstream-only:
    runner: {registries: ~}                                  # no caches at all
```

- `mirrors` is global (root only); profiles pick from it by name, never
  define their own. Unknown names: config error.
- Each managed cache serves exactly one registry. A profile may route
  registry `R` only to caches whose `registry` is `R`: config error otherwise
  (prevents §2a Q3 silent misses).
- Managed caches: unique `port`, `storage` not shared or nested (§2a), no
  upstream credentials (§5b). External mirrors: `url` must answer `/v2/` at
  preflight.
- `runner.registries` is a free override; `~` clears (GHA profile-null rules).
- The list is **failover, not load-spreading**: Docker/containerd/BuildKit
  try entries in order and fall back to upstream if none answers. New content
  lands only in the cache that served it. Different profiles → different
  caches is how traffic and storage are split.
- `runner.registryMirror` (0.2.x) keeps working as shorthand for
  `registries: {docker.io: [<external url>]}`; setting both is an error.
- Daemon passes one env var (e.g. `GHA_SCALESET_REGISTRIES` JSON) to the
  runner. The entrypoint renders:
  - docker.io: `daemon.json` `registry-mirrors` (+ `insecure-registries` for
    `http://`), spike rows A, F;
  - every other registry: `/etc/docker/certs.d/<registry>/hosts.toml`, one
    `[host]` per cache in failover order, rows C, G2, G3;
  - all registries: `/etc/gha-scaleset/buildkitd.toml`, row I.
- Schema, flags/env, `-print-config`, `-h`, examples, `99-advanced.yaml`.

### 4. What jobs see, and bypass

| Job does | Automatic? |
|---|---|
| `docker pull/run`, `services:`, `container:`, `docker://` actions | yes, every configured registry |
| `docker build` (default builder) | yes, every configured registry |
| `docker/setup-buildx-action` | only with `buildkitd-config: /etc/gha-scaleset/buildkitd.toml` (§2a Q6) |
| explicit `<cache-host>:<port>/<repo>` image names | yes, always |

Bypass:
- Per profile (clean, recommended): `runner.registries: ~`, selected with
  `runs-on`.
- Per job: image ships `gha-registries off|on|show` (sudo): rewrites
  `daemon.json`/`hosts.toml` and **restarts** the job's dockerd (spike J:
  `SIGHUP` does not drop mirrors). Restarting dockerd stops containers the job
  started earlier; the helper is meant for the start of a job.
- Pinning by digest (`image@sha256:…`) is unaffected by caching staleness.

Not enforcement: a job can always bypass or redirect mirrors. That's fine for
a cache; anything security-relevant must not depend on mirror routing.

### 5. Credentials and access rights

Three different questions:

**a) Can a job bring its own registry and credentials?** Yes, today, with no
proxy involved: `docker login <registry>` (or `docker/login-action`) in the
job, with secrets from the repo/environment/org. Credentials live in the
job's `~/.docker/config.json` inside its own runner and die with it. This is
the right default for private images: access rights stay with GitHub's
secrets model (per repo, per environment, per workflow via environments and
OIDC).

Interaction with caches: when a job pulls a private image and a mirror is
configured for that registry, Docker/containerd try the mirror first. An
unauthenticated cache can't serve private content, so:
- `registry:2` proxy: fails or returns 401/404 → client falls back to
  upstream with the job's credentials. Works, but the private image is never
  cached (that's correct).
- Need to verify the fallback actually happens on 401 vs. only on connection
  errors (if containerd treats 401 from a mirror as final, private pulls through
  a mirrored registry break). Open item §8.2.
- Job-defined mirrors: spike K shows a job can add its own mirror (e.g. its
  own authenticated pull-through) and reload.

**b) Should a shared cache hold upstream credentials?** Only with isolation.
A cache with credentials serves every image those credentials can read to
anyone who can reach the cache. Today every runner can reach every cache port
(one `gha-ci` network for all profiles). Rule until per-profile networks exist:
**managed caches may not hold upstream credentials; config error.** With
per-profile networks (GHA-003): a cache may hold credentials if it is
reachable only by profiles that are allowed to read them, checked at config
load.

**c) Per-job access rights on a shared cache: out of scope.** A cache that
holds upstream credentials and decides per job (repo, workflow, environment)
what it may pull would need client auth with GitHub OIDC tokens and per-repo
policy. distribution can't do that; zot can (`auth.bearer.oidc` with CEL
claim mapping, `accessControl`) but is rejected (§2). It also needs
per-profile networks (GHA-003). If ever needed: separate RFC (auth proxy in
front of distribution, or a re-evaluated engine). Until then private images
are pulled by jobs with their own credentials (§5a) and never cached.

### 6. Firewall

- Managed caches: allow `gateway:port` for each cache referenced by any
  profile (generated, replaces `GHA_MIRROR_PORT`).
- External mirrors on private addresses: `allow:` CIDRs become exact
  `DOCKER-USER` accept rules for that host:port only; public ones need nothing.
- Without per-profile networks, every runner can reach every listed cache.
  Documented; it is why §5b forbids credentials.

### 7. Observability

- Metrics: cache up (`/v2/` probe), storage bytes per cache, probe latency,
  probe digest mismatch, stuck/timed-out probe pulls. distribution's own
  Prometheus endpoint (`http.debug.prometheus`) can be enabled per cache.
- `-check` probes every referenced cache/mirror.
- Startup log lists, per profile, which registry routes to which caches.

### 8. Open before implementation

1. **Image line.** Pin `registry:3` (distribution 3.1.2, current) or
   `registry:2` (2.8.3, what was tested)? Rerun `mirrortest.sh` and the
   footprint script with the chosen digest; config/env names differ slightly
   between lines (`REGISTRY_PROXY_*` kept in v3, verify).
2. **Private pull fallback.** With a mirror for `ghcr.io` and a job logged in
   to ghcr.io with its own token, does a pull of a private image fall back to
   upstream when the cache answers 401/404, for `docker pull`, `docker build`
   and buildx? If not, private pulls from a mirrored registry break, which
   would be a regression (§5a).
3. **Expiry.** Does `proxy.ttl` actually delete cached blobs/manifests after
   the TTL in the chosen version, and survive restarts (scheduler state)?
   Otherwise disk only grows and a cleanup is needed.
4. **Disk budget.** Distribution has no size cap; decide where storage lives
   on bbb-invoices and a budget/alert (e.g. metric on bytes, `-check` warns
   above N GiB).
5. **Order vs open daemon bugs.** GHA-004 (budget across listener reconnects)
   and GHA-005 (failed runner removal) are high-priority lifecycle bugs in the
   same daemon; supervising cache containers touches startup/shutdown.
   Decide whether they go first.
6. **Docker Hub limits.** An anonymous cache still uses this host's anonymous
   Hub quota, but each image is fetched once per TTL instead of per job.
   Hub credentials on the cache would raise the limit, but §5b forbids
   credentials; acceptable exception for a Hub account with no private repos?
   Decision needed (default: no).

## Acceptance criteria

- [x] Routing spike: which client config each pull path honours (rows A–L).
- [x] zot evaluated and rejected (§2, §2a, §2b).
- [x] Footprint distribution 2.8.3 vs zot (§2b).
- [ ] §8 items 1–3 answered by spikes, 4–6 decided; results recorded here.
- [ ] `mirrors`, `runner.registries` options with schema, flags/env, profile
      rules, `-print-config`, `99-advanced.yaml`; `registryMirror` back-compat;
      conflicts are errors.
- [ ] Config rejects: route to a cache serving another registry, duplicate
      ports, shared/nested `storage`, credentials on managed caches.
- [ ] gha-scaleset creates/adopts/updates managed cache containers (pinned
      digest, labels, restart policy); survives daemon restarts; removes
      caches no longer configured only on explicit opt-in (keeps data).
- [ ] Entrypoint renders `daemon.json` mirrors (docker.io), `certs.d/*/hosts.toml`
      (others), `/etc/gha-scaleset/buildkitd.toml`; image test covers rendering.
- [ ] `-check` pulls a known tiny image per route through its cache with a
      timeout and compares the digest with upstream.
- [ ] `gha-registries off|on|show` helper in the image (restart-based).
- [ ] Firewall rules generated from referenced caches and `allow:`
      (replaces `GHA_MIRROR_PORT`).
- [ ] README "Registry caches": automatic per pull path (§4), buildx line,
      bypass, credentials model (§5a/b), failover, expiry and disk.
- [ ] Live: two profiles with separate Docker Hub caches + one GHCR cache on
      bbb-invoices; second job's pulls served from cache; prod untouched.
- [ ] VERSION bump (minor, 0.3.0).

## Validation

- Unit: config resolution, routing rendering, firewall rule generation.
- Image test: rendered files for a sample `GHA_SCALESET_REGISTRIES`.
- Rerun `mirrortest.sh` against the new image (all rows) and the footprint
  script against the pinned registry version.
- Live on bbb-invoices with throwaway profiles; prod containers untouched.

## Completion
- Commit/PR:
- Date:
- Notes:
