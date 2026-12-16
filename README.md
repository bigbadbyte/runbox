# runbox — isolated process runtime

`github.com/bigbadbyte/runbox` runs processes in isolated boxes ("sandboxes") on one Linux host
(Go 1.25). It imports nothing from its users; `deps_test.go` enforces that. It grew inside the
wisp repository (RFC 057/061 there) and moved here; this branch is not released yet. Work is
tracked here: [rfc/](rfc/README.md), [QUESTIONS.md](QUESTIONS.md), [PROGRESS.md](PROGRESS.md).

## Install

On a Docker + sysbox host, from a release (RFC 012; branch pre-releases until the switch):

```sh
curl -fsSL https://github.com/bigbadbyte/runbox/releases/download/<tag>/install.sh |
  sudo sh -s -- --github-url https://github.com/<org> --token-file /path/to/pat [--registry-cache] [--server]
sudo /usr/local/share/runbox/uninstall.sh          # removes it again
```

A runbox 1.0 host upgrades in place (and back) with the release tarball's
`deploy/upgrade-from-1.0.sh`: see [adapters/gha/SWITCH.md](adapters/gha/SWITCH.md).

## Modules

| Module | What |
|---|---|
| `github.com/bigbadbyte/runbox` | the library: core, backends, hub, test kit |
| `github.com/bigbadbyte/runbox/engine/docker` | Docker Engine adapter (own module: Docker deps) |
| `github.com/bigbadbyte/runbox/adapters/gha` | GitHub Actions frontend, `sandbox-adapter-gha` (gha-scaleset's successor; see its README and PARITY.md) |

## Layers

| Layer | Package | State |
|---|---|---|
| Runtime core | `sandbox` | done: `Backend`, `Sandbox`, `Process`, `Spec`, `ProcessSpec`, properties, presets, features, `Registry`, `Select`, `Run` |
| Drivers | `host` (jail), `oci/runc` | done (Phase 1) |
| Teardown | `safefs` | done: `Guard`, mount-table helpers |
| Test kit | `sandboxtest` | done: `Fake` backend, `Contract` suite, `BridgeSeams` |
| Host: profiles, `SandboxJob` v1, admission, quotas, lifetimes, adoption, events | `hub` | done (Phase 2) |
| Engine port + engine driver; sysbox, gVisor, kata, confined runc | `engine`, `backends/*` | done (Phase 3) |
| Docker Engine adapter | `engine/docker` (own module) | done (Phase 3); contract passes live |
| Workflow spec: GitHub Actions syntax + runbox extensions, expressions, JSON Schema | `spec`, `spec/expr`, `spec/inputs` | done (RFC 003) |
| Running workflows: planner, executor, in-box agent, runners, ports | `run/plan`, `run/exec`, `run/agent`, `run/hubrun`, `run/local`, `run/logs`, `run/secrets`, `run/store`, `cmd/runbox-agent` | done (RFC 004) |
| Control plane: queue (priority, concurrency groups, leases), state store, `/api/v1` (SSE event stream), workers (in process or remote) | `control/sched`, `control/store`, `control/api`, `control/ledger`, `control/worker`, `control/server` | RFC 005, RFC 009 done; RFC 007 (more triggers, environments) done |
| Command line: `runbox spec validate\|schema`, `runbox run`, `runbox server start\|token\|key`, `runbox submit\|runs\|logs\|cancel\|rerun`, `runbox workflows push\|list\|show`, `runbox artifacts list\|get`, `runbox vars\|secrets`, `runbox worker` | `cli`, `cmd/runbox` | `spec`: done; `run`: done (RFC 004) |

### Properties and presets (RFC 056)

A backend declares **properties**: what isolation it provides. Configuration asks for properties
or a preset. `Select` returns the first allowed backend that has them all. It never picks a weaker
one; if none qualifies it fails with `ErrIsolationUnavailable`, listing what each backend lacks.

| Property | Plainly |
|---|---|
| `userns` | root inside the box is an ordinary, unprivileged user on the host |
| `tenant_uid_isolation` | each tenant gets its own range of host user ids, so tenants can't touch each other's files |
| `syscall_filter` | a seccomp filter: the kernel refuses system calls the box has no business making |
| `host_kernel_shielded` | the box's system calls don't reach the host kernel directly (gVisor, a VM) |
| `hardware_boundary` | the box is a virtual machine |
| `nested_docker` | a Docker daemon can run inside without privileges |
| `nested_namespaces` | tools like `unshare`/`bwrap` work inside |
| `host_network` | the box may share the host's network |

Presets: `trusted` (nothing), `hardened` (`userns` + `tenant_uid_isolation` + `syscall_filter`,
the default), `untrusted` (hardened + `host_kernel_shielded`), `ci-build` (`userns` +
`nested_docker`).

**Features** are separate from properties: they say which `Spec`/`ProcessSpec` fields a backend
honours (mounts, limits, stdin, …). A spec that uses a field the backend lacks is rejected, with
the field named, instead of being silently ignored.

### Backends

| Backend | Package | Notes |
|---|---|---|
| `jail` | `host` | `unshare` + `pivot_root` into read-only host binds. Every mount step fails closed. Separate stderr, no stdin, supports exec files. Needs root. |
| `runc` | `oci/runc` | Detached OCI bundle on a private tmpfs; image rootfs under a per-sandbox overlay, or read-only host binds. All capabilities dropped, `no_new_privs`, seccomp filter (moby's default profile unless `Config.Seccomp` says otherwise). Needs root and a runtime binary (`runc`, `runsc`, …). |
| `sysbox` | `backends/sysbox` | Container under `sysbox-runc`. No host network: sysbox refuses it (checked live). |
| `gvisor` | `backends/gvisor` | Container under `runsc`. No `userns`: the host-side sentry and gofer run as host root (QUESTIONS.md Q11). |
| `kata` | `backends/kata` | Container under `kata` (one VM each). Preflight needs `/dev/kvm`. |
| `confined` | `backends/confined` | Container under plain `runc`, relaxed so a nested dockerd and `bwrap` work without a user namespace: all capabilities but `SYS_MODULE`/`SYS_RAWIO`/`SYS_BOOT`, seccomp/AppArmor and the `/proc`/`/sys` masks lifted, device cgroup kept, `/var/lib/docker` on its own volume. Protects the host from accidents only: root inside is root on the host (gha-scaleset's `runc`). |
| `hostrun` | `hostrun` | No container: the image unpacked once, a copy-on-write overlay root per sandbox, its init in a systemd unit with fresh mount/pid/uts/ipc/cgroup namespaces (optionally a user namespace from `uidslots`), joined to a tiny engine "holder" container's network. Root work sits behind the `Root` port (`Local`, or a frontend's privileged helper). Linux, root, cgroup v2 and systemd only. Agent mode only (no exec). gha-scaleset's `host` runtime. |

Generated from the drivers, fully configured (runc with uid slots):

<!-- backend-table:begin (generated by TestBackendTableCurrent) -->
| Property / feature | `confined` | `gvisor` | `hostrun` | `jail` | `kata` | `runc` | `sysbox` |
|---|---|---|---|---|---|---|---|
| `hardware_boundary` |  |  |  |  | ✓ |  |  |
| `host_kernel_shielded` |  | ✓ |  |  | ✓ |  |  |
| `host_network` |  |  |  | ✓ |  | ✓ |  |
| `nested_docker` | ✓ |  | ✓ |  | ✓ |  | ✓ |
| `nested_namespaces` | ✓ |  | ✓ | ✓ | ✓ |  |  |
| `syscall_filter` |  | ✓ |  |  | ✓ | ✓ | ✓ |
| `tenant_uid_isolation` |  |  |  |  | ✓ | ✓ |  |
| `userns` |  |  |  |  | ✓ | ✓ | ✓ |
| `feature: dns` | ✓ | ✓ | ✓ |  | ✓ |  | ✓ |
| `feature: exec.files` |  |  |  | ✓ |  |  |  |
| `feature: exec.stderr` | ✓ | ✓ |  | ✓ | ✓ | ✓ | ✓ |
| `feature: exec.stdin` | ✓ | ✓ |  |  | ✓ | ✓ | ✓ |
| `feature: fs.readonly` | ✓ | ✓ | ✓ |  | ✓ |  | ✓ |
| `feature: fs.shm` | ✓ | ✓ | ✓ |  | ✓ |  | ✓ |
| `feature: fs.tmpfs` | ✓ | ✓ | ✓ |  | ✓ |  | ✓ |
| `feature: hosts` | ✓ | ✓ |  |  | ✓ |  | ✓ |
| `feature: idmap` |  |  |  |  |  | ✓ |  |
| `feature: image` | ✓ | ✓ | ✓ |  | ✓ |  | ✓ |
| `feature: image.auth` | ✓ | ✓ |  |  | ✓ |  | ✓ |
| `feature: init` | ✓ | ✓ | ✓ |  | ✓ | ✓ | ✓ |
| `feature: init.image` | ✓ | ✓ |  |  | ✓ |  | ✓ |
| `feature: keep` | ✓ | ✓ | ✓ |  | ✓ |  | ✓ |
| `feature: labels` | ✓ | ✓ | ✓ |  | ✓ |  | ✓ |
| `feature: limits.cpu` | ✓ | ✓ | ✓ |  | ✓ | ✓ | ✓ |
| `feature: limits.floors` | ✓ | ✓ | ✓ |  | ✓ |  | ✓ |
| `feature: limits.io` | ✓ | ✓ |  |  | ✓ |  | ✓ |
| `feature: limits.memory` | ✓ | ✓ | ✓ |  | ✓ | ✓ | ✓ |
| `feature: limits.parent` | ✓ | ✓ | ✓ |  | ✓ |  | ✓ |
| `feature: limits.pids` | ✓ | ✓ | ✓ |  | ✓ | ✓ | ✓ |
| `feature: mounts` | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| `feature: mounts.readonly` | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| `feature: mounts.receive` | ✓ | ✓ | ✓ |  | ✓ |  | ✓ |
| `feature: network.host` |  |  |  | ✓ |  | ✓ |  |
| `feature: network.named` | ✓ | ✓ | ✓ |  | ✓ |  | ✓ |
| `feature: network.none` | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| `feature: network.share` | ✓ | ✓ |  |  | ✓ |  | ✓ |
| `feature: rootfs.dir` |  |  |  |  |  | ✓ |  |
| `feature: rootfs.readonly` | ✓ | ✓ |  |  | ✓ | ✓ | ✓ |
<!-- backend-table:end -->

`jail` has neither `userns` nor `syscall_filter`, so it never satisfies `hardened`; `runc` does
when given uid slots. Regenerate the table with
`SANDBOX_UPDATE_README=1 go test -run TestBackendTableCurrent .` at the repository root.

**Uid slots** (`uidslots`): with a user namespace, root inside a sandbox is an ordinary uid on
the host. Uid slots give each owner (tenant) its own range, so one tenant's files are foreign to
another's processes. `uidslots.DefaultBlock` is 64 ranges of 65536 ids from `0x71000000`,
reserved for `wisp-sandbox`: clear of sysbox (165536+) and gha-scaleset's `gha-host-runners`
(`0x70000000`, 64 × 65536). Add `Block.Line()` (`wisp-sandbox:1895825408:4194304`) to
`/etc/subuid` and `/etc/subgid`; `runc` preflight checks it and that nothing overlaps. A claim
is an `O_EXCL` file under the allocator's directory (flock-serialized, survives restarts); it
stays until `Release`, since the tenant's data stays owned by the range. With slots, runc maps
each owner to its range and gives every writable mount source to it (`chown` to the range's
root, mode 0700, no recursion, symlinks not followed). A source owned by another slot is
refused with `ErrForeign`. Live test `TestUIDSlotsLive`: B cannot read A's `/data`.

**Seccomp** (`seccomp`): a seccomp filter is a kernel list of the system calls a process may
make. `seccomp.Default()` is moby's default profile, embedded (`seccomp/default.json`); refused
calls get `EPERM`. `seccomp.Parse` reads another Docker-format profile, `seccomp.Resolve` turns
it into the OCI `linux.seccomp` section for an architecture, capability set and kernel, as
Docker does. runc resolves it with no capabilities, so `unshare`, `setns`, `mount`, `keyctl`,
`bpf` and `kexec_load` are refused (live test `TestSeccompLive`). A profile that allows
everything drops `syscall_filter`.

### Engine backends (`engine`)

sysbox, gVisor and kata share one driver, `engine.Backend`, over a small **engine port**
(`engine.Engine`: run/inspect/list/stop/remove/wait containers, exec, list runtimes, ensure an
image). A backend package only fixes the runtime name, its properties and extra preflight checks;
the deployment passes `engine.Options` (engine, image, name prefix, hostname, state dir).

- **Nothing privileged can be asked for.** The port's `Container` has no field for privileged
  mode, capabilities, host namespaces (other than the network) or the engine socket.
- **The daemon is shared** (gha-scaleset uses the same one). Every container carries labels
  `io.bbb.sandbox.{managed,owner,name,backend,holder}`; user labels get the prefix
  `io.bbb.sandbox.label.`. The container name is `<prefix><owner>.<name>` and is the sandbox ID.
  `List`, `Adopt`, `Stop` and `Remove` re-read the labels and refuse (`ErrForeign`) any container
  whose labels or name don't match: another program's container is never touched.
- **Holder:** the creating process is written into the `holder` label. Labels can't change after
  create, so `Adopt` writes a claim file `<StateDir>/<id>.json` instead; `Remove` deletes it.
  An unreadable holder counts as held (left alone).
- Not offered: image rootfs dirs, uid maps (the runtime owns the user namespace), exec files.
  `network.host` only for a backend with `host_network`.
- **Reading a file** (`sandbox.FileReader`, optional): an engine that can copy files out
  (`engine.FileReader`; the Docker adapter does, via the archive API, running or exited) lets
  the sandbox read one small file (at most `sandbox.MaxReadFile`, 1 MiB) after the owner check.
  Otherwise `ReadFile` returns `ErrUnsupported`.
- **Private default image** (`Options.ImageAuth`, optional): registry credentials for pulling
  `Options.Image` only (never a per-sandbox `Spec.Image`). The engine must be an
  `engine.AuthPuller` (the Docker adapter is: `X-Registry-Auth`, sent to that registry only);
  errors name the user, never the password. A half-set pair is refused at `engine.New`.
- **Per-sandbox image credentials** (`Spec.ImageAuth`, feature `image.auth`): pull `Spec.Image`
  with these credentials (also when it is the default image). Engine backends have the feature
  when the engine is an `engine.AuthPuller`. A spec needs an image, a username and a password;
  `Spec.ImageAuth` is never serialized (`json:"-"`) and prints as `{user ***}`.
- With no `Spec.Init` the container runs a keep-alive shell loop under the engine's tiny init;
  with `Spec.ImageInit` (feature `init.image`) it runs the image's own entrypoint and command
  instead (a service such as a database).
- `Spec.ShareNetwork` (feature `network.share`) joins the network namespace of another sandbox of
  the same owner (Docker `--network container:`): the two reach each other on `127.0.0.1`. The
  container gets no hostname of its own then. `Spec.Hosts` (feature `hosts`) adds `/etc/hosts`
  entries (Docker `--add-host`), so a service key resolves inside the job box.
- **Filesystem** (`Spec.FS`): `TmpBytes` makes `/tmp` a tmpfs of that size (`TmpNoexec` adds
  noexec; feature `fs.tmpfs`), `ShmBytes` sizes `/dev/shm` (`fs.shm`), and `ReadOnlyPaths` are
  read-only even for the sandbox's root (`fs.readonly`; Docker's own read-only paths are kept).
- **IO limits** (`Limits.IO`, feature `limits.io`): read/write bytes and IOPS per second on one
  host block device (`"major:minor"`, required with any rate); the Docker adapter sets blkio
  device throttles.
- **Cgroup parent** (`Limits.Parent`, feature `limits.parent`): a systemd slice (`x.slice`) or
  an absolute cgroup path whose limits cap the sandbox with its siblings (Docker `CgroupParent`).
- **Kept state** (`Spec.Keep`, feature `keep`, only over an engine that is an `engine.Keeper`;
  the Docker adapter is): on removal the container's root filesystem is committed (paused) as
  image `<KeepPrefix>/<owner>.<key>:latest`, labelled with the id of the image it ran on; if the
  commit fails the removal fails and the container stays. The next sandbox with that key starts
  from the kept image while the base image id still matches, otherwise the stale state is
  dropped and it starts over. `Keep.Volumes` are engine named volumes
  `<KeepPrefix>-<owner>.<key>-<name>` (for data a commit can't hold, e.g. nested overlay); they
  survive removal. `Backend.Reset(owner, keep)` drops a key's image and volumes. `KeepPrefix`
  (`Options`) defaults to `sandbox-keep`; owner, key and volume names must pass
  `sandbox.ValidKeepName`. One sandbox per key at a time is the caller's job.

**Docker adapter** (`engine/docker`, its own Go module so the Docker client's dependencies stay
out of the core module and its callers): `docker.New()` connects via `DOCKER_HOST` or the
default socket. Containers get the runtime, `--init`, CPU/memory (no extra swap)/pids limits,
bind mounts, the network mode, a read-only root if asked, `no-new-privileges` (unless
`Options.PrivilegeGain`: setuid tools such as sudo work up to the sandbox's own root), no restart
policy and capped json-file logs. Capabilities stay Docker's default set (the runtime confines
them; an inner dockerd needs them) unless the backend package sets `Config.Security`
(`engine.Security`: extra/dropped capabilities, seccomp/AppArmor and masks lifted, scratch
volumes); only `confined` does. Exec output is split back into stdout and stderr.

```go
d, _ := docker.New()
b, _ := sysbox.New(engine.Options{Engine: d, Image: "ubuntu:noble", StateDir: "/var/lib/myapp/sandbox"})
```

`sandboxtest.Engine` is an in-memory engine (shared like a daemon, with error injection), and
`sandboxtest.EngineHarness` runs the driver contract for any engine backend constructor.

## Usage

```go
b, err := runc.New(runc.Config{Prefix: "myapp-oci-", IDPrefix: "myapp-"})
if err != nil { return err }
reg, _ := sandbox.NewRegistry(b)
backend, err := sandbox.Select(ctx, reg, sandbox.NewSet(sandbox.PropUserNS), nil)
if err != nil { return err } // ErrIsolationUnavailable names what is missing

sb, err := backend.Create(ctx, sandbox.Spec{
    Owner: "myapp", Name: "tenant-a",
    UIDMap: []sandbox.IDMapping{{ContainerID: 0, HostID: 100000, Size: 65536}},
    GIDMap: []sandbox.IDMapping{{ContainerID: 0, HostID: 100000, Size: 65536}},
    Limits: sandbox.Limits{MemoryBytes: 512 << 20, Pids: 256},
})
if err != nil { return err }
defer sb.Remove(context.WithoutCancel(ctx))

res, err := sandbox.Run(ctx, sb, sandbox.ProcessSpec{Args: []string{"/bin/echo", "hi"}}, sandbox.RunOptions{})
```

`runc.Backend.Provision` builds a bundle without starting it (`Container.Start` starts it), for
callers that want warm, lazily started sandboxes.

### Workflows (`spec`, `runbox spec`)

A runbox workflow is a GitHub Actions workflow file. runbox adds typed job keys of its own —
`resources`, `sandbox` (a preset), `volumes`, `caches`, `retry` (also on steps), `secrets` (a
list: only these reach the job), `queue` — and never changes what a GitHub key means. GitHub keys
runbox does not act on (`permissions`, job `environment`) give a warning; a file that starts with
`apiVersion: runbox/v1` and `kind: Workflow` is strict, and they become errors. Expressions are
parsed and type-checked when the file is read (contexts per key as in GitHub; `needs`, `matrix`
and `steps` narrowed to what the job declares).

```
$ runbox spec validate .github/workflows/*.yml   # file:line:col diagnostics; exit 1 on errors
$ runbox spec validate -json -werror ci.yml      # JSON output; warnings fail too
$ runbox spec schema > workflow.schema.json      # JSON Schema for editors
```

In Go: `spec.Parse(file, src)` returns the `*spec.Workflow` and its `Diagnostics`. Step kinds
(`run`, `docker://`, `./local`, GitHub actions: parsed, not run yet) and triggers are registries:
`spec.RegisterStepKind`, `spec.RegisterTrigger`. Expression functions and contexts:
`expr.RegisterFunc`, `expr.RegisterContext`.

### Running workflows (`run/*`, `runbox run`)

```
$ runbox run -dry-run ci.yml                    # the jobs in order, with what they need
$ runbox run -runner local -job test ci.yml     # run "test" and what it needs; exit 1 on failure
$ runbox run -runner local -input n=3 -var ENV=dev -secret-file secrets.env ci.yml
$ runbox run -runner hub -config /etc/runbox/config.yaml ci.yml   # each job in its own sandbox
```

Examples, tested against both schemas and run on a fake engine: [examples/](examples/README.md)
(workflows and a hub runner config); every feature at once: [testdata/soak](testdata/soak).

`-runner local` runs the steps unboxed on this host. `-runner hub -config FILE` (RFC 011; the
binary from `adapters/ci/cmd/runbox`, which also links the SQLite store) runs each job in a
Docker sandbox of a hub built from the adapter's `config.yaml`: the same file, without the CI
keys (no `url`, driver or credentials). Every profile is a sandbox profile. A job goes to the
first `aux` profile whose labels hold all its `runs-on` labels, else to the root profile. Its
isolation follows `runner.runtime` (`auto`: the first of `runner.runtimePrecedence` the host
runs; `host` is not offered here). A job runs in `runner.image`, or in a `container:` image
listed in `runner.jobImages`; resources up to `runner.resources.max`. Each job's box starts
with a copy of the run's directory (`-workdir`, default the current one) as its workspace, as
`-runner local` uses it, and the image's own `PATH` (golang's `go` is found). The in-box agent is
`$RUNBOX_AGENT` (default: `runbox-agent` next to `runbox`, a static Linux build of
`cmd/runbox-agent`). `RUNBOX_INSTANCE=<name>` gives a second install its own container prefix,
state directory and network default (`<name>-ci`, which must exist). `-config` works the same
on `runbox worker` and `runbox server start`; the hub is built once per process.

`-input` values are typed by the `workflow_dispatch`/`workflow_call` declarations (defaults
filled; undeclared or missing required inputs are errors). A secret file holds `NAME=value`
lines (`-secret-env NAME` takes one from the environment); secret values are masked in every log line, annotation and output (also their base64
forms), and a job output that contains a secret is dropped with a warning. `-q` prints only
annotations and job results; `-log-dir DIR` also keeps each job's events (JSON lines) and
`report.json`.

Caches (RFC 008): `-cache-dir DIR` keeps job caches in files under `DIR`. A job's runbox
`caches:` (`key`, `paths`, `restore-keys`; `~` is `HOME`, relative paths are under the
workspace) are restored before its steps and saved after a successful job, unless the exact key
was restored; `actions/cache` runs natively over the same store (restore at the step, save in its
post step on success, `cache-hit` output and log lines as GitHub's; with no store,
`lookup-only` or glob paths the real action runs). `hashFiles()` hashes workspace files as on
GitHub. Without a store a job with `caches:` is refused. The agent never sees the store: on the
hub runner it asks with a `request` event and reads the reply on its stdin, and the runner packs
or unpacks in the box with `runbox-agent pack|unpack PATH...` (`run/pack`: gzip'd tar, unpacking
confined to the asked paths; `run/transfer.Stores`).

Artifacts (RFC 008): `-artifacts DIR` keeps each invocation's artifacts under `DIR/<run id>`
(the run id is new per `runbox run` and is `github.run_id`). `actions/upload-artifact` and
`download-artifact` run natively over it: files found as v4 does (globs, `!` exclusions,
hidden files only with `include-hidden-files`, `if-no-files-found`), a name stored once; download
by `name`, or all / by `pattern` into one directory each unless `merge-multiple`, with the
`download-path` output. `overwrite: true`, `github-token`, `artifact-ids`, another `run-id` or a
brace pattern run the real action; `retention-days` and `compression-level` are checked but the
store's own. The hub runner packs the found files in the box with `runbox-agent pack-files ROOT`
(names on stdin, NUL-separated). `runbox server start` and `runbox worker` give their runs the
server's `-artifacts` store (through the lease: a run sees only its own) and take `-cache-dir`
for job caches on the worker's host.

Ports with local defaults: `run/logs.Sink` (`Console`, `Dir`), `run/secrets.Source` (`File`,
`Env`), `run/store.Caches` (`CacheDir`) and `run/store.Artifacts` (`ArtifactDir`).

The pieces: `plan.New` builds the job graph; `exec.Run` walks it through a `Runner` port
(`needs`, `if:` status functions, matrix, fail-fast, `max-parallel`, `timeout-minutes`,
`continue-on-error`, runbox `retry`). The in-box agent (`run/agent`, binary
`cmd/runbox-agent`, built with `CGO_ENABLED=0`) runs one job's `run:` steps: it reads an
`agent.Input` (JSON) on stdin — secrets travel only there — and writes `agent/v1` events
(JSON lines: hello, step-start, log, output, annotation, summary, step-end, job-end, request) on stdout.
Retries are in the events: a retried step's events carry `attempt` (2, 3, …) and a retried
job's carry `jobAttempt` (stamped by the runner); the first attempt's stay unmarked. Logs show
them as `job#2` and `(attempt 3)`; the job's state is its last attempt's.
It handles `GITHUB_OUTPUT`/`ENV`/`PATH`/`STEP_SUMMARY` (and `RUNBOX_*` names for the same
files) and workflow commands (`::add-mask::`, `::group::`, `::warning::`, `::stop-commands::`, …).
Exit codes: 0 success, 1 failure, 2 cancelled, 3 bad input (4: `pack` found none of its paths).

The repository's own CI is a runbox workflow, `scripts/ci.yml`:
`go run ./cmd/runbox run -runner local scripts/ci.yml` (the gate per module, in parallel).

Runners are a registry (`cli.RegisterRunner`): `local` runs steps on this host **with no
sandbox** (trusted workflows and development only; never a default); it refuses jobs that ask for
isolation or limits (`container`, `services`, `sandbox`, `resources`, `volumes`, `uses`; `caches`
without `-cache-dir`)
rather than run them unboxed. Each runner picks its refusals from `run/internal/refuse`. `run/hubrun` runs each job
instance in its own exec-mode hub sandbox, the agent bind-mounted by the profile; it refuses keys
it can't honour yet (`container.ports`, other `options` flags (each named; `container.env` is
the box's environment), host-path volumes, `caches` without `Config.Caches`, `sandbox.preset`, reusable
workflows) instead of ignoring them. Runbox `volumes:` and `container`/service `volumes`
(`name:/path[:ro]`) mount the profile's host volumes (Q42); `container`/service `credentials`
(`username`, `password`, which may use `secrets.*`) pull the image (hub `start.imageAuth`).
`container.options` may set `--cpus`, `--memory`/`-m` and `--pids-limit` (hub resources, within
the profile's bounds; runbox `resources:` wins where both are set); service `options` may set
those and the `--health-*` flags. Any other flag is refused, naming the supported ones.

Actions (RFC 006): `uses: ./path` and `uses: owner/repo[/path]@ref` steps run their
`action.yml`. The agent fetches remote actions where it runs (`run/actions.Git`: a shallow fetch
cached by commit in `RUNBOX_ACTIONS_CACHE`, default `~/.cache/runbox/actions`; forge
`RUNBOX_ACTIONS_URL`, default GitHub; token `RUNBOX_ACTIONS_TOKEN`, masked and never given to
steps). Composite actions: `with:` over input defaults, nested steps logged on the action's
step with their own `steps`/`inputs`/`github.action_path`, `outputs.*.value` mapped.
JavaScript actions (`node12`–`node24`): `RUNBOX_NODE`, else `node` on the box's PATH, runs
`main` with `INPUT_<NAME>`; `pre` runs before the first step (events with `"phase":"pre"`),
`post` after the last one in reverse order (`"phase":"post"`), with `GITHUB_STATE` as
`STATE_*`; `pre-if`/`post-if` default to `always()`. Every step gets the `GITHUB_*` variables
of the `github` context and `GITHUB_EVENT_PATH`. Docker actions (`RUNBOX_DOCKER`, else `docker`
on the box's PATH): a `Dockerfile` image is built once per job (`runbox-action-<hash>`), a
`docker://` image used as is; `runs.args`/`runs.env` see the inputs; the workspace is mounted
at `/github/workspace`, the file-command files at their own paths, and the env passed by name
only; `pre-entrypoint`/`post-entrypoint` are hooks. `uses: docker://image` steps take
`with.args` (split on blanks, quotes group) and `with.entrypoint`.

Native actions: `actions/checkout` (any version) runs as plain `git` (no Node): it fetches
`repository`@`ref` into `path` with the same defaults (fetch-depth 1, clean, persist-credentials
with a post step that removes them) and sets the `ref` and `commit` outputs. The token goes to git
only through its environment and is masked. With no `github.repository` (a local run) the
workspace is used as it is. When a step asks for what the native one doesn't do (`ssh-key`,
`sparse-checkout`, `filter`, `lfs`, `submodules`, or the `pull_request_target`/`workflow_run`
events), the real action runs. `-native=false` on `runbox run`, `server start` and `worker` runs
every action as it is.

Like GitHub's runner, every step also gets `RUNNER_OS`, `RUNNER_ARCH`, `RUNNER_TEMP` (the box's,
else `TMPDIR`, else `/tmp`) and `RUNNER_TOOL_CACHE` (the box's, else `<RUNNER_TEMP>/runbox-toolcache`;
also `runner.tool_cache`), and `github.token` is `secrets.GITHUB_TOKEN` when the context has no
token. Actions run in a hub box get the agent's environment from `hubrun.Config.AgentEnv`
(`RUNBOX_NODE`, `RUNBOX_ACTIONS_*`). Checked end to end: `actions/checkout@v4`,
`actions/setup-go@v5` and a composite action (`run/hubrun` with `sandboxtest.Fake`; live with
`runbox run -runner local` and `scripts/test-docker-live.sh runc TestLiveHubActions`).

### Control plane (`runbox server`, RFC 005, WIP)

```sh
runbox server token me runs:read runs:write   # prints the token, then its tokens-file line
echo '<that line>' > tokens                   # the file holds only a SHA-256 of the token
runbox server start -tokens tokens -store sqlite:state.db -runner local
curl -H "Authorization: Bearer $TOKEN" -d '{"workflow":"ci","source":"…"}' http://127.0.0.1:8740/api/v1/runs
curl -N -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8740/api/v1/runs/<id>/stream   # live events (SSE)

export RUNBOX_TOKEN=…                          # or -token-file; RUNBOX_SERVER / -server for the URL
runbox submit -f ci.yml                        # submit, follow the log; exit 0 if the run succeeded
runbox runs                                    # newest first (-workflow, -state, -limit, -json)
runbox logs -f <id>                            # a run's log (-json: raw events)
runbox cancel <id>
runbox rerun [-failed] [-json] <id>             # a finished run again, as a new run (-failed: what didn't succeed)

# workflow registry: a version is the source's SHA-256; once stored it never changes
runbox workflows push [-name ci] ci.yml        # prints "<version>  new" (or "exists")
runbox workflows list [-json] [name]           # newest first
runbox workflows show [-version <v>] [-json] ci
runbox submit -registered ci                   # run the newest version (-version <v>: that one)
curl -X PUT -H "Authorization: Bearer $TOKEN" -d '{"source":"…"}' http://127.0.0.1:8740/api/v1/workflows/ci
curl -H "Authorization: Bearer $TOKEN" -d '{"workflow":"ci","version":"<v>"}' http://127.0.0.1:8740/api/v1/runs

# triggers: the newest registered version of each workflow fires on its on.schedule (UTC, once
# per minute slot, also across restarts) and on signed forge webhooks (-hooks file, keep it 0600)
echo '{"gh": {"forge": "github", "secret": "<random>", "workflows": ["ci"]}}' > hooks.json
runbox server start -tokens tokens -store sqlite:state.db -runner local -hooks hooks.json
# forge webhook URL: https://<server>/api/v1/hooks/github (no token: the X-Hub-Signature-256 HMAC)
# push, pull_request and pull_request_target fire (branches/tags/paths/types filters as GitHub's);
# so do release, issues, issue_comment, merge_group and workflow_run (types:; workflow_run also
# workflows: and branches:). A runbox run that ends fires on.workflow_run of the registered
# workflows naming it (at most 3 in a chain), as a forge's workflow_run delivery does.
# A fork pull request runs untrusted: no secrets, and only workers with the label untrusted lease
# it. Workers of -runner hub have it by default (with -label: add it yourself) and run each such
# job under the untrusted preset (host_kernel_shielded: gvisor or kata; no backend with it = the
# job fails). -runner local refuses untrusted runs (runbox run -untrusted too).

# remote workers: another host runs the server's queued runs over the API
runbox server token host1 workers:run          # a worker-only token (can't submit or read runs)
RUNBOX_TOKEN=… runbox worker -server https://ctl:8740 -runner local -workers 2 [-label linux …] [-run-timeout 2h]
#   [-cpus 4 -memory-mb 8192 -disk-mb 20000]: lease only runs whose jobs' resources fit

# sandbox pools: the host daemon (driver: runbox) starts one sandbox per queued run
runbox server token host1-pool pools:run       # the daemon's token: register runners, read demand
#   each sandbox gets its own single-use token and runs: runbox worker -once -runner local

# run logs in files (<dir>/<run>/<first seq>.jsonl chunks of 1000 events; the store keeps state)
runbox server start -tokens tokens -store sqlite:state.db -logs /var/lib/runbox/logs …
# a JSON POST to a URL when a run ends (event run.ended; with -notify-key, signed:
# X-Runbox-Signature-256: sha256=<HMAC-SHA256 of the body>); 3 tries, sent in the background
runbox server start -tokens tokens -notify-url https://chat.example/hook -notify-key notify.key …

# artifacts: workers store their leased run's files (PUT /api/v1/worker/artifacts/{name}?<lease>,
# names written once, 1 GiB cap); readers list and download them
runbox server start -tokens tokens -artifacts /var/lib/runbox/artifacts …
runbox artifacts list <run-id>                 # runbox artifacts get [-o file] <run-id> <name>

# vars and secrets (vars.NAME, secrets.NAME in workflows)
runbox server key > secrets.key && chmod 600 secrets.key
runbox server start -tokens tokens -vars vars.json -secrets secrets.db -secrets-key secrets.key …
runbox server token ops vars:read vars:write secrets:write
runbox vars set REGION eu-north                # runbox vars list | rm
runbox secrets set DEPLOY_TOKEN < token.txt    # value from stdin or -file, never an argument
runbox secrets list                            # names only: values never come back
# sign in with OpenID Connect ID tokens too (Bearer <JWT>; RS256/ES256, issuer's JWKS over https):
# each rule whose claim matches adds its scopes; the principal is oidc:<sub>
echo '{"issuer": "https://id.example", "audience": "runbox",
  "rules": [{"claim": "groups", "value": "ci-admins", "scopes": ["runs:read", "runs:write"]}]}' > oidc.json
runbox server start -tokens tokens -oidc oidc.json …

# per-workflow values: a run of workflow ci reads these over the global ones (kept in
# vars.json.workflow.ci / secrets.db.workflow.ci beside the global files)
runbox secrets set -scope workflow:ci DEPLOY_TOKEN < ci-token.txt

# deployment environments (jobs.<id>.environment): branches that may use each, and who must
# approve runs that use it (principal names, or any admin); read on each use
echo '{"prod": {"branches": ["main", "v*"], "reviewers": ["ops"]}}' > environments.json
runbox server start -tokens tokens -environments environments.json …
runbox secrets set -scope environment:prod DEPLOY_TOKEN < prod-token.txt   # over workflow:'s
runbox runs -state waiting                     # runs held for a reviewer
runbox approve <id>                            # or: runbox reject <id> (the run fails)

# manage the server with an admin token (scope admin): tokens issued here are added to the
# -tokens file (hashes only) and work at once; a revoked one stops at once
runbox server token root admin
runbox admin issue-token ci runs:read,runs:write   # prints the token once
runbox admin tokens | revoke-token ci
runbox admin pools | revoke-runner <pool> <id>     # pools' registered runners
runbox admin workers                               # who runs what now
```

The API is described by `GET /api/v1/openapi.json` (golden copy `control/api/testdata`).
The server listens on loopback by default; give `-tls-cert`/`-tls-key` before exposing it.
`-store sqlite:` needs the binary built from `control/store/sqlite/cmd/runbox` (that module holds
the SQLite dependency) or from `adapters/ci/cmd/runbox` (also the hub runner); the core
`cmd/runbox` has `-store memory` only. `-runner local` runs
jobs **unboxed** on the server's host, as with `runbox run`. Without `-runner` the server runs
nothing itself and waits for `runbox worker`s; a worker writes only to the run it holds a
current lease for, so a worker that lost its lease (or whose run was cancelled) changes nothing.
A run's queue item carries its jobs' literal `runs-on` labels; a worker needs all of them
(`-label`, repeatable; without it a worker serves any run). A pool's runner token can lease
exactly one run, as its registered name and with its pool's labels, and then act only on
that run: job code in the sandbox can't reach other runs.
Admission: a run's `needs` is the most any of its jobs asks for in literal `resources:`
(`cpus`, `memoryMB`, `diskMB`; an expression counts as nothing). A worker given `-cpus`,
`-memory-mb` or `-disk-mb` leases only runs that fit (0: no limit; each value is a per-run
ceiling, not free room booked across runs). A `runbox` CI pool sends its runners'
`runner.resources.max` the same way, so its demand counts only runs its sandboxes can hold.
A job that runs past its `timeout-minutes` (default 360) is stopped and ends `timed-out`; the run
ends `timed-out` when every failed job timed out (else `failed`), and its last event names the
jobs and the errors runners gave (e.g. `build: create sandbox: …`), which no step's log holds.
`-run-timeout` on `runbox worker` / `runbox server start` caps a whole run the same way.
The workers make `-workdir` (0700) if it is missing. A runner reads its own settings (the hub
runner's `RUNBOX_INSTANCE`, `RUNBOX_AGENT`) from the server's environment; steps never see it.
The hub runner waits for room when the hub's sandbox quota (`maxRunners`) is full, and on
cancel or timeout removes a job's sandbox if the backend can't signal the agent (Docker).
Secrets are write-only: the API lists their names, and only the worker holding a run's lease
gets that run's secrets (those its jobs declare with `secrets:`, or all if a job declares
none); logs show them as `***`. A job in an environment reads that environment's scope over the
workflow's; a job whose environment doesn't allow the run's ref (the trigger's; none: refused
when `branches` is set) fails without running. A run that uses an environment with reviewers
waits, unqueued, until one approves it (one approval for the whole run, QUESTIONS.md Q39). The secrets file is encrypted (AES-256-GCM) with the key file;
without the key it reveals nothing but its size. Keep the key file readable by the server only.

