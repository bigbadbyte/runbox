---
id: GHA-030
title: Relay container:/services: credentials: logins to the registry cache so private job images are cached
state: TODO
owner: ""
priority: medium
depends: []
created: 2026-11-16
found-in: colleague's CI job with a private ghcr.io `container:` image + `credentials:` (hoster-b-1, 0.15.0) - works but pulls every layer from GHCR directly; same behavior verified on 0.15.1
---

# GHA-030 — Relay `credentials:` logins to the registry cache

## Context

The registry cache has two distinct mechanisms, and only one of them has a
gap:

| Piece | Status |
|---|---|
| **Verification:** for a private manifest, HEAD upstream with the runner's own credentials; serve cached content only if upstream accepts (`internal/regcache/doc.go`, `regcache.go`) | implemented and live-verified |
| **Delivery:** how the cache learns a runner's credentials (`docker-credential-gha watch`, GHA-021) | implemented for the runner's `~/.docker/config.json` and the job-home config (`_work/_temp/_github_home/.docker/config.json`); **not for the workflow `credentials:` field** |

For `container:` / `services:` with `credentials:`, the actions runner
performs the login itself, in its **own temporary Docker config**, which the
watcher does not cover. The cache then has no credentials to verify, refuses
(correctly — unverified private serving would leak images across jobs), and
dockerd falls back to GHCR directly with the runner's valid login.

Evidence (`docs/spikes/docker-logins-2026-11/results-bbb-invoices-2026-11-11.md`,
run on 0.15.1): the `credentials-field` probe job succeeded but caused all 32
cache refusals of that run; the image was pulled directly from GHCR. GHA-021
recorded this as a known limitation, not a design rejection.

**Impact:** every job using a private `container:` or `services:` image
re-downloads it from GHCR on every run — latency and rate-limit exposure,
zero cache benefit. Reported by a colleague; confirmed on bbb-invoices.

**Not a version issue:** 0.15.0 and 0.15.1 behave identically here. Do not
tell users an upgrade fixes it.

Unrelated ticket, for orientation: GHA-028 is about the *daemon* pulling the
runner image with credentials, not about job-container logins.

## Goal

A private image referenced by `container:` or `services:` with
`credentials:` is pulled **through the registry cache**, with the same
per-runner upstream verification as every other private pull — no weakening
of the authorization invariant, no behavior change for any other login path.

## Scope

**In:**
- locating the actions runner's temporary `credentials:` config reliably
- extending the login relay to cover it (login, re-login, removal)
- handling the login→pull race (below)
- `container:` and `services:` cases
- probe coverage proving cache hits instead of refusals; README limitation
  removed

**Out:**
- dind inside a job (never uses the cache, by design)
- a job's custom `DOCKER_CONFIG` elsewhere, or job-configured credential
  helpers (stay documented as not relayed)
- changes to the verification mechanism itself
- GHA-023 split concerns (the relay stays with the sandbox/hub side there,
  unchanged)

## Design notes

### 1. Discovery: where the temporary config lives (first task)

The exact path is not yet pinned down and may vary by actions-runner
version. Two-pronged:

- Read the actions-runner source for the version pinned in our image
  (container-job docker login: which `DOCKER_CONFIG`/config directory it
  uses for `credentials:`).
- Empirically: a throwaway probe job with `container:` + `credentials:`
  that lists `_work/_temp` (and the runner process env) while the pull
  happens, on bbb-invoices. Candidate area: under `_work/_temp`, distinct
  from the already-watched `_github_home` path.

Record the finding here before implementing. The watcher addition must be
**fail-safe**: if the path is absent or its layout changes (runner
upgrade), behavior degrades to today's (direct pull), never to an error.

### 2. Relay extension

- Add the discovered config path(s) to the watcher's set (currently polling,
  1 s, parse on size/mtime change; `POST /_gha/creds` on new/changed logins,
  `DELETE` on removal).
- The temporary config may be created just for the pull and removed
  afterwards: handle create→relay and delete→`DELETE` symmetrically, so no
  stale credentials linger in the cache.
- Scope stays per runner: a single-job sandbox means the temp config belongs
  to this runner's own job; nothing is shared across runners.

### 3. The login→pull race (must be addressed, not assumed away)

The runner logs in and pulls **immediately**. The watcher polls at 1 s, so
the first private manifest request can reach the cache *before* the relayed
credentials do → refusal → direct fallback for the whole image, and the
feature silently does nothing.

Options, in order of preference:
- **(a) Make delivery fast enough:** poll the temp path at a much shorter
  interval (or event-driven) during the job-start window; measure whether
  the pull then reliably goes through the cache.
- **(b) Cache-side grace:** when a *known* runner requests a private
  manifest for which the cache has no credentials yet, wait briefly
  (bounded, e.g. ≤ 3 s) for credentials to arrive before refusing. Refusal
  behavior for genuinely unauthenticated runners is unchanged.

Choose from probe measurements; it is acceptable to need both. "The probe
job shows cache hits" must hold deterministically, not by timing luck.

### 4. Security

- Verification semantics are untouched: no credentials → refuse, exactly as
  today. This ticket only adds one more *delivery* path.
- Never cache-and-serve private content without upstream acceptance.
- Relayed credentials are held only in the cache's per-runner state and are
  dropped when the runner is removed (existing lifecycle).

## Acceptance criteria

- [ ] Temporary-config location documented in this RFC (source + empirical
      probe), with the runner version it applies to.
- [ ] Watcher relays the `credentials:` login and its removal; fail-safe on
      absent/changed layout; unit tests for create/change/delete.
- [ ] The race is measured and the chosen mitigation implemented.
- [ ] Probe (`tools-gha-scaleset-logins.yaml`, `credentials-field` job) on
      bbb-invoices: **zero cache refusals for that job**, manifest/blob hits
      > 0 for its private image, and a second run served from cache
      (repeat-pull check after `rmi` equivalent for job images).
- [ ] New probe case: `services:` with a private image + `credentials:`,
      same expectations.
- [ ] All previously covered login paths still pass the probe (no
      regression in the other cases).
- [ ] README login table updated (limitation removed, race behavior noted),
      GHA-021 cross-referenced; `make gate` green; VERSION bumped (minor).

## Validation

- Unit tests for the new watch path and relay lifecycle.
- Live probe on bbb-invoices (allowed), comparing cache counters before and
  after, with results recorded under
  `docs/spikes/docker-logins-2026-11/`.
- Upgrade note for the other hosts (unus-ztna-runner-linux-1 still pending
  its runner-image bump): only after this lands does `credentials:` caching
  exist anywhere.

## Completion
- Commit/PR:
- Date:
- Notes:
