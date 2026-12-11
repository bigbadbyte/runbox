# adapters/ci — the generic CI layer

This Go module holds what every CI system's adapter shares (RFC 002,
[rfc/on_hold/002-generic-ci-layer.md](../../rfc/on_hold/002-generic-ci-layer.md)). It imports nothing
from GitHub or from `adapters/gha`; `ci/deps_test.go` enforces that.

| Package | What it does |
|---|---|
| `ci` | The driver contract: `Driver`, `Pool`, `Handler`, neutral `Job`/`Event` types, the driver registry (`Register`, `Get`, `Names`). `ci/citest`: the shared `Pool` contract suite every driver's tests run (`citest.Run`; `RunChecks` for drivers whose `Register` needs a running session). |
| `driver/runbox` | Driver `runbox` (RFC 005): pools of sandboxes for runs queued on a runbox server. `url` = the server, `token` = a token with scope `pools:run`; each `Register` gets a single-use runner token, and the runner image (contract `runbox/v1`) runs `runbox worker -once -runner <r>` with `RUNBOX_SERVER`/`RUNBOX_TOKEN`/`RUNBOX_NAME`. Runners register with the profile's `runner.resources.max` as their capacity, and demand counts only runs that fit it (`ci.PoolSpec.Capacity`). |
| `profile` | `Profile`: the names a CI system's binary shows its users. `profile.GitHub` is the built-in. |
| `instance` | Host-wide names of one install (`-instance <name>`): slices, chains, network, user ids, dirs. |
| `netfw`, `hostnet` | Runner network firewall rules; host network detection. |
| `hostsvc` | Registry cache and DNS forwarder clients, stats and listen announcements. |
| `resources`, `slices` | cgroup v2 readings; systemd runner slices. |
| `stage`, `diskimg`, `clonevol`, `runtime` | Volume staging mounts, disk images, cloned volumes, runtime capabilities. |
| `configuration`, `configuration/git` | Config document sources (file, git) and reload plumbing. |
| `config` | The daemon's config: keys, file/env/flags, aux profiles, schema, help, `-print-config`, reload classes. A driver's own keys come from its `ci.Configurable`. Its tests use gha-scaleset's documents with `testutil.AppDriver`; `adapters/gha/configtest` runs the shipped files against the real GitHub driver. |
| `scaler` | Runner count from CI demand, idle timeout, revoke, adoption after a restart. |
| `jobvol`, `rundisk`, `clonemgr` | Per-job volumes, capped runner disks, the root side of cloned volumes (root tests: `scripts/test-root.sh`). |
| `app` | Hub profile/client for runners, session loop with backoff, tick loop, runtimes (`app/runtime.go`), host services. Tests use `engine/docker` (`replace ../../engine/docker`). |
| `metrics` | Prometheus series (namespace set by the binary); `/metrics`, `/healthz`, `/readyz`; goldens in `metrics/testdata`. |
| `netsetup`, `netsetup/dockernet` | `-setup-network`: adopt/create the runner network, install the firewall. |
| `privdrop`, `privhelper` | Privilege drop for `user:`; the root parent's service for the dropped child (per-job volumes, runner disks, cloned volumes). |
| `testutil` | Shared fakes for tests: clone backend, mounter, stand-in CI drivers (`TokenDriver` owns `token`; `AppDriver` has the GitHub driver's keys and checks), gha-scaleset's runtimes (`RegisterGHARuntimes`). |

All generic packages live here. `adapters/gha` holds only `cmd/sandbox-adapter-gha`, the GitHub
driver (`driver/github`), the shipped files (schema, examples, deploy) and `configtest`.

## Driver contract

A driver registers itself in `init()` with `ci.Register`. A profile's `driver:` key picks it by
name, and the daemon opens its pool with `Driver.Open(ctx, PoolSpec)`.

- `Pool.Run` delivers demand and job events to the scaler's `Handler`.
- `Pool.Register` issues one single-use registration per runner; `Revoke` removes one that
  never took a job.
- `Accept` claims offered jobs; drivers without a claim step return nil.
- Optional: `CapacityAdvertiser` on the handler, and `RefFacts` on the pool for refresh rules
  on git refs.
- Optional: `Configurable` (`ci/config.go`) for config keys the driver owns (GitHub: `app.*`,
  `token`). The config package adds them to its key table after the scale-set keys (flags,
  env, schema, help, `-print-config`; the YAML paths stay top level) and calls `Finalize`
  (e.g. read a key file; `read` is nil in registry cache mode), `Validate` and `Credentials`
  for profiles of that driver. A `File` key is a root-only secret file handed to the
  unprivileged daemon. `ci.Watch` lets config pick up drivers whatever the init order.

## Profile

| Field | GitHub (`profile.GitHub`) | Meaning |
|---|---|---|
| `Binary` | `sandbox-adapter-gha` | the binary's name |
| `MetricNS` | `gha_scaleset` | namespace of every metric |
| `EnvPrefix` | `GHA_SCALESET_` | `<prefix><KEY>` env names, also `JOB_MOUNTS`, `CONFIG_DOC`, `INSTANCE` |
| `LabelPrefix` | `io.bbb.gha-scaleset.` | image labels `<prefix>contract`, `runtimes`, `runner-version` |
| `PhasesFile` | `/run/gha-phases` | where the runner image writes its phase marks |
| `NamePrefix` | `gha-` | runner name default `<prefix><profile>-` |
| `DefaultDriver` | `github` | default `driver:` |

`Validate` checks each field's shape. GitHub's values must never change: golden tests in
`adapters/gha` pin them.

## Image contract

A runner image declares `<LabelPrefix>contract=<driver contract>`, for example
`io.bbb.gha-scaleset.contract=github/v1`. A missing label is accepted (gha-scaleset parity); a
different value is refused. `<LabelPrefix>runtimes` lists the runtimes the image supports. The
image writes `<mark> <unix seconds>` lines (`job_claim`, `runner_start`) to `PhasesFile`.
A non-GitHub profile documents its own contract value next to its driver.

`ci.ImageContract.Init` is the runner's init argv inside the image (the container entrypoint
the daemon starts). nil keeps the gha-runner image's own (`app.RunnerInit`: tini, then
`gha-entrypoint`), so GitHub profiles start exactly as before. The `runbox` driver's is
`/usr/local/bin/runbox worker -once -runner local -workdir /tmp`: a `runbox/v1` image ships the
`runbox` binary at that path.
