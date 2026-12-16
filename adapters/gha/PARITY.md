# Parity with gha-scaleset 0.23.0

The adapter replaces gha-scaleset only when every row below is **done** (QUESTIONS Q13:
production uses all of them; nothing may degrade). Keys, names and defaults are
gha-scaleset's. Reference: `tools/gha-scaleset` at lib-devops `main` @
`31d12c4f194880cbd8658ba946c9cdb7c9313594` (tag `gha-scaleset-v0.23.0` plus two docs-only commits).

The config package is gha-scaleset's, ported verbatim, so every key below already parses,
validates and has its env/flag form. A **todo** key is refused at load unless it is at its
default (`config.CheckPorted`, or the runtime capabilities in `../ci/app/runtime.go`): fail closed.

Status: **done**, **todo** (planned design noted), **service** (read by the host services,
`sandbox-adapter-gha dns` / `registry-cache`, ported from runbox 1.0 in RFC 012; gha-scaleset's
`gha-dns` / `gha-registry-cache` read the same keys).

## Config keys (99)

| Key(s) | Status | Notes / plan |
|---|---|---|
| `url`, `name`, `labels`, `runnerGroup`, `minRunners`, `maxRunners` | done | |
| `app.clientID`, `app.installationID`, `app.privateKeyFile` | done | |
| `app.privateKey`, `token`; env `GHA_SCALESET_*`, flags `--<key>` | done | |
| `driver` | done | only `github` is registered |
| `logLevel`, `logFormat` | done | |
| `user` | done | `privdrop` (ported): started as root, the root phase runs in-process, then the adapter re-runs itself as `user` with **no** capability; the root parent serves per-job volume operations over a socket pair (`privhelper`, validated requests only). Unreachable binary refused; state dir chowned; root-only files handed over. With config reload the root parent owns the document source and its secret: it resolves every change, writes the child a copy (`<state>/config-document.yaml`, created `O_EXCL|O_NOFOLLOW`, chowned by handle) and SIGHUPs it, or SIGTERMs it for a restart-class change (exit 75, systemd restarts) |
| `config.interval`, `config.timeout`, `config.src.*` | done | gha-scaleset rfc GHA-029: library vendored as `configuration/` (+ `configuration/git`). Document = `-config` or `config.src` (git, mirrored to `-config`, fetched before the config is read; mirror used when the remote is down). Reload on the interval and SIGHUP: effective tree (`config.Resolved.Tree`, secrets hashed) diffed and classed per key. Live: `global.*`, `logLevel`, `runner.image`/`imageAuth` (pulled and contract-checked first), scaler values, clone `image.size` (grown online). Profile class: that profile restarts (runners kept, re-adopted). Added profile: started (hub profile + client, adopted); removed: stopped, scale set deleted once its runners are gone. Restart class or a changed root phase (`rootShape`): graceful exit 75 (`cmd/supervisor.go`, `reload*.go`, `parentwatch.go`) |
| `metrics.listen` | done | |
| `metrics.legacyNames` (runbox 1.0) | done | `metrics.Options.AlsoNamespace`: every `runbox_*` family also as `gha_scaleset_*` under `-instance runbox1` (default on there, as in 1.0); no effect elsewhere |
| `metrics.runLabels`, `exemplars`, `nativeHistograms`, `perRun.*` | done | `metrics` (ported): segments `runners`, `per_run` (persisted to `<state>/per-run-metrics.json`), `clonevol` |
| `network.allow` | done | `-setup-network` |
| `host.capacity.{cpus,memoryMB}`, `host.reserve.{cpus,memoryMB}` | done | |
| `host.capacity.diskMB`, `host.reserve.diskMB` | done | `app.HostCapacity`: free space of the state dir, else `/var/lib/docker`, else `/` (gha-scaleset's order), minus the reserve; hub `Ledger.DiskMB` |
| `limits.cpus`, `limits.memoryMB` | done | `slices` (verbatim): `gha-runners.slice` + `gha-runners-<profile>.slice`, written by `-setup-network` (root), also with a min (protection); runners get `sandbox.Limits.Parent` (`limits.parent`, Docker `CgroupParent`) |
| `runner.image`, `runner.network`, `runner.namePrefix`, `runner.registries`, `runner.dns.*` | done | |
| `runner.resources.max.{cpus,memoryMB,pids}` | done | |
| `runner.resources.max.diskMB`, `min.diskMB` | done | `rundisk`: ext4 image per runner (`diskimg`, ported) at `<state>/disks/<runner>.img`, bound at `/var/lib/docker` and `/home/runner/_work`; admission books `min.diskMB`. Differs from gha-scaleset in where the root work runs: with `user:` the root helper does the loop mounts (`disk.*` ops), the dropped process keeps no capability (gha-scaleset keeps CAP_SYS_ADMIN in it). `TestLiveDisk` passed as root in a throwaway container |
| `runner.resources.max.io{Read,Write}{MBps,IOPS}` | done | `sandbox.Limits.IO` (feature `limits.io`): Docker blkio throttles on the whole disk of `/var/lib/docker`, or of the state dir holding the disk images when the disk is capped |
| `runner.resources.min.{cpus,memoryMB}`, `advertise` | done | admission; floors (cpu.weight, memory.low, BFQ io weight) via `sandbox.Limits` |
| `runner.timeouts.{idle,lifetime,job,start,stop}` | done | |
| `runner.timeouts.admission` | done | scaler: warn + `admission_overdue_total` once per wait (nothing evicted) |
| `runner.priority` | done | `app.Ledger` (gha-scaleset scaler.Ledger, ported): a profile refused for room queues a claim (priority, then first come); later starts of other profiles that would starve it wait; `scaler.Options.Withdraw` drops the claim at target or shutdown |
| `runner.registryMirror` | done | `DOCKERD_REGISTRY_MIRROR`; gateway port opened; unreachable private mirror refused by `-setup-network` |
| `runner.imageAuth.{username,password,passwordFile}` | done | `engine.Options.ImageAuth` (module `engine.AuthPuller`); default image only, never reaches a runner |
| runners may use sudo (no `no-new-privileges`, as gha-scaleset) | done | module `engine.Options.PrivilegeGain` |
| `runner.runtime`, `runner.allowedRuntimes`: sysbox-runc, runc | done | `app.Runtimes`: sysbox-runc → module `sysbox`; runc → module `confined` (gha-scaleset's Confined variant, env `GHA_RUNNER_CONFINED=1`, no per-job volumes). Image labels `contract`/`runtimes` checked at start; "NOT isolated" warning; running runners of the other runtime are adopted (`hub.Profile.Adopts`) |
| `runner.runtime: auto`, `runner.runtimePrecedence` (runbox only, RFC 011) | done | boot probe of the runtimes the profiles need (`config.Resolved.ApplyRuntimes`, `backends.go` `prober`); `auto` = first available allowed runtime of the precedence list; explicit unavailable runtimes fail the start with a probe report; `-check-runtimes` |
| `runner.jobImages`, `runbox -runner hub -config` (runbox only, RFC 011) | done | the same config.yaml drives runbox's hub runner (`adapters/ci/hubrunner`, `config.ResolveLocal`: no driver/url/credentials); CI runners ignore `runner.jobImages` |
| `runner.runtime: host` | partial | module backend `libs/sandbox/hostrun` (QUESTIONS Q16): runner = systemd unit `gha-host-runner-*` in its own namespaces over an overlay of the unpacked runner image, network from a holder container; `app/host.go` registers it (caps as gha-scaleset's, no per-job volumes, disk cap or IO limits); this binary is the sandbox helper (`host-runner-sandbox`); dropped child: root parent serves `host.*` ops (`privhelper.HostPolicy`: own prefix, unit prefix, configured slices, sticky key; binds only configured volumes, staging mounts, slot trees). `hostrun.TestLiveSandbox` passed as root in a throwaway runc container (real unpack, overlay, two-stage helper, pivot, caps dropped, cleanup; unit started without systemd). Todo: a real runner under systemd on a host |
| `runner.sandbox.{tmpMB,tmpNoexec,shmMB,readOnly}` | done | `sandbox.FS` (features `fs.tmpfs`, `fs.shm`, `fs.readonly`); checked live under sysbox |
| `runner.sandbox.host.{dir,runMB,userns}` | done | `app.HostOptionsOf`; `userns`: gha-scaleset's id block `gha-host-runners:1879048192:4194304` (`app.HostUsernsBlock`, slots under `<dir>/userns`), checked at preflight; confinement reported as userns |
| `runner.sticky.enabled` | done | module `Spec.Keep` (`app.Keep`, KeepPrefix `gha-sticky`): root committed on removal to `gha-sticky/gha.default_<scale set>:latest`, Docker data in volume `gha-sticky-gha.default_<scale set>-docker` (none with the disk cap); stale base resets; scaler `ResetKept` after a failed create, start timeout or job timeout; removal attempt ≥ 10m (`app.RemoveTimeout`); live-checked (`TestLiveKeep`, runc and host sysbox). Names carry the owner `gha.`, so gha-scaleset's kept state isn't reused: the first sticky runner after the switch starts fresh (QUESTIONS Q15) |
| `volumes.shared`, extra volumes (mode, flags, unsafe) | done | `app.StartMounts`; staging (`stage`) in the root phase, checked by the main process; `RUNNER_SHARED_DIR`; live-checked in sysbox |
| `volumes.repo`, `volumes.workflow` | partial | `jobvol` (ported): per-runner slots `<hostPath>/.slots/<runner>` as module `Receive` mounts, ID-mapped attach on JobStarted (init pid from `hub.Pider`), release when the runner goes, stale slots cleaned after adoption; through `privhelper` when dropped; early attach on the job's `job_claim` (rfc GHA-038: offer book, confirm on start, kill on mismatch or after 2 min; `scaler/early.go`); metrics `volume_attach_total`, `volume_attach_seconds`, `volume_early_attach_total`. Todo: live attach into a real runner (can't run inside sysbox: open_tree ENOSYS) |
| `volumes.<n>.source.clone.*` | done | `clonevol` (ported) under root-side `clonemgr` (pools per uri, managed btrfs image, quotas, staging, promote, swap loop, space gate); through `privhelper` `clone.*` when dropped; the unprivileged side decides promotion (rules + run ref from GitHub, `app/clones.go`); scaler `RunnerVolume` hooks (prepare before the sandbox, result wait, stale cleanup, `QueueReason` "space"); live-checked on a real btrfs image (`clonemgr/live_linux_test.go`). Metrics: `volume_refresh_total` (result, reason), `volume_clone_seconds`, segment `clonevol` (sizes, clones, `fs_*`), carried over `clone.prepare`/`clone.promote`/`clone.stats` when dropped |
| `aux.<name>.*` | done | every profile in one process (`cmd/profiles.go`): own scale set, scaler, hub profile/client/owner (`app.NamesOf`: root `gha`, aux `gha-<id>`), metrics series and runner slice; shared hub, host services, firewall and `app.Admission` (ledger of mins + root `maxRunners` as the global `Budget`). Cloned volumes keyed `<id>.<name>` for aux (pools shared per uri); the root helper routes job volumes/disks by runner name prefix |
| `dns.{upstreams,timeout,attempts,cache.*}` | done (service) | `sandbox-adapter-gha dns` (`../ci/services`, `../ci/dnsfwd`) |
| `dns.{enabled,listen,control,checkInterval}` | done | |
| `registryCache.{enabled,listen,control}` | done | |
| `registryCache.{dir,storage.*,eviction.*,rules,staleOnError,staleMaxAge,upstreamTimeout}` | done (service) | `sandbox-adapter-gha registry-cache` / `registry-cache-storage` (`../ci/services`, `../ci/regcache`) |

## Flags

| Flag | Status |
|---|---|
| `-config`, `-check` | done |
| `-version`, `-print-config`, `-print-schema` | done |
| `-volume-rollback` | done (needs `-profile`; each uri once) |
| `-sticky-reset` | done (needs `-profile`, as gha-scaleset) |
| `-kill-busy-on-exit` | done (`scaler.Options.KillBusyOnExit`) |
| `-delete-scaleset` | done (`ci.Pool.Delete`; skips root phase, drop and metrics as gha-scaleset; needs `-profile`) |
| `-profile` | done |
| `-setup-network` | adapter-only (gha-scaleset does this in its root phase) |

## Metrics (`gha_scaleset_*`)

Done: `build_info`, `desired_runners`, `runners`, `min_runners`, `max_runners`, `listener_up`,
`runners_pending_removal`, `advertised_capacity`, `runners_{started,removed}_total`,
`runner_{start,remove}_failures_total`, `jobs_{started,completed}_total`, `dns_firewall_ok`,
`admission_overdue_total`, `global_max_runners`, `global_runners`, `config_reloads_total`;
admission (`admission_deferred_total`, `admission_wait_seconds`, `global_cap_deferrals_total`,
`queue_length`, `host_{allocatable,booked}`, `profile_restarts_total`); jobs (`jobs_acquired_total`,
`job_duration_seconds`, `job_queue_seconds`, `runner_startup_seconds`); prep phases
(`runner_prep_seconds`, `runner_prep_phase_seconds`, from `/run/gha-phases`); `runner_image_info`,
`runtime_info`; `metrics.exemplars`, `metrics.nativeHistograms`, `metrics.runLabels`.

Segments (`/metrics?segments=a,b`; none = all; unknown = 400), as gha-scaleset:
- `core`: the above; `go`: Go and process metrics.
- `runners`: per-runner resources (`runner_*`: cpu, throttled, cpu limit, memory, peak, limit,
  oom, io, network, pressure, disk used every 60s), `runner_job_info`, nested containers, and the
  per-job summaries taken when a runner is removed (`job_*`: cpu, container cpu/memory peak,
  memory peak, io, network, disk). Cgroup v2 and `/proc` are read directly; the root-only
  reads (`/var/lib/docker` disk usage, nested containers under the runner's Docker data) go
  through the root helper's `res.disk` / `res.nested` when dropped (only containers named
  engine prefix + owner + `.` + a runner name).
- `per_run`: `run_job_*` with `metrics.perRun.enabled` (ttl, maxRuns; persisted in the state dir).
- `clonevol`: cloned volume pools (`volume_base_bytes`, `base_age_seconds`, `clone_bytes`,
  `fs_{used,free,level}_bytes`, `fs_below`, limits); per profile in `core`:
  `volume_refresh_total{volume,result,reason}`, `volume_clone_seconds`.
- `registry_cache` (`registry_cache_*`, with `registryCache.enabled`) and `dns` (`dns_*`, with
  `dns.enabled` and a profile on the forwarder): done (ported); read from the services' control
  socket `GET /stats` on each scrape, `*_up 0` while a service doesn't answer.

Names, help texts and labels are gha-scaleset's verbatim: `../ci/metrics/testdata/*.golden` pins them, and
they were checked against the reference's descs. Flags, env names and `-print-config` are pinned the same
way (`configtest/testdata/`).

## Order

1. Config shape (done: verbatim config, `max.*`, logging, `driver`, inline secrets + env,
   one-shot flags, `runner.registryMirror`, `runner.imageAuth`).
2. Module abilities (done: floors, tmpfs `/tmp`, shm size, read-only paths, IO limits, cgroup
   parent, so `runner.sandbox.*`, `max.io*`, `limits.*`). Mount propagation (job slots, rslave)
   moves to step 4, where the job slots need it.
3. Metrics: jobs/admission, prep phases, per-runner and per-job resources, per-run, clones (done).
4. Volumes: start volumes + staging (done), then job volumes (slots, ID-mapped attach, early attach) (done).
5. Capped disk (done), cloned volumes (done), sticky runners (done).
6. Runtimes (`runc`, `host`) (done), multi-profile (done), privilege model (`user`) (done), config reload/source (done).

## Target runtimes

gha-scaleset's runtimes and what each can do (generated by the config tests from the test
registration, which carries gha-scaleset's capabilities; `UPDATE_README=1 go test ./configtest -run Readme`).
The adapter registers a runtime only with what it has ported.

<!-- runtimes:begin -->
| Capability | `host` | `runc` | `sysbox-runc` |
|---|---|---|---|
| Isolation | process | container | container+userns |
| Nested Docker (own `dockerd`) | yes | yes | yes |
| Nested namespaces in jobs (bwrap) | yes | yes | **no** |
| `volumes.repo`, `volumes.workflow` (per-job) | **no** | **no** | yes |
| `volumes.shared`, extra volumes | yes | yes | yes |
| noexec/nosuid/nodev volumes | yes | yes | yes |
| `runner.resources.max.diskMB` | **no** | yes | yes |
| `runner.resources.min` floors | yes | yes | yes |
| `runner.resources.max.io*` | **no** | yes | yes |
| Per-runner resource metrics | yes | yes | yes |
| `runner.sticky` (state kept between jobs) | yes | yes | yes |
| With `user:` | yes (root parent serves runner starts) | yes | yes |
<!-- runtimes:end -->
