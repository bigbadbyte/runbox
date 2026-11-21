---
id: GHA-036
title: Faster gha-scaleset release CI (runner image build ~15 min, setup-go ~7 min)
state: TODO
owner: ""
priority: medium
depends: []
created: 2026-11-21
found-in: owner, release 0.21.1 (2026-11-21): "build + push runner image took ~15 minutes, setup-go another 7"
---

# GHA-036 — Faster release CI

## Context

The release of 0.21.1 (`.github/workflows/tools-gha-scaleset-release.yaml`,
one job on a gha-scaleset runner on bbb-invoices) took about 40 minutes.
The owner saw "build + push runner image" at ~15 min and `setup-go` at
~7 min. Both run inside an ephemeral runner, so nothing is cached between
runs. Not investigated yet; likely causes to check:

- **Runner image, multi-arch:** `docker/build-push-action` builds
  linux/amd64 and linux/arm64. The arm64 half runs under QEMU emulation
  (`apt-get install` of build-essential, python3, ... emulated, plus the Go
  build of docker-credential-gha cross-compiled, which is fine). No build
  cache: every release re-downloads the actions-runner base image and
  re-runs apt for both architectures.
- **setup-go:** the toolchain is downloaded per run (no tool cache in an
  ephemeral runner), then `actions/setup-go`'s module cache restore/save
  through the GitHub cache service; `go test -race` and `make dist-all`
  build three platforms.
- The same job also runs the full test suite, sizecaps and coverage; the PR
  workflow already ran them on the same commit.

## Goal

A release in well under 15 minutes, without weakening what is checked.

## Ideas to measure (one at a time)

- Docker layer cache: `cache-from/cache-to type=registry` (a `:buildcache`
  tag on GHCR) or `type=gha`; or a persistent BuildKit on the host.
- arm64 natively (an arm64 runner) or in a separate parallel job, instead
  of QEMU in the same build.
- Split the Dockerfile so the slow apt layer rarely changes and stays cached.
- Go: a pre-installed toolchain in the runner image (`/opt/go`, the runner
  image is ours) or the shared volume as GOMODCACHE/GOCACHE; skip setup-go's
  cache save on the self-hosted runner.
- Don't repeat the PR workflow's tests in the release when the commit already
  passed them (or run them in parallel with the image build).
- Measure first: timings per step from a few release runs.

## Acceptance criteria

- [ ] Per-step timings of the current release recorded (baseline).
- [ ] Changes applied with before/after timings; no check dropped silently.
- [ ] Release total and the two slow steps documented.

## Completion
- Commit/PR:
- Date:
- Notes:
