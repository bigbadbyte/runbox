---
id: GHA-021
title: "RFC amendment (GHA-006): runner Docker config without a credential helper; job logins relayed to the registry cache by a watcher"
state: WIP
owner: "dit-darius"
priority: high
depends: [GHA-006]
created: 2026-11-11
found-in: unus-ztna-runner-linux-1 (gha-scaleset 0.12.0), arx-nodes-monorepo "Payment SQL, fork and Nexo contracts" - `docker: error getting credentials - err: exec: "docker-credential-gha": executable file not found in $PATH` pulling mysql:8.4
---

# GHA-021 — Plain Docker config, login relay by watching

## Context (reproduction)

- With the registry cache on, `gha-registries render` wrote
  `"credsStore": "gha"` into the runner's `~/.docker/config.json`; the
  `docker-credential-gha` helper stored logins and relayed them to the cache.
- Any container that mounts the runner's Docker config gets that setting but
  not the helper binary. arx-nodes-monorepo's Makefile runs fixtures with
  `-v "${DOCKER_CONFIG:-$HOME/.docker}:/root/.docker:ro"`; the docker CLI in
  the fixture image then fails every pull, also of public images
  (`mysql:8.4`), before contacting any registry. Same for `docker:cli`-style
  images, compose files mounting `~/.docker`, tools reading the config with
  their own credential code (skopeo, crane, buildah without the helper).
- A Docker config naming a helper is not portable; the standard UX is the
  plain `auths` form every tool understands.

## Goal

The runner's Docker config is plain (no `credsStore`/`credHelpers` set by
us). `docker login` in a job works everywhere a normal Docker setup works,
and the registry cache still learns the job's credentials so it can serve
cached private images to that runner (GHA-006 invariant unchanged: cached
content only after upstream accepted the runner's own credentials).

## Design

- `gha-registries render` no longer sets `credsStore`; it removes a
  `credsStore: "gha"` left by an older image.
- `docker-credential-gha watch` (started by the entrypoint as the runner
  user, runs until the container ends) watches the plain Docker configs a
  job's login can write and relays changes to the registry cache
  (`POST /_gha/creds` on new/changed logins, `DELETE` on removed ones):
  - the runner's `~/.docker/config.json` (or `$DOCKER_CONFIG`), steps on the
    runner;
  - `_work/_temp/_github_home/.docker/config.json`, i.e. a `container:`
    job's `/github/home` (the runner sets `HOME` there).
  Polling (1 s, only parsed when size/mtime change), no inotify dependency.
- The credential helper protocol (`store|get|erase|list`) stays for configs
  written by older images.
- Not covered (documented): a job's own `DOCKER_CONFIG` elsewhere, logins
  stored in a credential helper the job configured itself, the runner's
  temporary config for `container:`/`services:` `credentials:` (that
  login isn't relayed: those private pulls go direct), a real dind daemon in
  the job (never uses the cache).

## Acceptance criteria

- [ ] Image never writes credsStore; leftover `gha` credsStore removed (test).
- [ ] Watcher relays login, re-login, logout, file removal; runner and
      container-job configs (tests).
- [ ] Live on bbb-invoices: (1) host login -> private image served through
      the cache; (2) container mounting the runner's config pulls public and
      private images (the reported failure); (3) `container:` job login
      relayed; (4) `credentials:` and dind behaviour recorded.
- [ ] README (registry cache: logins, what is and isn't relayed), Upgrading;
      VERSION 0.15.1; released (runner image + binaries).

## Completion
- Commit/PR:
- Date:
- Notes:
