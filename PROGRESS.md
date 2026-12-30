FIRST: read /home/claude/workspace/runbox/AGENTS.md in full and comply with it before anything else.

# PROGRESS — runbox rolling handoff

Current state only. Tickets: [rfc/](rfc/README.md). Questions: [QUESTIONS.md](QUESTIONS.md).
Runbox work (RFCs, questions, handoff) lives in this repository since 2026-12-02 (supervisor);
ai-os keeps only wisp's side (its RFC 061 points here).

## Working rules

- Mode: **headless** (owner 2026-12-10: "Go headless"; RFC 002, then 003-005; Q21-Q23 answered).
- Branches: current work on `job-spec` → `origin claude/job-spec` (RFC 003–005); earlier
  `import` → `claude/import`, `ci-split` → `claude/ci-split`. Never push `main`; no force-push.
- Push: `git bundle create /tmp/opencode/rb.bundle <branch>` → `chmod 644` →
  `sudo -n -u bbb git -C /home/bbb/workspace/runbox fetch /tmp/opencode/rb.bundle +<branch>:<branch>`
  (workdir `/tmp`) → `sudo -n -u bbb env GIT_SSH_COMMAND='ssh -i /home/bbb/.ssh/id_rsa -o BatchMode=yes'
  git -C /home/bbb/workspace/runbox push origin <branch>:refs/heads/claude/<branch>`.
- Commit identity `claude (wisp agent) <claude@localhost>`; stage explicit paths only.
- Gate: `scripts/gate.sh` (all three modules; several minutes, run in background). Root tests:
  `scripts/test-root.sh` (throwaway containers only). Caps: function ≤ 60 lines, file ≤ 600,
  line ≤ 160, ≤ 5 params, cyclomatic ≤ 12, nesting ≤ 4, interfaces ≤ 6 methods, coverage ≥ 90 %
  per package.
- Hands off: lib-devops (read only), gha-scaleset in place, ai-os AGENTS.md / DEVELOPMENT.md.
  Never read `secrets/`, `config.yaml*`, `/etc/gha-scaleset/*.yaml`.
- Reference for the GHA adapter: **lib-devops `main` @ `31d12c4f19`** (gha-scaleset 0.23.0 + 2
  docs commits). Extracted copy: `/tmp/opencode/gha-new/tools/gha-scaleset` (identical to
  `git archive 31d12c4`).

## Now

- **wisp depends on this branch (2026-12-30, ai-os `155e56b`, its RFC 061).** wisp's `go.mod`
  requires `github.com/bigbadbyte/runbox` + `/engine/docker` at a pseudo-version of
  `claude/job-spec` @ `c03cb52`. Keep that commit reachable (no force-push, as always); a
  breaking API change in the core, `hub`, `host`, `oci/runc`, `sandboxtest`, `uidslots`, `safefs`,
  `seccomp` or `backends/*` needs a wisp bump. When the module gets a Go tag (RFC 001), wisp moves
  to it.

- **`origin/main` is a different lineage (found 2026-12-10).** It is gha-scaleset's own history
  (lib-devops `tools/gha-scaleset`, filter-repo'd), renamed to runbox and released as **runbox
  `v1.0.0`** (`fcd6468`, 2026-12-02; tickets RBX-001 rename, RBX-002). It runs on bbb-invoices.
  It has no common commit with `claude/import`/`claude/ci-split`; its PROGRESS calls
  `claude/import` "the other session's hub/engine rewrite (GHA-023)" and leaves the choice of
  `main`/default branch to the owner. Main already did the renames (metrics `runbox_*`, labels
  `io.github.bigbadbyte.runbox.*`, runner names `rbx-…`) and has its own `rfc/` (RBX/GHA ids),
  PROJECT.md, LICENSE, CONTRIBUTING.md, SECURITY.md.
- **Owner, 2026-12-10 (Q20):** this line *is* runbox (a big refactor); stay on our branches for
  now; mock the release with a local deployment that can't clash with the host's live runbox.
- **Superseded by v1.0.0:** RFC 001's release plan (Q18 tags) — the GitHub
  runners already run runbox 1.0.0, not the adapter. RFC 002's goldens pin the pre-1.0
  `gha_scaleset_*` names and lib-devops `31d12c4`, not `v1.0.0`.
- **RFC 002 (WIP, `ci-split`):** golden tests in (verified against lib-devops `31d12c4`;
  regenerate with `UPDATE_GOLDEN=1` only for an intended change); package moves paused until Q20.
  `import` `de4f52c` fixed two parity bugs the goldens found (core help texts, `dns` /
  `registry_cache` segments).
- **RFC 002 host isolation done (2026-12-10):** `adapters/gha/instance` plus `-instance <name>` /
  `GHA_SCALESET_INSTANCE`. The default names are unchanged and the goldens untouched. See the RFC
  002 progress notes and the README table.
- **Owner, 2026-12-10:** do (1) RFC 002 incl. host-isolation names (needed for a local install
  beside the live runbox) and (2) the job spec + invocator: drafted as RFC 003 (spec, GitHub
  Actions syntax + extensions, Q21), 004 (`runbox run` + in-box agent), 005 (server: API,
  registry, scheduler, logs, vars/secrets; Q22–Q23, all answered). Next: RFC 002 profile
  type; then RFC 003.
- AGENTS.md / DEVELOPMENT.md copied here unchanged (Q19 answered by doing it: main has them).
- RFC 002 done on `ci-split`: metrics namespace and env prefix as parameters, `profile` +
  `applyProfile`, driver picked through the `ci` registry, `ci_test` end-to-end test, module
  `adapters/ci` with `ci`, `profile`, all leaves, `hostnet`, `hostsvc` (details: RFC 002
  progress notes).
- Next (RFC 002, in gated commits):
  - Design 2 done: GitHub keys owned by the driver (`ci.Configurable`), goldens unchanged;
  - `config` moved to `adapters/ci/config` (GitHub-shipped checks in `adapters/gha/configtest`);
  - `jobvol`/`rundisk`/`clonemgr`/`scaler` moved;
  - `metrics`/`netsetup`/`privdrop`/`privhelper` moved;
  - `app` moved: `adapters/gha` = cmd + `driver/github` + `configtest` + shipped files;
  - RFC 002 code complete (all acceptance ticked); 001 and 002 parked in `rfc/on_hold/`
    (002 depends on 001, Q20).
- **RFC 003 DONE** (`rfc/archive/`, commit `6a5709e`, branch `job-spec` → `claude/job-spec`):
  `spec`, `spec/expr`, JSON Schema, `runbox spec validate|schema` (`cli`, `cmd/runbox`).
  Follow-ups in backlog: RFC 006 (run GitHub actions), RFC 007 (more triggers, environments).
- **RFC 004 DONE** (`rfc/archive/`, `2027d0e`): `run/*`, `cmd/runbox-agent`, `runbox run`,
  `scripts/ci.yml`; live `TestLiveHubRun` on sysbox. Follow-up RFC 008 (backlog; Q26).
- **RFC 005 DONE** (`rfc/archive/`, `cb696dd`): control plane (`control/*`, `runbox server|
  submit|runs|logs|cancel|worker|vars|secrets`), CI driver `runbox`, live
  `scripts/test-runbox-live.sh`.
- **RFC 009 DONE** ([archive](rfc/archive/009-control-plane-follow-ups.md), `cf62d10`):
  timeouts, re-runs, retries, registry, triggers, admission, ports (logs, notifier, artifacts,
  secret scopes, OIDC), management (`runbox admin`). Open defaults Q30–Q37 (non-blocking).
- **RFC 007 DONE** ([archive](rfc/archive/007-more-triggers-and-environments.md), `8cfcfe0`):
  more `on:` events and `workflow_run` chaining (Q38); deployment environments (rules file,
  `environment:` value scope, waiting runs with `runbox approve|reject`, Q39).
  Open: Q24–Q39 (non-blocking).
- **RFC 006 DONE** ([archive](rfc/archive/006-github-actions-steps.md)): GitHub actions
  (composite, node, docker, native checkout, `-native=false`). Defaults Q40. Live check:
  `scripts/test-docker-live.sh runc TestLiveHubActions` (set `SANDBOX_DOCKER_LIVE_GITHUB_TOKEN`
  to also run the real checkout with `-native=false`).
- **RFC 008 DONE** ([archive](rfc/archive/008-services-volumes-caches.md), `cf98e4c`): caches,
  artifacts, `container.env`, services (sibling sandboxes sharing the job box's network; live on
  sysbox). Open defaults Q41, Q43 (non-blocking).
- **Owner, 2026-12-13:** Q42 bind mounts of host paths only (no Docker volumes); Q20 `main`
  stays live runbox 1.0 until this refactor is proven stable, work stays on `claude/job-spec`
  (RFC 001 waits on that); Q24 answered 2026-12-15 (temporary PAT, used for RFC 011 goal 5).
- **RFC 010 DONE** ([archive](rfc/archive/010-hub-volumes-and-container-extras.md), `dc35c9e`):
  hub host volumes (bind mounts), per-job image credentials, `container.options` resource flags.
- **Owner, 2026-12-15:** Q25 "the same config.yaml"; isolation per profile with a precedence
  list and a boot precheck (default sysbox if available); Q32 "enforce"; Q20 "proven stable" =
  bundle + deploy on the server + runbox YAML work flawless, then GitHub jobs.
- **RFC 011 DONE** ([archive](rfc/archive/011-hub-runner-from-config-and-soak.md)): Q20's
  "proven stable" is met. Bundle deployed here: `rbxsoak` (runbox YAML, `soak.sh`) and
  `rbxgh` (GitHub test scale set `rbxsoak`, `gh-soak.sh`), both clean. Still installed and
  running, beside runbox 1.0. Owner to do: revoke the PAT, delete lib-devops branch
  `claude/rbxsoak`; `sudo ./gh-uninstall.sh` / `./uninstall.sh` remove the instances.
  Next: RFC 001/002 (release, switch-over) wait for the owner's call.
- **Owner, 2026-12-16:** "damn easy" — all four goals: release pipeline, one-command install,
  PR checks, upgrade from 1.0 + rollback. Publish from this branch as `0.0.1-<branch>-<…>`
  pre-releases; pipeline lives here until the switch; build on our own runners (`bbb-ci`).
- **RFC 012 WIP** ([wip](rfc/wip/012-ci-cd-and-one-command-install.md)): slices 1–7 in
  (version/build, PR checks, image, release workflow, DNS/cache port, `runbox1` names +
  install/uninstall, `metrics.legacyNames`, `RUNBOX_*` env, `upgrade-from-1.0.sh` + rollback).
  Local tests: `scripts/test-install.sh dry|full`, `scripts/test-upgrade.sh` (sysbox
  container; not on runners). First full pre-release published and verified (bc7152a). Next:
  a fake GitHub for "listening"/`--server` in the full
  tests; Q47 cleanup workflow; README/PROJECT; archive. Defaults Q45–Q48 (non-blocking). The PAT
  can't read repo runners/vars/packages (403): publishing uses the workflow's `GITHUB_TOKEN`.
- **RFC 013 DONE** ([archive](rfc/archive/013-sync-forgets-starting-runners.md), `5511179`): `Sync`
  no longer forgets runners that are starting. **RFC 014** ([backlog](rfc/backlog/014-batch-starts-hold-the-scaler.md)):
  batches start one by one and leave a spare runner.
- Instance `monsbom` on bbb-invoices (GitHub runners for sparrow-in-code/monsbom) runs this branch's
  release `5511179`; its config is recorded in that repository, `.github/runbox/`.
- Known flake: `TestReloadProfiles`/`TestReloadRefusals` under full-gate load (pre-existing);
  rerun the gate.
