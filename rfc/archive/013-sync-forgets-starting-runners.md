---
id: "013"
title: "Scaler: Sync forgets runners started while it waits for the lock"
state: DONE
owner: dit-darius
depends: []
---

# RFC 013 — Sync must not forget runners that are starting

## Status
DONE 2026-12-28 at commit `5511179` (branch `claude/job-spec`), released as
`0.0.1-claude-job-spec-20261228070026-5511179` and running on bbb-invoices, instance `monsbom`.
Found there the same day with `0.0.1-claude-job-spec-20261216161523-70b94da`, when eight jobs
arrived at once. Follow-up: RFC 014 (spare runners, slow batches).

## Problem
`Scaler.Sync` (`adapters/ci/scaler/adopt.go`) lists the hub's sandboxes **before** it takes
`s.mu`, then forgets every tracked runner that is not in that list. `HandleEvent` holds `s.mu`
while it starts all wanted runners one after another. A tick during such a batch does this:

1. `Sync` takes the list: only the runners created so far are in it.
2. `Sync` waits for `s.mu` while `HandleEvent` creates and tracks more runners.
3. `Sync` gets the lock and compares the new `s.runners` with the old list. Each runner created
   in between is "gone from the hub", although its sandbox is running.
4. The `Tick` that follows sees too few runners and starts replacements.

### Evidence (journal, 2026-12-28, CET)

| Time | What |
|---|---|
| 00:24:43 – 00:26:16 | one event starts 8 runners in turn (5 – 28 s each) |
| about 00:24:46 – 00:24:52 | `Sync` takes its list (inferred: it kept `ed0e7a5c` and `2c7f743f`, not `21c2930e`, whose create began about 00:24:52) |
| 00:26:16 – 00:26:17 | 6 of the 8 `runner removed … why="gone from the hub"`; 4 `revoke failed … job still running` |
| 00:26:47 – 00:28:13 | 5 replacements started; the next start is refused, `10 of 10 sandboxes in use` |
| 00:57:48 – 00:58:20 | 3 replacements that never got a job removed as idle |

Four of the six were running jobs. GitHub refused to delete their registrations, so the jobs
went on. The other two had no job yet: their registrations were deleted, and two jobs had to
wait for replacements (they started 171 s and 208 s after the push).

It happened again on the next batch, still without the fix: 8 runners started between 07:54:54 and
07:55:56, and 4 of them (`1c2ea793`, `86b9c155`, `5750c65c`, `53d9c9bc`) were `gone from the hub`
at 07:55:56, the moment the last start ended.

### Impact
- **Resources of a running job are released.** `goneLocked` releases the runner's job volume
  slots, capped disk, per-runner volumes and registry cache token. This install uses none of
  these; one that does could lose them in the middle of a job.
- An idle runner's registration is deleted, so it can never take a job.
- The forgotten runner has no job timeout and no job metrics or `job summary` line. Its sandbox
  still counts against `maxRunners` in the hub, but not in the scaler.
- Unneeded replacements hold room until `runner.timeouts.idle` (30 min).

It needs a tick (every 30 s) during a batch of starts, so slow starts and large batches make it
likely.

### Not affected
runbox 1.0 (`main`): its scaler has no periodic comparison with a list.

## Goal / scope
A runner is forgotten by `Sync` only if the hub did not have its sandbox **after** the runner was
tracked. Dropped hub events must still be repaired by `Sync`.

Out of scope, a ticket of its own if wanted: starting runners in parallel, or without holding
`s.mu` for the whole batch.

## Design
Take `s.mu` before `List`:

```go
func (s *Scaler) Sync(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	infos, err := s.sb.List(ctx, s.o.Client)
	if err != nil {
		return fmt.Errorf("list runners: %w", err)
	}
	// … as before
}
```

`startLocked` tracks a runner under the same lock, after `Create` returned, so every tracked
runner that still exists is in the list.

- **Lock order.** `s.mu`, then the hub's lock. `startLocked` → `learnIDs` already calls `List`
  under `s.mu`; the hub reports to the scaler through a channel, not by calling it.
- **Cost.** The hub lists from memory. A remote `Sandboxes` would hold `s.mu` for a round trip,
  as `learnIDs` does today.

Alternative, not chosen: keep the list outside the lock and skip runners whose `started` is later
than the time it was taken. It works too, but depends on comparing times instead of on the lock.

`RunnerInfos` also lists before locking. That is harmless: it only fills in container ids and
never removes a runner. `Adopt` runs before events are served.

## Acceptance criteria
- [x] `TestSyncKeepsRunnersStartedMeanwhile`: runners started between `Sync`'s list and its
  comparison stay tracked, and nothing is revoked. It fails without the change.
- [x] A runner whose sandbox is gone is still forgotten by `Sync` (the existing `Sync` tests in
  `scaler_test.go` pass unchanged).
- [x] `go test -race` passes for `scaler` and `app`; `scripts/gate.sh` is green (in the release
  workflow, run 52245056513).
- [x] Live: in batches of 8 and 9 jobs that span ticks, no runner that is starting or running is
  forgotten.

The last criterion first also asked for no `gone from the hub` line and no more runners than jobs.
That is not met, for another reason, and moved to RFC 014: the three such lines since the fix
(`910c1f54`, `063b174f`, `a6f29956`) are runners whose job had ended.

The test is in `adapters/ci/scaler/syncrace_test.go`.

## Open questions
None blocking.