**Soak instance** (RFC 011): `deploy/soak/bundle.sh [dir]` builds a tarball (static `runbox`
with the hub runner and SQLite, `runbox-agent`, config, unit, scripts and the `testdata/soak/`
suite). In the unpacked dir, `sudo ./install.sh` starts `rbxsoak.service`: its own containers
(`rbxsoak-*`), network (`rbxsoak-ci`), state (`/var/lib/rbxsoak*`), config (`/etc/rbxsoak`) and
API (`127.0.0.1:18740`), beside a live runbox without touching it. `sudo ./soak.sh [rounds]`
runs every suite workflow over the API and checks the outcome each one's header states
(matrix, needs, outputs, services, volumes, caches, artifacts, vars, secrets, timeouts, cancel,
re-run, environments, approval, webhooks, untrusted, isolation); it exits 0 only if all pass
and no sandbox is left. `sudo ./uninstall.sh` removes it all.

The bundle's GitHub side runs `sandbox-adapter-gha` as instance `rbxgh`, a test scale set with
the label `rbxsoak` (`gh-config.yaml`). It needs a token with "Administration: Read and write"
on the repo in `/etc/rbxsoak/github.token`. `sudo ./gh-install.sh` starts `rbxgh.service`, with
its own network (`rbxgh-ci`, own bridge) and firewall chains (`RBXGH-CI`, `RBXGH-CI-IN`, which
apply only to that bridge). It uses no DNS forwarder or registry cache. `./gh-soak.sh [rounds]`
pushes to the test branch, which holds `suite-gh/` as its workflows. It checks every job of each
run and then looks for leftover runners. `sudo ./gh-uninstall.sh` deletes the scale set, then
removes everything else.

### Host layer (`hub`)

`hub` is the sandbox host as a library: GHA-023's API v1 in process. Frontends are **clients**;
each has an owner it cannot choose, so a client only ever sees its own sandboxes.

```go
h, err := hub.New(hub.Config{
    Registry: reg,
    Profiles: map[string]hub.Profile{"tenant": {
        Require: hardened, Backends: []string{"runc"}, Mode: hub.ModeExec,
        Resources: hub.Resources{CPUs: 1, MemoryMB: 512}, Idle: 10 * time.Minute,
        MaxSandboxes: 8, EvictLRU: true,
        Overridable: hub.Overrides{Fields: map[string]hub.Bound{"resources.cpus": {Max: "4"}}},
    }},
    Clients:   map[string]hub.Client{"wisp": {Owner: "wisp", Profiles: []string{"tenant"}}},
    Admission: &hub.Ledger{CPUs: 16, MemoryMB: 32768},
})
rep := h.Start(ctx) // adopt running sandboxes left by the last run, reap stopped ones
hd, resolved, err := h.Create(ctx, "wisp", hub.Job{APIVersion: hub.APIVersion, Kind: hub.KindJob,
    Profile: "tenant", Name: "acme"})
p, err := h.Exec(ctx, "wisp", hd, sandbox.ProcessSpec{Args: []string{"/bin/echo", "hi"}})
```

| Topic | Behaviour |
|---|---|
| `Job` | `SandboxJob` v1 (`apiVersion: sandbox/v1`). Omitted fields take the profile default. Schema: `hub.Schema()`, golden copy in `hub/testdata/job.v1.schema.json`; every field has `x-sandbox-apply: start \| live`. |
| Overrides | Only keys in `Profile.Overridable` (`hub.OverrideKeys()`), only inside their bound, only for jobs whose trusted `job.*` facts match `When`. Out of bounds → `*InvalidJobError` listing every violation; never clamped. |
| Admission | Quotas per client and per profile, then the `Admission` port (`Ledger`: CPU, memory and disk totals; zero = unlimited). A refusal is a `*Refusal{Reason, RetryAfter}` (`errors.Is ErrAdmission`, HTTP 429). With `EvictLRU` a full quota removes the least recently used idle sandbox instead. |
| Lifetimes | `idle` and `max`. In exec mode idle counts from the end of the last exec; a sandbox with an exec in flight is never idle. `Start` checks every `SweepEvery`. |
| Services | `start.service` runs the image's own entrypoint and command instead of the idle wait. `start.networkOf` names another running sandbox of the same client: the new one joins its network (both reach each other on `127.0.0.1`), runs on its backend, is never idle-swept and is removed (`idle-expired`) by the sweeper once that sandbox is gone. `start.hosts` adds `/etc/hosts` entries (not with `networkOf`). They need the features `init.image`, `network.share` and `hosts`. |
| Volumes | `Profile.Volumes` names host directories (absolute, clean; `ReadOnly` forces read-only). A job bind-mounts them by name with `start.mounts` (`volume`, `path`, `readOnly`), after the profile's `Mounts`; a target that overlaps another mount, or an unknown name, is a violation. A job never names a host path. The hub runner maps runbox `volumes:` and `container`/service `volumes` (`name:/path[:ro]`) onto it (QUESTIONS.md Q42). |
| Image credentials | `start.imageAuth` (`username`, `password`; needs `start.image`) pulls the job's image with them (`Spec.ImageAuth`, feature `image.auth`). Like `agent.env` it is opaque: never in `Resolved`, `List` or logs, and it prints redacted. |
| Updates | `UpdateLive` takes `live` and `job`; any start-time field is rejected. |
| Files | `ReadFile` (`hub.Reader`) reads a small file from a sandbox in either mode, e.g. an agent image's progress file. It does not count as use (the idle clock is untouched). `ErrUnsupported` if the backend can't read files. |
| Restart | `Start` lists every client owner's sandboxes on every available backend: running ones in a profile the client still has are adopted (and booked); stopped or unplaceable ones are removed. Sandboxes another live process holds (`Info.Held`, e.g. a second instance with the same owner), running or not (one it created but hasn't started yet isn't running), are left alone and listed in `StartReport.Held`. Adopted sandboxes run with their profile's defaults (job overrides aren't stored). | A profile's `Adopts` names further backends whose running sandboxes are adopted too (the profile moved backends); new sandboxes never go there.
| Removal | A sandbox is forgotten (and its booking freed) only once its removal succeeded. A failed removal keeps it in state `removing`, still counted against quotas and admission, sends `remove-failed`, and is retried by the sweeper after `RemoveRetry` (default 10 s, doubling per attempt, at most 5 m); `Delete` retries at once. The removal's own event follows its success. |
| Events | `exited` (agent init ended; the hub removes it), `evicted`, `idle-expired`, `max-expired`, `remove-failed` (the sandbox stays; see Removal). Non-blocking: slow readers miss events. |
| Shutdown | `Drain` removes every sandbox; `Close` stops the sweeper and the event streams and leaves sandboxes running for the next `Start`. |

## Configuration

Drivers take a `Config` struct; zero values are defaults.

- `host.Config{Binds, TempDir, Prefix, Logger}`. Build `Binds` with `host.ResolveBinds(map, tempDir)`.
  It refuses `/`, non-directories, sources that contain the temp dir, and destinations other than
  `/bin /usr /lib /lib64 /etc`.
- `runc.Config{Runtime, TempDir, Prefix, IDPrefix, Hostname, CgroupParent, HostBinds, Seccomp, UIDSlots, Logger}`.
  The container id is `IDPrefix + Spec.Name`; duplicate names are refused.

`Prefix` names every directory a driver creates. Teardown refuses to remove anything else.

## Safety

The 2026-10-29 incident (a cleanup deleted the host's `/usr/bin` through a still-live bind
mount) shaped `safefs`:

- removal refuses while any mount remains under the tree, checked against the kernel's mount table;
- it never crosses onto another device;
- it only removes trees under its `Bases` whose names start with its `Prefix`;
- if unmounting fails, the directory is left in place.

The test-only fault seams sit in `internal/seams`, out of reach of other modules.
`sandboxtest.BridgeSeams` connects a caller's own seams, and it refuses to run outside a test
binary. Root-only tests run only in disposable containers (`scripts/test-root.sh`), never as
root on a host.

## Gate

```bash
scripts/gate.sh                     # all three modules: build, vet, gofmt, -race tests, ≥90 % coverage per package, import ban
scripts/test-docker-live.sh         # runc: contract against a private dockerd inside a throwaway sysbox container
scripts/test-docker-live.sh sysbox  # sysbox backend on the host daemon (containers sandbox-live-*, removed after)
scripts/test-docker-live.sh gvisor  # gvisor backend on the host daemon (needs runsc registered)
scripts/test-root.sh [pkg ...]      # root-only tests, one throwaway container per package
scripts/test-runbox-live.sh         # RFC 005 end to end: runbox server + daemon (driver runbox), sysbox, throwaway network sandbox-live-rb
scripts/test-gha-adapter-live.sh    # GHA adapter: one real runner under sysbox (host daemon, fake CI); `firewall`: iptables in a throwaway netns
```

## Versions

Releases are git tags, one per module, prefixed with the module's directory (Go's rule for
modules in subdirectories):

| Module | Tag | First release (proposed, not tagged yet) |
|---|---|---|
| `github.com/bigbadbyte/runbox` | `vX.Y.Z` | `v0.2.0` |
| `github.com/bigbadbyte/runbox/engine/docker` | `engine/docker/vX.Y.Z` | `engine/docker/v0.2.0` |
| `github.com/bigbadbyte/runbox/adapters/gha` | `adapters/gha/vX.Y.Z` | `adapters/gha/v0.1.0` |

The core starts at `v0.2.0` because its history already has a `v0.1.0` (tagged
`libs/sandbox/v0.1.0` in the repository it grew in). Until the first tags exist, the modules
reach each other through `replace` directives; a release commit drops them and requires the
tagged versions, in order core → `engine/docker` → `adapters/gha`.

Shipped builds (RFC 012) have their own version: `VERSION` holds the base (`0.0.1`);
`scripts/version.sh` prints it on `main` and a pre-release `0.0.1-<branch>-<UTC
yyyymmddhhmmss>-<sha7>` elsewhere. `scripts/build.sh [version] [out]` builds `runbox`,
`runbox-agent` and `sandbox-adapter-gha` for linux/amd64 and linux/arm64 (each prints its
version with `-version`; the adapter's default `runner.image` is
`ghcr.io/bigbadbyte/runbox/gha-runner:<version>`), one `runbox-<v>-linux-<arch>.tar.gz` per
platform (binaries, deploy files, examples, schema, README, LICENSE, NOTICE), each binary on
its own as `<binary>-<v>-linux-<arch>`, the schema and `SHA256SUMS`, in `dist/`.

CI (`.github/workflows/`, our own runners: repository variable `RUNS_ON`, default `bbb-ci`;
fork PRs run GitHub-hosted): `pr.yaml` checks every pull request (version, 160-column cap,
shellcheck, actionlint, `scripts/gate.sh` per module, cross-build, runner image build).
`release.yaml` runs on every push to `claude/**`: the same checks, then a pre-release
`v<version>` with the runner image `ghcr.io/bigbadbyte/runbox/gha-runner:<version>` (amd64 +
arm64), the tarballs, the raw binaries and `SHA256SUMS`. Versions are immutable: an existing tag, image or
release fails the run before anything is published.

| Version | State |
|---|---|
| `v0.1.0` | as `libs/sandbox/v0.1.0`: runtime core, `host`, `oci/runc`, `engine` + `engine/docker`, `sysbox`, `gvisor`, `kata`, `hub` with `SandboxJob` v1 |
| `v0.2.0` (next) | for the GHA adapter: `Spec.Image` + feature `image` (per-sandbox image on engine backends, pulled if missing); `Network.Named()` + feature `network.named` (an engine network the operator made); `Spec.DNS` + feature `dns`; `hub.Profile.DNS`; `Profile.Image` no longer needs a `Prepare` hook on backends with `image`; `Limits` floors + `limits.floors`; `Limits.IO` + `limits.io`; `Limits.Parent` + `limits.parent`; `Spec.FS` + `fs.tmpfs`/`fs.shm`/`fs.readonly`; `Options.ImageAuth` + `engine.AuthPuller`; `Spec.Keep`; `Spec.ImageInit` + `init.image`, `Spec.ShareNetwork` + `network.share`, `Spec.Hosts` + `hosts`; module path `github.com/bigbadbyte/runbox` |

`v0.x`: the API may still change between minor versions; each change is listed here.

## Limitations

- Linux only; `jail` and `runc` need root. Rootless runc is future work.
- Engine backends: a process started with `Exec` cannot be signalled (the Docker API has no
  call for it); `Process.Signal` returns `ErrUnsupported`. Cancel the `Exec` context instead:
  that cuts the output stream (the process itself may run on until the container stops). The
  hub runner therefore removes a job's sandbox to stop it on cancel or timeout.
- Engine backends: image pulls are anonymous unless `Options.ImageAuth` (default image) or
  `Spec.ImageAuth` (that sandbox's image) is set.
- `runc` reports no exit code for the init process of a detached container (`Wait` returns -1).
- `List`/`Adopt` (the `Inventory` part of `Backend`) read an owner record each driver writes
  into its directory (jail: `.sandbox-owner.json`; runc: `owner.json` in the bundle). Jails
  and bundles made before the record existed are not listed and must be cleaned by hand.
  The record also names the process holding the sandbox (pid, start time, PID namespace):
  its creator, or the last process to `Adopt` it (runc rewrites the record). `Info.Held` is
  true while that process is alive and isn't the caller; a record from another PID namespace,
  or one without a process, always counts as held (never reaped). A jail counts as `Running`
  while its holder is alive; a runc container while `runc state` says so.
- `hub`: no queueing or priority preemption (a refusal is final for that call), no `diskMB`, no
  `live.volumes` attachment yet (validated and recorded only; jobs mount host directories with
  `start.mounts` instead), no host services
  (`RegistryCache`, `DNS`, `Firewall`). Exec mode is an extension over GHA-023 v1, which
  reserves it.
