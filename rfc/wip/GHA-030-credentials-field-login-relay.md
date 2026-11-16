---
id: GHA-030
title: Relay container:/services: credentials: logins to the registry cache so private job images are cached
state: WIP
owner: "dit-darius"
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

**Found (2026-11-16, actions/runner v2.338.1 source, the version pinned in
`image/Dockerfile`):** `src/Runner.Worker/ContainerOperationProvider.cs`,
`StartContainerAsync` → `ContainerRegistryLogin`:

```csharp
var configLocation = Path.Combine(HostContext.GetDirectory(WellKnownDirectory.Temp), $".docker_{Guid.NewGuid()}");
// docker --config <dir> login (3 retries) → docker --config <dir> pull (3 retries)
// → ContainerRegistryLogout: Directory.Delete(configLocation, recursive: true)
```

So the temporary config is **`_work/_temp/.docker_<GUID>/config.json`**, one
per `container:`/`services:` image, alive from login until just after the
pull (deleted before `docker create`). `WellKnownDirectory.Temp` is the
runner's `_work/_temp`. Implemented as a glob watch on that pattern; a layout
change (no such dirs) relays nothing, i.e. today's direct-pull behavior.

### 2. Relay extension (implemented)

- `watchTemp` (`cmd/docker-credential-gha/watch.go`): every `watchInterval`
  (200 ms) globs `_work/_temp/.docker_*/config.json`, relays new/changed
  logins per path (`readLogins` + `relayChanges`, the same as the fixed
  paths), and relays removals when a directory disappears (the runner
  deletes it after the pull). Started from `watchAll`, so the entrypoint is
  unchanged. No such dirs = no relaying (fail-safe).

### 3. The login→pull race (implemented: cache-side grace)

The runner logs in and pulls **immediately**, so even the 200 ms relay can
lose. Both mitigations from the options were used:

- **Delivery:** the glob watch relays within ~200 ms (option a).
- **Cache-side grace (option b):** in `resolve` (`internal/regcache/
  regcache.go`), when upstream denies a manifest while the request was
  anonymous (401/403), `Runners.waitCreds` waits up to `CredsGrace`
  (default 3 s; `Options`, negative disables) for credentials for that
  registry to arrive, then retries the HEAD with them. Only anonymous
  private pulls ever wait — public pulls and refusals of unknown runners
  are untouched. The `upstreamReq` is passed by pointer so the manifest
  body fetch uses the credentials that succeeded, and blob grants work as
  before. A genuinely unauthenticated private pull is refused after the
  grace, with the same status and counters as before.

### 4. Security

- Verification semantics are untouched: no credentials → refuse, exactly as
  today. This ticket only adds one more *delivery* path.
- Never cache-and-serve private content without upstream acceptance.
- Relayed credentials are held only in the cache's per-runner state and are
  dropped when the runner is removed (existing lifecycle).

## Acceptance criteria

- [x] Temporary-config location documented in this RFC (source + empirical
      probe), with the runner version it applies to.
- [x] Watcher relays the `credentials:` login and its removal; fail-safe on
      absent/changed layout; unit tests for create/change/delete.
      (`TestWatchTempCredentialsField`)
- [x] The race is measured and the chosen mitigation implemented.
      (glob watch ~200 ms + `CredsGrace` 3 s cache-side;
      `TestPrivateManifestWaitsForRelayedCreds`, `TestPrivateManifestGraceExpires`)
- [ ] Probe (`tools-gha-scaleset-logins.yaml`, `credentials-field` job) on
      bbb-invoices: **zero cache refusals for that job**, manifest/blob hits
      > 0 for its private image, and a second run served from cache
      (repeat-pull check after `rmi` equivalent for job images).
- [x] New probe case: `services:` with a private image + `credentials:`,
      same expectations. (added to the workflow; live result pending)
- [ ] All previously covered login paths still pass the probe (no
      regression in the other cases).
- [x] README login table updated (limitation removed, race behavior noted),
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
