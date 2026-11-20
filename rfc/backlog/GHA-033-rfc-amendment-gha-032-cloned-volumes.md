---
id: GHA-033
title: "RFC amendment: GHA-032 cloned volumes - as implemented (ref facts via API, zfs copies, managed image, names)"
state: TODO
owner: ""
priority: high
depends: []
created: 2026-11-20
found-in: GHA-032 implementation and live runs on bbb-invoices 2026-11-19/20; owner answers to QUESTIONS Q8-Q10 and the loop-device discussion 2026-11-20
---

# GHA-033 — RFC amendment: GHA-032 as implemented

## Context

[GHA-032](../wip/GHA-032-cloned-volumes.md) (WIP, branch
`feat/gha-032-cloned-volumes`) was implemented headlessly. The
implementation differs from the RFC text in the points below. AGENTS.md §7:
deviations are not silent; they are proposed here, accepted by the owner,
then folded back into GHA-032. Points marked **owner-accepted** were decided
by the owner in conversation (2026-11-20); the rest are the implementer's
choices and **need acceptance**.

## Goal

GHA-032's text matches the shipped behavior, so the RFC stays authoritative.

## Scope: the amendments

| # | RFC says | Implemented | Why | Status |
|---|---|---|---|---|
| 1 | `refs`, `protectedRef` are driver facts | Read from the GitHub REST API at job end (`GET /repos/{o}/{r}/actions/runs/{run}`, `GET .../branches/{b}`), only for rules whose other fields matched; fork/PR runs never match a ref rule; a failed lookup never promotes. App permissions *Actions: Read* (+ *Contents: Read* for `protectedRef`), checked at start. | Scale-set job messages carry no ref and no protection flag; `GITHUB_REF` is job-supplied. | owner-accepted (Q8) |
| 2 | `uri`: "the daemon may create a loop-mounted image" | Opt-in `source.clone.image.{size,file,preallocate}`: the root phase creates a sparse btrfs image and loop-mounts it at `uri` (direct I/O, `discard=async`). Without `image`, `uri` must already be on the backend's file system. Only backends that declare an image file system (`clonevol.Info.ImageFS`: btrfs) allow it. | Hosts have no spare disk; implicit image creation surprised (Q9). | owner-accepted (Q9, 2026-11-20: "do both") |
| 3 | zfs: "an old base lingers until its last clone is gone" | A new zfs base is an independent copy (`zfs send \| receive`), not a clone of the runner's clone; a replaced base still in use is renamed `retired-*` and destroyed when its last clone ends; `refquota` caps base + growth. | A zfs clone pins its origin; promoting via clones chained every runner clone forever (found live). | owner-accepted (Q10: "must keep working for zfs") |
| 4 | Backend "capabilities: can it enforce maxSize" | Both backends enforce it; instead the optional `ReferencedLimit` ability says *what* the limit caps (zfs: base + growth; btrfs: growth, set to `maxSize - base`). Other optional abilities: `Renamer`, `Freezer`. | Both can; the difference is the quantity. | needs acceptance |
| 5 | `source` union incl. `directory` | Only `clone`; other volumes keep `hostPath`. | No second source type yet; adding one is a new `VolumeSource` field. | needs acceptance |
| 6 | `gha-scaleset volume rollback <name>` | `-volume-rollback -profile <p>` | The CLI has flags, not subcommands, for operator actions. | needs acceptance |
| 7 | `result: success` in the example | GitHub's value is `succeeded` (also `failed`, `canceled`; lower-cased) | Observed in production logs (39 `succeeded`, 4 `failed`). | needs acceptance (editorial) |
| 8 | Metrics `..._clone_size_limit_bytes`, `..._size_limit_bytes`, `..._fs_used_bytes` | `gha_scaleset_volume_size_limit_bytes{kind=runner\|base}`, `..._fs_free_bytes`; no `fs_used` | One metric with a `kind` label; used = size - free is derivable from node metrics. | needs acceptance |
| 9 | (not in RFC) | btrfs: base sizes from `btrfs filesystem du` (cached per generation), not the qgroup | Simple quotas don't count a snapshot's shared bytes (Q10). | owner-accepted (Q10) |
| 10 | (not in RFC) | Free-space reserve fixed at 5 GiB | RFC asks for a reserve, no value. | needs acceptance |

Related, outside GHA-032 but done on the same branch: loop devices of
`internal/diskimg` (registry cache image, runner disks) use direct I/O and
an already attached device is switched online
([GHA-034](GHA-034-loop-devices-direct-io.md)).

## Design notes

No code change: GHA-032's sections "Configuration", "`clone`", "Size
limits", "Metrics" and "Scope" get the implemented text; its
"Implementation notes" shrink to the history that isn't in the spec.

## Acceptance criteria

- [ ] Owner accepts or rejects each "needs acceptance" row; rejected rows
      become code changes in GHA-032 (not here).
- [ ] GHA-032's text updated with every accepted row; its examples load
      with the current schema.
- [ ] This ticket archived with a link to the GHA-032 commit.

## Validation

`config_test`: GHA-032's configuration block loads (explicit `^...$`
anchors included, `TestRefreshRuleExplicitAnchors`).

## Completion
- Commit/PR:
- Date:
- Notes:
