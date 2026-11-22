---
id: GHA-038
title: Attach per-job volumes when the job-started hook asks, not on GitHub's JobStarted message (~45 s per job)
state: TODO
owner: ""
priority: high
depends: [GHA-035]
created: 2026-11-21
found-in: arx-messnenger on-prem runs r01/r02 (2026-11-21): "Set up runner" 45 s in every one of 62 jobs (p50 45 s, p90 47 s) = 43 runner-minutes per run, 9 % of all runner time
---

# GHA-038 — Attach per-job volumes on the hook's request

## Context

Every job on a runner with per-job volumes (`volumes.repo`, `volumes.workflow`) spends
~45 s in "Set up runner": the in-image job-started hook (`image/job-started.sh`) waits for
the volumes, which the daemon attaches when it processes GitHub's **JobStarted** message.

Measured (arx-messnenger r01/r02, three hosts, 0.21.2/0.21.3):

- the attach itself: `volume_attach_seconds{phase="mount"}` ~1 ms, `{phase="scheduled"}`
  ~0.04 ms (GHA-035 already moved it off the event loop);
- the wait is **GitHub's delivery**: the scale set long-polls the message queue (50 s
  cycle). A JobStarted message is delivered at the start of the *next* poll, never during
  the current one: in the daemon log every `job started` comes ~0.1 s after a new
  `Getting next message`, and the runner had been assigned the job ~50 s earlier
  (`runner started` → `job started` p50 51 s, max 54 s);
- so a job waits for a full poll cycle (~45-50 s), every time, on every host.

GHA-035 removed the daemon-side queueing; the remaining wait is the message, not us.

## Goal

The hook gets its volumes within ~1 s of asking, independent of GitHub's message timing.
Correctness unchanged: a job never runs on the wrong repo's volume, and never without its
volumes.

## Design (proposal)

The hook knows the job: the runner exports `GITHUB_REPOSITORY` (`owner/repo`) and
`GITHUB_WORKFLOW_REF` to the job-started hook. That is exactly what `jobKey` needs (repo:
owner/repo; workflow: owner/repo + workflow file). So the hook can *request* the attach:

1. The hook writes a request into its runner's own state (e.g. `/run/gha-attach` with
   `repo=<owner/repo>` and `workflowRef=<ref>`), then waits as today.
2. The daemon watches for it. It already reads `/run/gha-phases` from the container; a
   short poll (e.g. 0.5 s, only for runners with volumes and no job yet) or an inotify on
   the container's `/run` is enough. It attaches the volumes for that key.
3. **Trust:** the request comes from inside the runner, so it is a claim, not a fact. The
   daemon accepts it only if it matches what GitHub says about the job:
   - the runner's scale set and labels must be the ones the volume is configured for
     (as today);
   - when JobStarted arrives, the daemon compares its repo/workflow with what it attached.
     **Mismatch → the runner is killed and the job fails** (logged, counted as
     `volume_attach_total{result="mismatch"}`); no data was written by a step yet only if
     the check lands before the first step, so see 4;
   - alternatively (stricter, needs the API): look the job up via the REST API
     (`GET /repos/{owner}/{repo}/actions/jobs/{job_id}`, job id from the runner's
     `ACTIONS_ID_TOKEN`/`GITHUB_JOB`) before attaching. Costs one API call per job and
     needs Actions: Read; decide in review.
4. Exposure window: the volume is per-repo (`/srv/gha/repos/<owner>/<repo>`). With option 3a,
   a malicious job of repo A claiming repo B gets B's cache for at most until JobStarted
   arrives (~50 s), then is killed. With 3b, never. Repos sharing a runner group across
   trust boundaries should use 3b; single-tenant groups (the arx case) can use 3a.
5. JobStarted remains the fallback: a hook that cannot write the request, or an old image,
   behaves exactly as today.

## Alternatives considered

- Shorter long-poll timeout: not ours (server side; the client only sets an upper bound).
- Attaching on JobAvailable/JobAssigned: those messages arrive before a runner exists or
  carry no runner name; and they have the same delivery delay.
- Attach the repo volume at runner start for a *pinned* single-repo scale set: simplest,
  zero wait, no trust question; only works when a scale set serves one repo. Worth adding
  as a config flag (`volumes.repo.prefetch: <owner/repo>`) beside the general mechanism.

## Acceptance criteria

- [ ] With the new image + daemon, "Set up runner" on a volume job is < 5 s p90.
- [ ] A request for the wrong repo is rejected or the runner killed (test with a fake hook).
- [ ] Old images keep working (JobStarted path).
- [ ] Metrics: `volume_attach_seconds{phase="requested"}` (hook request → attached).
- [ ] README + example updated; gate green.

## Completion
- Commit/PR:
- Date:
- Notes:
