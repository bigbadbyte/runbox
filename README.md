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
| Host (`hub`): profiles, admission, lifetimes, adoption | `hub` | Phase 2 |
| Docker Engine drivers: sysbox, gVisor, kata | `engine`, `engine/docker`, `backends/*` | Phase 3 |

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
| `jail` | `host` | `nested_namespaces`, `host_network` | `unshare` + `pivot_root` into read-only host binds. One merged output stream, no stdin, supports exec files. Needs root. |
| `runc` | `oci/runc` | `userns`, `host_network` | Detached OCI bundle on a private tmpfs; image rootfs under a per-sandbox overlay, or read-only host binds. All capabilities dropped, `no_new_privs`. Needs root and a runtime binary (`runc`, `runsc`, …). |

Neither has `syscall_filter` or `tenant_uid_isolation` yet, so neither satisfies `hardened`.
RFC 056 adds both.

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

## Configuration

Drivers take a `Config` struct; zero values are defaults.

- `host.Config{Binds, TempDir, Prefix, Logger}`. Build `Binds` with `host.ResolveBinds(map, tempDir)`.
  It refuses `/`, non-directories, sources that contain the temp dir, and destinations other than
  `/bin /usr /lib /lib64 /etc`.
- `runc.Config{Runtime, TempDir, Prefix, IDPrefix, Hostname, CgroupParent, HostBinds, Logger}`.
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
scripts/gate-sandbox.sh   # from the wisp repo root: build, vet, gofmt, -race tests, ≥90 % coverage per package
```

## Limitations

- Linux only; both drivers need root. Rootless runc is future work.
- `runc` reports no exit code for the init process of a detached container (`Wait` returns -1).
- `List`/`Adopt` (the `Inventory` part of `Backend`) read an owner record each driver writes
  into its directory (jail: `.sandbox-owner.json`; runc: `owner.json` in the bundle). Jails
  and bundles made before the record existed are not listed and must be cleaned by hand.
  A jail counts as `Running` while the process that made it is alive in the same PID
  namespace; a record from another PID namespace always counts as running (never reaped).
- No seccomp profile, no uid slots, no Docker Engine backends yet (RFC 056, Phase 3).
