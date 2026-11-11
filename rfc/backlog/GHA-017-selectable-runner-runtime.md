---
id: GHA-017
title: Selectable runner runtime (sysbox-runc | runc | host) with an opt-in host confinement layer
state: TODO
owner: ""
priority: medium
depends: []
created: 2026-11-11
found-in: payment tests (arx-nodes-monorepo, branch ci/gha-scaleset-runners) fail on gha-scaleset runners - bwrap can't mount /proc under Sysbox
---

# GHA-017 — Selectable runner runtime and host confinement

## Context

### The failing case (reproduced 2026-11-11 on bbb-invoices)

The payment integration tests (`tests.yaml`, job "Payment SQL, fork and Nexo
contracts"; `services/payment-service/tests/commerce/m1_nexo_composition.rs`,
`run_m1_nexo_composition.py`, `nexo-gateway/tests/support/subscription_gateway.rs`)
start nexo-service and nexo-gateway under bubblewrap so each gets a private
`/tmp`, a read-only `/` and its own pid namespace:

```
bwrap --die-with-parent --unshare-pid --ro-bind / / --tmpfs /tmp --proc /proc --dev /dev -- true
```

They run inside a fixture container that the job starts on the runner's
private dockerd (`--cap-add SYS_ADMIN`, seccomp and AppArmor unconfined).
Under Sysbox (CE 0.7.1, kernel 6.8) this fails:

```
bwrap: Can't mount proc on /newroot/proc: No such file or directory
mount("proc", "/newroot/proc", "proc", MS_NOSUID|MS_NODEV|MS_NOEXEC, NULL) = -1 ENOENT
sysbox-fs: Error during syscall mount processing ... (Error receiving first-child pid: EOF)
```

Isolated with a static reproducer (repeats bwrap's steps):

| new root | new pid ns | proc mount after pivot_root |
|---|---|---|
| bind of `/` | no / yes | OK |
| fresh tmpfs | no / yes | ENOENT |

i.e. Sysbox's mount interception fails for a procfs mount after
`pivot_root` into a fresh tmpfs, which bwrap always does. Same result
directly in the Sysbox container (no Docker-in-Docker). The same bwrap
command works in a plain runc container with `SYS_ADMIN` and seccomp/AppArmor
unconfined on the same host. Developers' machines (no Sysbox) are not
affected. Not fixable through gha-scaleset configuration today.

### Today

- `runner.runtime` exists (global, root only, default `sysbox-runc`) and
  accepts any runtime name registered in Docker; only Sysbox is tested.
- Containers are never privileged (`internal/runtime/docker.go` hostConfig).
- The runner image starts its own `dockerd`; that needs Sysbox, or
  `--privileged` without it.
- Per-job volumes (ID-mapped mounts into the runner's user namespace),
  `resmetrics` (`/var/lib/sysbox/docker`) and the preflight message
  ("install sysbox") assume Sysbox.
- GHA-003 plans the general runtime/engine capability model and Kata
  (VM per job). This RFC is a narrower, concrete step and must not
  conflict with it: the capability table here is GHA-003's, filled for
  three values.

## Goal

1. Workloads that Sysbox can't run (nested namespaces like bwrap, other
   mount-heavy tooling) can run on gha-scaleset runners without changing the
   workloads, on runners an admin explicitly designates for trusted jobs.
2. Such runners are still confined as far as possible, by an optional
   confinement layer the admin can switch on for any runtime.
3. Nobody gets a weaker runner by accident: the default stays `sysbox-runc`,
   weaker runtimes need an explicit root-level acknowledgement, and every
   feature a runtime can't provide is rejected at config load.

## Design

### 1. `runner.runtime` values

| Value | What the runner is | Job isolation from the host | Nested Docker | bwrap / nested namespaces |
|---|---|---|---|---|
| `sysbox-runc` (default) | container under Sysbox, unprivileged | user namespace + Sysbox, host kernel | yes, unprivileged | no (Sysbox bug above) |
| `runc` | container under runc, **privileged** | none from the container itself: a privileged container can take over the host | yes | yes |
| `host` | the runner runs as a process tree on the host, no container | none from a container; depends entirely on confinement (§3) | via a private rootless dockerd (§4) or none | yes, if unprivileged user namespaces are permitted (§4) |

`runc` is always privileged: an unprivileged runc container can't start the
runner's dockerd, so that variant has no use. Other runtime names are
rejected (closed list; GHA-003 extends it, e.g. Kata).

### 2. The acknowledgement gate (root only)

`runc` and `host` let a job reach the host unless confined. To use them the
root config must say so explicitly:

```yaml
runner:
  runtime: sysbox-runc          # root default
  allowedRuntimes: [sysbox-runc, runc]   # root only; default [sysbox-runc]
aux:
  payments:
    labels: [self-hosted, trusted-nested]
    runner:
      runtime: runc             # allowed because the root lists it
```

- `runner.allowedRuntimes` (root only, default `[sysbox-runc]`) lists the
  runtimes any profile may use. A profile choosing a runtime not listed is a
  config error naming the key to change. This is the "I know these runners
  can reach the host" switch, kept in the one place only the host admin edits.
- `runner.runtime` becomes per profile (today root only), bounded by
  `allowedRuntimes`. This lets one host run normal Sysbox runners and a
  separate trusted scale set (own labels, own `runs-on`) side by side.
- Startup logs a WARN per profile not on `sysbox-runc`, and
  `gha_scaleset_runtime_info{profile,runtime,confinement}` is exported.

### 3. Confinement layer (any runtime, opt-in)

The question: can chroot / pivot_root protect the host? On their own, no:

- **chroot** is not a security boundary for root (escapes are trivial with
  `CAP_SYS_CHROOT` or an open directory fd), and a privileged container or a
  host process is root-equivalent.
- **pivot_root** in a new mount namespace is better (old root unmounted, not
  reachable by path) and is what containers already do. But a privileged
  process can still mount host devices, load modules, write `/sys`, use raw
  I/O, or re-enter host namespaces via `/proc/1/ns/*`.

What actually confines is the combination containers use, applied
deliberately. Proposed `runner.confinement` (per profile; root sets the
minimum), applied to every runtime:

```yaml
runner:
  confinement:
    enabled: true               # default false for sysbox-runc (already confined), true for runc and host
    readOnlyRoot: true          # runner sees / read-only except its work dirs and tmpfs /tmp
    userns: true                # map runner root to an unprivileged host uid range (host, runc where possible)
    dropCaps: true              # capability bounding set reduced to what nested workloads need
    seccomp: default            # default | unconfined | <path>
    noNewPrivileges: true
    hideHost: true              # masked /proc/sys, /sys/firmware, /dev except a minimal set; no host /run, /var/run/docker.sock
```

Per runtime:

| | `sysbox-runc` | `runc` (privileged) | `host` |
|---|---|---|---|
| mount ns + pivot_root into a private root | already | already | **added**: runner started in its own mount ns with pivot_root into an overlay of the image root fs (same image contents as the container runtimes) |
| user namespace (root inside != root outside) | already | **conflicts with privileged** (privileged + userns-remap is not supported by Docker); so `runc` cannot get this: documented as the main gap | added if permitted (§4) |
| capability reduction / no_new_privs | already | partial: privileged grants all caps; a "nearly privileged" profile (`SYS_ADMIN`, `NET_ADMIN`, seccomp/AppArmor unconfined, no device access) is offered as `confinement.dropCaps` for runc: enough for dockerd and bwrap (reproduced: bwrap works with `SYS_ADMIN` + unconfined), not `--privileged` | added |
| read-only host root, masked /proc /sys | already | applied through Docker options (`ReadonlyPaths`, `MaskedPaths`) | added |
| cgroup limits (CPU, memory, pids, IO), slices | as today | as today | runner placed in a transient systemd scope under `gha-runners.slice` |
| firewall (`gha-ci` rules) | as today | as today | own network namespace with a veth on `gha-ci`, so the same rules apply |

The honest summary for the RFC's acceptance: confinement makes `runc` and
`host` runners hard to break out of by accident and by ordinary tooling, but
**without a user namespace a determined job with `SYS_ADMIN` can still reach
the host kernel**. `runc` + confinement is "trusted jobs, defence in depth",
not a security boundary. `host` + confinement *with* a user namespace is the
strongest of the two and close to an unprivileged container.

### 4. The `host` runtime

The runner is a process tree on the host, started by the daemon:

- **Root fs:** the configured runner image is unpacked once per image digest
  (`docker image save` / export into `/var/lib/gha-scaleset/rootfs/<digest>`,
  read-only), and each runner gets an overlay (image lower, per-runner upper
  on its disk image or a dir) as its root. So the job environment equals the
  container runtimes' (same tools, same entrypoint).
- **Start:** `unshare` mount, pid, uts, ipc, net (+ user if enabled) →
  pivot_root into the overlay → mount fresh `/proc`, `/dev` (minimal),
  `/sys` (read-only) → join the runner's cgroup scope → exec the entrypoint
  as uid 1001. Implemented in Go (`internal/runtime/host`), a second
  `runtime.Runtime` implementation (Lifecycle, Inventory, Inspector);
  `Pid`/`Wait`/`List` map to the process tree, owner keys are kept in a
  state file instead of container labels.
- **Nested Docker:** the entrypoint's dockerd runs inside the runner's
  namespaces. With a user namespace it must be rootless-capable (dockerd in
  userns, fuse-overlayfs or native overlay in userns on kernel ≥ 5.11); the
  image's entrypoint gets a mode for that. Without userns it runs as real
  root in its own mount/net namespaces (no stronger than `runc`).
- **Unprivileged user namespaces on the host:** bbb-invoices (Ubuntu,
  kernel 6.8) has `kernel.apparmor_restrict_unprivileged_userns = 1`.
  Unprivileged processes inside the runner (bwrap!) need an AppArmor profile
  allowing `userns`, or the restriction lifted for the runner's profile.
  The daemon installs a dedicated AppArmor profile for host runners (allow
  `userns`, deny the rest of the host) instead of changing the sysctl
  globally. To verify in the spike.
- **Per-job volumes:** attached with the same ID-mapped mount code (the
  runner has a real host pid and userns), so likely supported; to verify.
- **Cleanup:** kill the scope, unmount the overlay and staging mounts,
  remove the upper dir and the disk image; leftovers adopted/removed at
  start like containers.

### 5. Capabilities per runtime (rejected at load, never at job time)

| Feature | sysbox-runc | runc | host |
|---|---|---|---|
| Nested Docker | yes | yes | yes (rootless with userns) |
| bwrap-style nested namespaces | no | yes | yes (with AppArmor userns allowance) |
| Per-job volumes (repo/workflow) | yes | **no** (no userns to map into; rejected) | to verify, expected yes |
| Shared/extra volumes, noexec staging | yes | yes | yes |
| Disk cap (`max.diskMB`) | yes | yes | yes |
| Floors/limits (GHA-011) | yes | yes | yes (scope under the slice) |
| Per-runner metrics | yes | yes (fix: Docker data path for non-Sysbox) | yes (scope cgroup + own netns) |
| Registry cache | yes | yes | yes |

The table lives in code as GHA-003's capability model (one row per runtime),
so adding Kata later is one row.

### 6. Config, docs, metrics

- Option table: `runner.runtime` (per profile, enum), `runner.allowedRuntimes`
  (root), `runner.confinement.*` (per profile, root minimum for booleans:
  a profile may only turn confinement up). Schema, flags/env, examples
  (99-advanced; a new `14-trusted-nested-runner.yaml` with a Sysbox root and
  a confined `runc` profile for bwrap jobs), README "Runtimes" section with
  the tables above and the threat statement, PROJECT.md invariants updated
  (invariant 3 becomes "runners are isolated per their runtime; weaker
  runtimes need `allowedRuntimes`").
- Preflight: runtime-aware messages; `host` checks overlay, userns,
  AppArmor; `-check` reports the effective confinement per profile.

## Acceptance criteria

- [ ] `runner.runtime` enum (`sysbox-runc` default, `runc`, `host`), per
      profile, bounded by root `runner.allowedRuntimes` (default
      `[sysbox-runc]`); other names rejected.
- [ ] Capability table in code; unsupported features per runtime rejected at
      config load with the key to change.
- [ ] `runc`: privileged or confined ("nearly privileged") mode; Docker data
      path in resource metrics; preflight message.
- [ ] `host`: second `runtime.Runtime` implementation (rootfs from image,
      overlay per runner, namespaces + pivot_root, cgroup scope, veth on
      `gha-ci`, cleanup and adoption).
- [ ] `runner.confinement` for all runtimes as specified; measured in a live
      test what each switch blocks (escape attempts: mount host block device,
      write `/sys`, `nsenter` via `/proc/1/ns`, reach the Docker socket,
      reach a private IP).
- [ ] The bwrap command from Context passes on `runc` and on `host` runners,
      and the arx payment job passes on a trusted profile without changes to
      the tests.
- [ ] Sysbox profiles unchanged (no config change needed, same behaviour).
- [ ] Config/schema/flags/env/examples/README/PROJECT.md; tests within the
      size caps and coverage floors; live checks under `docs/spikes/`.
- [ ] Upstream: Sysbox issue filed with the static reproducer.

## Validation

- Unit: config enum/gate/capability rejections; host runtime with fakes for
  namespaces/mounts (the syscalls behind a port, like `privdrop`).
- Live (scratch scale sets on bbb-invoices, prod untouched): bwrap matrix
  from Context per runtime; escape attempts per confinement switch;
  per-job volumes on `host`; metrics; cleanup after kill -9 of the daemon.

## Open points

- `runc` + user namespace: Docker forbids privileged with userns-remap; an
  alternative is per-container userns via Docker 28+ `--userns` modes if they
  allow what dockerd-in-runner needs. Verify; if it works, `runc` gains the
  missing boundary.
- `host` rootless dockerd: storage driver and cgroup v2 delegation inside a
  user namespace; measure build performance vs Sysbox.
- Whether `host` without user namespaces should be allowed at all, or only
  with `confinement.userns: true`.
- Effort estimate: `runc` + gate + confinement for runc ≈ 3–4 days; `host`
  ≈ 1.5–2 weeks (rootfs, namespaces, cgroups, net, cleanup, rootless
  dockerd, AppArmor), plus live verification.

## Completion
- Commit/PR:
- Date:
- Notes:
