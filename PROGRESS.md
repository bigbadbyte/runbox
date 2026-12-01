> **FIRST: read [AGENTS.md](AGENTS.md) in full and comply with it before
> anything else** (also after a context compaction or summary; AGENTS.md §0).

# PROGRESS.md — rolling work handoff

Updated: 2026-12-01

## Current focus: open-source release and 1.0.0 (GA)

runbox moved out of the `bigbadbyte/lib-devops` monorepo on 2026-12-01
(it was `tools/gha-scaleset`; history kept, see PROJECT.md "History"). Last
release there: **gha-scaleset 0.23.0** (capacity advertising, GHA-041).
Next release from this repository: **1.0.0**, then GA.

Before the repository is made public:

1. **Review the internal identifiers** the history and tree carry (they were
   fine in a private monorepo). Inventory as of the move (tree at HEAD; the
   history has more):
   - GitHub App client id `Iv23liEXAMPLEclient1` and installation id
     `12345678` (31 / 30 files: `examples/`, `docs/spikes`, `docs/bench`):
     not secrets, but a live App's identity. Replace with placeholders in the
     tree; decide whether the history must be rewritten.
   - Host names and environments in docs, RFCs and test data: `bbb-invoices`
     (~200 lines, 32 file names under `docs/`), `ci-host-*`, `hoster-a`, `hoster-b`,
     `nt-broker`, `/home/bbb`; resolver IPs `213.136.95.x` in tests and RFCs.
   - Other orgs' repositories in examples and RFCs: `bigbadbyte/*` (infra,
     invoices-parsing-new, arx-nodes*), `unusnullus/arx-messnenger` (also in
     `internal/scaler/early_test.go`).
   - Person names in RFC front matter and text (`owner:`, authors).
   - Secrets: none found. gitleaks over all 245 commits reports 2 matches,
     both placeholder PEM blocks (`MIIEinline`, `...`).
2. **Rename identifiers** gha-scaleset → runbox (binary, service, metrics
   `gha_scaleset_*`, `/etc/gha-scaleset`, `GHA_SCALESET_*`, image
   `gha-runner`), with the old names still accepted for one release so
   existing installs, dashboards and alerts keep working. Write it as an
   `RBX-` ticket first. Not started.
3. **GHA-023** (split into a CI-neutral hub + CI adapters) is being done by
   the owner in another session on another server; it comes here for review.
   Do not start it here.
4. **CI**: the workflows still run on `runs-on: bbb-ci` (the owner's
   self-hosted pool) and the go-env action expects its shared `/cache`. A
   public repository on self-hosted runners runs fork PRs' code on them: decide
   on GitHub-hosted runners for PRs (or "require approval for all outside
   collaborators") before going public.
5. Publish: create `github.com/bigbadbyte/runbox` (or the final org), push,
   enable GHCR for `ghcr.io/bigbadbyte/runbox/gha-runner`.

## Open RFCs (carried over)

- wip: GHA-032 (cloned volumes; live run on a scratch profile open),
  GHA-035, GHA-036 (faster release CI; time a real release), GHA-037,
  GHA-039 (repo volume on the clone pool; draft, never committed before the
  move).
- backlog: GHA-001, 002, 003, 014, 015, 019, 023, 024, 025, 027, 031, 034,
  040 (a cloned volume with no base gives runners a root-owned dir).
- Known, no ticket yet: a job's leftovers in a cloned `work` base reach every
  later runner on that host (the base refreshes from any matching job; narrow
  `refresh.when` per workflow or ref).

## Deployments (not managed from this repository)

The hosts running it are the owner's and Marius's; this file keeps no host
addresses. Last known: bbb-invoices on 0.21.1; the CI-HOSTS hosts on 0.22.0
(shared production tiers since 2026-11-27); 0.23.0 deployed nowhere.
