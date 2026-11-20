---
id: GHA-034
title: Loop-mounted disk images use direct I/O (registry cache, runner disks, cloned-volume image)
state: TODO
owner: ""
priority: medium
depends: []
created: 2026-11-20
found-in: owner question on loop-device performance (QUESTIONS Q9), measurements on bbb-invoices 2026-11-20
---

# GHA-034 — Loop devices with direct I/O

## Context

`internal/diskimg` attaches image files to loop devices for the registry
cache (`storage.cap: hard`), per-runner disks (`runner.resources.max.diskMB`)
and, since GHA-032, a cloned volume's managed image. It attached them
buffered (`LO_FLAGS_AUTOCLEAR` only): every write was cached twice, in the
file system inside the image and again as the host's page cache of the image
file, and flushed twice.

Measured on bbb-invoices 2026-11-20 (QEMU disk, 4 GB `dd oflag=direct`,
single runs): native ext4 ~420 MB/s; ext4 in an image ~130 MB/s buffered,
~260 MB/s direct; btrfs in an image ~114 / ~143 MB/s. Small-file work
(extracting the `node:22` tree, 27k files, plus `sync`) was within noise of
native in every mode (13-20 s). Production: `/dev/loop0`
(`/srv/gha/registry-cache.img`) has `dio=0`.

## Goal

Every loop device diskimg sets up uses direct I/O where the kernel allows it,
and the state is visible.

## Scope

- `LO_FLAGS_DIRECT_IO` at attach time (`LOOP_CONFIGURE`).
- `diskimg.DirectIO(mount)`: reads `/sys/block/loopN/loop/dio`; switches an
  already attached device online (`LOOP_SET_DIRECT_IO`), so the production
  registry cache image gets it at the next storage run without a remount;
  reports `false` (not an error) when the kernel refuses (backing file
  system or block-size mismatch).
- Registry cache storage and the cloned-volume image log `directIO`; a
  refusal is a warning. Legacy `deploy/registry-cache-storage.sh` switches it
  too.
- Out: runner disks log nothing per runner (high volume); they get the flag
  at attach time.

## Design notes

What is lost: the host's page cache of the image file (a duplicate of the
inner file system's cache; memory is freed) and write merging there (matters
on spinning disks). Durability is unchanged: flushes pass through either way.

## Acceptance criteria

- [x] Flag set at attach; online switch; sysfs check; refusal = warning.
      Unit tests (`internal/diskimg`, `cmd/gha-scaleset`).
- [x] README: registry cache storage, runner disk table, "what a managed
      image costs".
- [ ] Live: registry cache restart on a host, `losetup -l -O NAME,DIO`
      shows `1`, cache keeps serving. **Production change: owner approval
      first.**

## Validation

`make gate`; on a host: `losetup -l -O NAME,DIO`, `cat
/sys/block/loop0/loop/dio`.

## Completion
- Commit/PR:
- Date:
- Notes:
