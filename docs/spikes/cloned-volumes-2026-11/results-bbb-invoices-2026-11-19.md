# GHA-032 spike: cloned `/var/lib/docker` on btrfs (bbb-invoices, 2026-11-19)

Host: bbb-invoices, kernel 6.8.0-147-generic, btrfs-progs 6.6.3, Sysbox CE
0.7.1 (ID-mapped mounts: yes, shiftfs: no), runner image
`gha-runner:0.19.2`. Pool: a 60 GB btrfs image file on a loop device
(`/srv/gha-spike/pool.img` on the ext4 root disk), so its write throughput
is the loop's, not the disk's (~40-47 MB/s direct writes measured in step 3).
Warm base: `node:22`, `python:3.12`, `golang:1.25` pulled by a runner into a
subvolume, then made read-only: 4.2 GB.

Script: [`spike.sh`](spike.sh) (`spike.sh 1..5|all|cleanup [N]`, as root).

| # | question | result |
|---|---|---|
| 1 | nested overlay2 on a btrfs clone inside a Sysbox runner | **works.** `docker info`: driver `overlayfs`, 3 images; `docker run` from the base works in a clone |
| 2 | does Sysbox rewrite the bound clone (ID shifting)? | **no.** Owner of the clone's files unchanged; exclusive bytes after a full boot (dockerd start): 172 KB of a 4.2 GB base. Boot + dockerd ready: 10.0 s, same as an empty dir |
| 3 | quota on a clone | **works.** Exclusive limit 1 GiB on the clone's qgroup: the job's write stops at 1023 MiB with an error (`dd` rc 1, EDQUOT); base and other clones unaffected |
| 4 | clone of an exited runner's state | **dockerd starts cleanly.** The leftover container shows as `Exited (255)`, the leftover named volume persists, new runs work. Leftovers carry over into the next base unless a prepare step removes them |
| 5 | burst of 10 runners pulling the same 3 images (4.2 GB) from a warm local registry | see below |

## Burst (step 5)

Each runner: start dockerd, then `docker pull` the 3 images from a local
`registry:2` already holding them (the "warm registry cache" case). Page
cache dropped before each mode. Times in ms.

| mode | wall (all 10 done) | dockerd ready p50 / max | pulls p50 / max |
|---|---|---|---|
| clone of the warm base | **65 s** | 7.9 s / 19.5 s | **16.6 s / 28.1 s** |
| empty `/var/lib/docker` | **1918 s** | 21.7 s / 55.9 s | **1805 s / 1855 s** |

The empty case writes every extracted layer 10 times (~4.2 GB compressed,
more uncompressed, per runner) through the same disk; with clones the layers
already exist (`Already exists` for every layer: only manifests are
fetched). On this pool the empty case is write-bound on the loop device, so
the absolute numbers exaggerate what a fast native disk would show; the
ratio is the point: the work that scales with N is gone.

## Conclusions for the implementation

- No blocker. btrfs is the first backend.
- ID shifting is not an issue on kernels with ID-mapped mounts; record the
  Sysbox mode at startup, warn if shiftfs/chown shifting is in use.
- Quota: per-clone qgroup limit on exclusive bytes; the volume `maxSize`
  limit is set to `maxSize - base size` at clone time.
- Leftovers (exited containers, volumes) survive into the next base; they're
  a `prepare` concern for the operator (no Docker-specific logic in the
  volume code, as agreed).
- A loop-mounted pool is slow for writes; production should put the pool on
  a native btrfs filesystem (or a fast disk) where possible. The daemon may
  still create a loop image when `uri` isn't on btrfs.

## Implementation run (same day, gha-scaleset 0.20.0-rc5)

A scratch profile (own scale set `gha-cv`, own metrics port; production
untouched) with `volumes.docker.source.clone` on an 80 GB btrfs pool (loop
image), refreshed by a bench workflow (`events: [push]`), real GitHub jobs.

Found and fixed on the way (QUESTIONS.md Q10, RFC Implementation notes):
- promotion EPERM: the dropped daemon needed CAP_FOWNER (the runner's dockerd
  leaves its clone owned by root);
- simple quotas under-count a snapshot's shared bytes: base sizes from
  `btrfs filesystem du`;
- containers exit before GitHub reports the job result: the clone now waits
  for it.

Seed job: promoted, swapped in after the interval; `gha_scaleset_volume_*`
metrics as designed (`base_bytes{slot="active"}` 4.32 GB, clone time ~0.1 s).
Burst of 6 real jobs: all 6 promoted with their results.

Burst of 6 runners started at once on the real pool, each pulling the same
3 images (4.3 GB) **through the production registry cache** (page cache
dropped first):

| mode | wall | pull time per runner (ms) |
|---|---|---|
| clone of the active base | **45.5 s** | 16 610 - 24 309 |
| empty `/var/lib/docker` | **658.7 s** | 530 938 - 625 418 |
