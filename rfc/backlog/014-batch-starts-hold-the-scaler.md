---
id: "014"
title: "Scaler: a batch of starts holds the lock, so it is slow and starts spare runners"
state: TODO
owner: unassigned
depends: ["013"]
---

# RFC 014 — starting many runners

## Status
TODO. Found 2026-12-28 on bbb-invoices, instance `monsbom` (`5511179`), after RFC 013.

## Problem
`HandleEvent` and `Tick` hold `s.mu` in `reconcileLocked` until every wanted runner has been
created, one after another (`adapters/ci/scaler/scaler.go`). A create takes 3 to 15 s on a busy
host. While a batch runs, nothing else is handled:

1. **Slow.** The last of N jobs waits for N creates. With 8 jobs the last runner was up 70 s after
   the event, and its job started 127 s after the run did.
2. **Spare runners.** A job that ends during the batch is not seen: the hub's exit event and the
   CI system's completion wait for the lock. The next `Tick` forgets the ended runner (`Sync`,
   "gone from the hub") but still has the old demand, which counts the ended job, and starts a
   replacement. No job is left for it; it idles until `runner.timeouts.idle` (30 min) and books
   its min meanwhile.
3. **Noise.** Completions handled after the hub began removing the sandbox log `runner removal
   failed … sandbox removal in progress`, which is no failure, and count in
   `runner_remove_failures_total`.

### Evidence (journal, 2026-12-28, CET)

| Time | What |
|---|---|
| 08:41:21 – 08:42:26 | 9 runners started for 9 jobs; `910c1f54` ended its job at 08:42:12 |
| 08:42:26 | `910c1f54` "gone from the hub"; 08:42:43 a 10th runner (`438523c6`), without a job |
| 08:56:41 – 08:57:45 | 8 runners started for 8 jobs; `063b174f` ended its job at 08:57:27 |
| 08:57:45 | `063b174f` "gone from the hub"; 08:58:10 a 9th runner (`a99fddee`), without a job |

Both spare runners later took a job of another run; without one they would have idled.

## Goal / scope
- A batch of N runners takes about as long as the slowest few creates, not their sum.
- An ended job is never answered with a new runner.
- `sandbox removal in progress` is not reported as a failure.

Out of scope: how long one create takes.

## Design
1. **Reserve under the lock, create outside it.** `reconcileLocked` puts a runner in state
   `starting` into `s.runners` (it counts towards the target), then a worker registers, prepares
   and creates it without `s.mu`. The result is recorded under the lock. At most
   `StartParallel` (default 3) creates run at once.
   - `Sync` skips runners that are `starting`: the hub may not have them yet (RFC 013's rule).
   - A failed create removes the entry and revokes the registration, as today; a refusal
     (`hub.ErrAdmission`) stops further starts of this round.
   - `Shutdown` waits for creates in flight, then applies its rules to them.
   - The hub is already safe for concurrent `Create` (`reserve` claims the slot under its lock).
2. **Count ended jobs.** Keep the number of runners that ended a job since the last event with a
   `Demand`, and use `demand - ended` in `targetLocked`. A new `Demand` resets it.
3. **Expected answer.** `retireLocked` treats `hub.ErrRemoving` like `sandbox.ErrNotFound` for logs
   and counters, but keeps the runner until the hub's event says that the sandbox is gone.

Step 2 alone removes most spare runners and is the smallest change; step 1 is what makes batches
fast.

## Acceptance criteria
- [ ] With a `Create` that takes 100 ms, 9 runners at `StartParallel: 3` are up in about 300 ms.
- [ ] An exit or completion that arrives during a batch is handled before the batch ends.
- [ ] A job that ends during a batch does not lead to another runner (fails without the change).
- [ ] `Sync` during a batch keeps `starting` runners; RFC 013's test still passes.
- [ ] A failed and a refused create leave no entry, no registration and no booking behind.
- [ ] `Shutdown` during a batch leaves no sandbox that nobody tracks.
- [ ] `ErrRemoving` neither warns nor counts as a failed removal.
- [ ] `go test -race`; `scripts/gate.sh` green.
- [ ] Live: 8 jobs at once start exactly 8 runners.

## Open questions
- `StartParallel` as a config key (`runner.startParallel`) or a constant? Default until answered:
  a constant.
