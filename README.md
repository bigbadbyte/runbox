# sandbox — isolated process runtime

`github.com/bigbadbyte/lib-devops/libs/go/sandbox` runs processes in isolated boxes ("sandboxes")
on one Linux host. It is a separate Go module (Go 1.25) inside the wisp repository until its
shape is proven, then it moves to its own project (RFC 057, `rfc/wip/057-shared-sandbox-module.md`).
It imports nothing from its users; `deps_test.go` enforces that.

## Role

wisp's command server (`tools/command`) is the first user: its jail, its OCI sandbox and its safe
teardown are thin wrappers over this module. gha-scaleset is the second planned user. For
gha-scaleset the module is most of the product, and each CI system is a thin frontend.

## Layers

| Layer | Package | State |
|---|---|---|
| Runtime core | `sandbox` | done: `Backend`, `Sandbox`, `Process`, `Spec`, `ProcessSpec`, properties, presets, features, `Registry`, `Select`, `Run` |
| Drivers | `host` (jail), `oci/runc` | done (Phase 1) |
| Teardown | `safefs` | done: `Guard`, mount-table helpers |
| Test kit | `sandboxtest` | done: `Fake` backend, `Contract` suite, `BridgeSeams` |
| Host: profiles, `SandboxJob` v1, admission, quotas, lifetimes, adoption, events | `hub` | done (Phase 2) |
| Engine port + engine driver; sysbox, gVisor, kata | `engine`, `backends/*` | done (Phase 3) |
| Docker Engine adapter | `engine/docker` (own module) | done (Phase 3); contract passes live |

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

| Backend | Package | Properties | Notes |
|---|---|---|---|
| `jail` | `host` | `nested_namespaces`, `host_network` | `unshare` + `pivot_root` into read-only host binds. Every mount step fails closed. Separate stderr, no stdin, supports exec files. Needs root. |
| `runc` | `oci/runc` | `userns`, `syscall_filter`, `host_network`; `tenant_uid_isolation` with `Config.UIDSlots` | Detached OCI bundle on a private tmpfs; image rootfs under a per-sandbox overlay, or read-only host binds. All capabilities dropped, `no_new_privs`, seccomp filter (moby's default profile unless `Config.Seccomp` says otherwise). Needs root and a runtime binary (`runc`, `runsc`, …). |

| `sysbox` | `backends/sysbox` | `userns`, `syscall_filter`, `nested_docker` | Container under `sysbox-runc`. No host network: sysbox refuses it (checked live). |
| `gvisor` | `backends/gvisor` | `syscall_filter`, `host_kernel_shielded` | Container under `runsc`. No `userns`: the host-side sentry and gofer run as host root (QUESTIONS.md Q11). |
| `kata` | `backends/kata` | `userns`, `tenant_uid_isolation`, `syscall_filter`, `host_kernel_shielded`, `hardware_boundary`, `nested_docker`, `nested_namespaces` | Container under `kata` (one VM each). Preflight needs `/dev/kvm`. |

`jail` has neither, so it never satisfies `hardened`; `runc` does when given uid slots.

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
- With no `Spec.Init` the container runs a keep-alive shell loop under the engine's tiny init.

**Docker adapter** (`engine/docker`, its own Go module so the Docker client's dependencies stay
out of the core module and its callers): `docker.New()` connects via `DOCKER_HOST` or the
default socket. Containers get the runtime, `--init`, CPU/memory (no extra swap)/pids limits,
bind mounts, the network mode, a read-only root if asked, `no-new-privileges`, no restart
policy and capped json-file logs. Capabilities stay Docker's default set (the runtime confines
them; an inner dockerd needs them). Exec output is split back into stdout and stderr.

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
| Admission | Quotas per client and per profile, then the `Admission` port (`Ledger`: CPU and memory totals). A refusal is a `*Refusal{Reason, RetryAfter}` (`errors.Is ErrAdmission`, HTTP 429). With `EvictLRU` a full quota removes the least recently used idle sandbox instead. |
| Lifetimes | `idle` and `max`. In exec mode idle counts from the end of the last exec; a sandbox with an exec in flight is never idle. `Start` checks every `SweepEvery`. |
| Updates | `UpdateLive` takes `live` and `job`; any start-time field is rejected. |
| Restart | `Start` lists every client owner's sandboxes on every available backend: running ones in a profile the client still has are adopted (and booked); stopped or unplaceable ones are removed. Running sandboxes another live process holds (`Info.Held`, e.g. a second instance with the same owner) are left alone and listed in `StartReport.Held`. Adopted sandboxes run with their profile's defaults (job overrides aren't stored). |
| Events | `exited` (agent init ended; the hub removes it), `evicted`, `idle-expired`, `max-expired`. Non-blocking: slow readers miss events. |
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
binary. Root-only tests run only in disposable containers (`scripts/test-in-container.sh`,
`scripts/test-destructive-in-container.sh` in wisp), never as root on a host.

## Gate

```bash
scripts/gate-sandbox.sh       # from the wisp repo root: both modules; build, vet, gofmt, -race tests, ≥90 % coverage per package
scripts/test-docker-live.sh         # runc: contract against a private dockerd inside a throwaway sysbox container
scripts/test-docker-live.sh sysbox  # sysbox backend on the host daemon (containers sandbox-live-*, removed after)
scripts/test-docker-live.sh gvisor  # gvisor backend on the host daemon (needs runsc registered)
scripts/test-command-engine-live.sh # wisp's command server end to end on an engine backend
```

## Limitations

- Linux only; `jail` and `runc` need root. Rootless runc is future work.
- Engine backends: a process started with `Exec` cannot be signalled (the Docker API has no
  call for it); `Process.Signal` returns `ErrUnsupported`. Cancel the `Exec` context instead:
  that cuts the output stream (the process itself may run on until the container stops).
- Engine backends: image pulls are anonymous; one image per backend (`Spec` has no image yet).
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
  volume attachment yet (`live.volumes` is validated and recorded only), no host services
  (`RegistryCache`, `DNS`, `Firewall`). Exec mode is an extension over GHA-023 v1, which
  reserves it.
