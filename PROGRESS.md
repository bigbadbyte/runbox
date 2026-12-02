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

1. **History cleaned (done 2026-12-01, owner's decisions).** All history
   was rewritten with git filter-repo: the GitHub App client/installation/App
   ids became placeholders (`Iv23liEXAMPLEclient1`, `12345678`, `123456`);
   provider and host names (`hoster-a`, `hoster-b`, `ci-host-N`, `node-aN`,
   `ci-rack-N`, `monitoring.example.com`); public IPs became documentation
   ranges (192.0.2.x, 198.51.100.x, 2001:db8::). A 20 MB binary committed by
   mistake (`gha-scaleset`, Nov 11) was dropped. Kept by decision:
   `bbb-invoices` (host name only), people's names / GitHub handles,
   `bigbadbyte` and `unusnullus` org names. Rescan: none of the old values in
   any blob or commit message; gitleaks: only the 2 placeholder PEMs. Backup
   of the pre-rewrite repo: `/tmp/opencode/runbox-pre-furnace-*.bundle`.
   Only `gha-scaleset-v*` tags were kept (the lib-devops chart/devops tags
   pointed at unrelated history).
2. **Rename identifiers: [RBX-001](rfc/wip/RBX-001-rename-identifiers-to-runbox.md),
   code and docs done; live on bbb-invoices since 2026-12-01** (migrated in
   place from 0.21.1 with `deploy/migrate-1.0.0.sh --apply`; undo script in
   `/var/backups/runbox/migrate-1.0.0-20261201-192902/`; host log: misc
   `CHANGES-hosts.md` C1). Open before archiving: a job run on 1.0.0 (the
   release CI below does it).
3. **1.0.0 release.** VERSION 1.0.0. The live test found
   [RBX-002](rfc/archive/RBX-002-image-preflight-off-the-reload-path.md)
   (reload hung on the host runtime's image unpack), fixed and checked live.
   Blocked on GitHub: `bigbadbyte/runbox` does not exist yet and the token
   at hand (fine-grained, lib-devops only) can't create it.

Working rules learned the hard way (2026-12-01): no privileged containers,
host cgroup namespace or systemd-as-init on the owner's laptop (it killed
the X session); never send SIGQUIT to a live daemon to get a stack (it
exits; restarted by systemd).
3. **GHA-023** (split into a CI-neutral hub + CI adapters) is being done by
   the owner in another session on another server; it comes here for review.
   Do not start it here.
4. **CI (done):** jobs run on `vars.RUNS_ON` (a self-hosted label) or
   `ubuntu-latest`; PRs from forks always run on `ubuntu-latest`. Still to do
   on GitHub: set `RUNS_ON`, turn on "Require approval for all outside
   collaborators".
5. Publish: create `github.com/bigbadbyte/runbox`, push (main + the
   `gha-scaleset-v*` tags), enable GHCR for `ghcr.io/bigbadbyte/runbox/gha-runner`.
   lib-devops removal: its REPO-001 (committed there locally, not pushed).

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
