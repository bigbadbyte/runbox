FIRST: read /home/claude/workspace/ai-os/AGENTS.md in full and comply with it before anything else (runbox uses its process; see rfc/README.md).

# PROGRESS — runbox rolling handoff

Current state only. Tickets: [rfc/](rfc/README.md). Questions: [QUESTIONS.md](QUESTIONS.md).
Runbox work (RFCs, questions, handoff) lives in this repository since 2026-12-02 (supervisor);
ai-os keeps only wisp's side (its RFC 061 points here).

## Working rules

- Mode: **headless** (supervisor 2026-12-02: "Proceed headlessly with 1 and 2").
- Branches: `claude/import` (release line, roadmap step 1) and `claude/ci-split` (step 2). Never
  push `main`; no force-push. Local branch `import` → `origin claude/import`, `ci-split` →
  `origin claude/ci-split`.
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

- **RFC 001 (step 1, WIP):** `claude/import` @ `b0b3df2` pushed. Ready except supervisor
  decisions in **Q18** (tags, live-check host, switch guard, root-test image). Nothing tagged.
- **RFC 002 (step 2, backlog → starting):** branch `ci-split` from `import` @ `b0b3df2`
  (lib-devops `31d12c4`). First: golden tests of what the GitHub binary exposes (metric descs,
  config keys/env/flags/help, schema). In progress, uncommitted (stashed on `ci-split`): metrics
  `newRegistry(version, o, reg promRegistry)` seam so a test can record every registered
  collector.
- Next: commit this move on `import`, merge into `ci-split`, pop the stash, finish the golden
  tests, then the package moves of RFC 002 in gated steps.
