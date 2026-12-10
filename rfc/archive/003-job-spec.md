---
id: "003"
title: "runbox job spec v1: GitHub Actions workflow syntax as the base, with typed runbox extensions"
state: DONE
owner: claude
depends: []
---

# RFC 003 — runbox job spec v1

## Status
DONE 2026-12-10 at commit `6a5709e` (branch `claude/job-spec`); gate green.
Proposed 2026-12-10 (owner: "1 and 2, yes … Which ci spec should we base our yamls on?").
Roadmap step 3. Spec, parser, validation and schema only; running jobs is RFC 004, the server
is RFC 005. Decision asked in QUESTIONS Q21 (base syntax); the default below is used meanwhile.

## Problem
runbox can only run jobs that GitHub hands it. We need jobs we can submit ourselves: to test
runbox offline (the "mock release"), to run work that isn't tied to a forge, and as the second
CI system that keeps the generic CI layer (RFC 002) honest. The spec must feel familiar (least
friction for developers), be extensible without editing a central switch (SOLID; new step
kinds, triggers, expression functions are additive), and fix the known pain points of the
system it's based on.

## Options considered

| Base | For | Against |
|---|---|---|
| **GitHub Actions workflows** | The most used CI syntax; our users already write it; huge `uses:` action ecosystem; prior art for running it self-hosted (Forgejo/Gitea Actions, nektos/act) | `${{ }}` expressions are untyped strings; weak reuse; pain points below |
| GitLab CI | Popular, simple `script:` lists, stages | `extends`/anchors/`include` sprawl; `rules:` hard to read; no action ecosystem; our users don't use it |
| Woodpecker/Drone | Minimal, container-per-step | Small user base; little reuse |
| Tekton / Argo Workflows | Typed, Kubernetes-native, very extensible | Verbose; Kubernetes CRD shape; high friction for app developers |
| Dagger / code (Go/TS) | Typed, testable, local | Not YAML; a programming model to learn |

**Default (Q21): GitHub Actions syntax as the base.** A valid GitHub workflow is a valid runbox
workflow for the supported subset (same keys, same meaning); runbox additions live in their own
typed fields, never by changing the meaning of a GitHub key. A developer can move a workflow
between GitHub and runbox, and `.github/workflows/*.yml` can be run locally unchanged.

## GitHub Actions pain points this spec addresses

| Pain point | runbox answer |
|---|---|
| Can't run a workflow locally | `runbox run` (RFC 004) runs the same file in the same sandbox as production |
| No resource requests per job (runner labels only) | `resources: {cpus, memoryMB, diskMB}` admitted by the hub (existing admission) |
| No isolation choice | `sandbox: {preset: hardened\|ci-build\|untrusted, backend: …}` → hub properties/presets |
| Caching is an action and a remote service, slow and evicted | `caches:` / `volumes:` first-class, backed by runbox cloned volumes and the registry cache |
| Expressions are untyped strings, typos fail at run time | expressions parsed and type-checked at submit; unknown contexts/functions are errors with a position |
| No step retries / per-step timeouts beyond minutes | `retry: {attempts, backoff, on: [exit codes]}` on steps and jobs |
| Matrix can't be computed cleanly; `fromJSON` hacks | `strategy.matrix.from: ${{ needs.x.outputs.list }}` typed as a list |
| Inputs/outputs are strings | typed `inputs`/`outputs` (`string, number, bool, list, map`), validated |
| Secrets are all-or-nothing per repo; leak in logs by mistake | named secret scopes, only declared secrets reach a job (`secrets: [name]`), masking always on |
| Reuse: composite vs reusable workflows, both limited | `uses: ./path` or `uses: registry/name@version` for workflows and steps, one mechanism, version-pinned |
| Concurrency groups are coarse | `concurrency` kept, plus `queue: {priority, maxWaiting}` |
| Vendor lock | open spec, JSON Schema published, versioned `apiVersion` |

## Design

1. **Document.** Plain GitHub workflow files are accepted as they are (no header). A runbox-
   native file may start with `apiVersion: runbox/v1` and `kind: Workflow`; that only enables
   the extensions' strict mode. Top level as GitHub: `name, on, env, defaults, concurrency,
   permissions (ignored, warned), jobs`.
2. **Jobs.** GitHub keys: `runs-on` (maps to a runbox pool/profile; see RFC 005), `needs`, `if`,
   `env`, `container`, `services`, `strategy` (matrix, fail-fast, max-parallel), `timeout-minutes`,
   `continue-on-error`, `outputs`, `steps`, `concurrency`. runbox keys: `resources`, `sandbox`,
   `volumes`, `caches`, `retry`, `secrets`, `queue`.
3. **Steps.** `run` (with `shell`, `working-directory`), `uses`, `with`, `env`, `if`, `id`,
   `timeout-minutes`, `continue-on-error`, plus `retry`. A step's kind is decided by a
   **`StepKind` registry**: `run`, `docker://image`, local/registry workflow or composite
   `uses:`, and later GitHub JavaScript/composite actions (`actions/checkout@v4`). Adding a kind
   = a new type + `Register`, no switch (AGENTS.md §4 rule 1).
4. **Expressions.** `${{ }}` with GitHub's grammar and functions (`contains`, `startsWith`,
   `format`, `join`, `toJSON`, `fromJSON`, `hashFiles`, `success()`, `failure()`, `always()`,
   `cancelled()`), contexts `github` (alias of `runbox` for compatibility), `runbox`, `env`,
   `vars`, `secrets`, `inputs`, `needs`, `matrix`, `steps`, `job`, `runner`. Parsed to an AST
   at submit; contexts and functions come from registries (extensible); static type check.
5. **Triggers (`on`).** Registry of `Trigger` types: `workflow_dispatch` (manual: API/CLI, with
   typed inputs), `schedule` (cron), `push`/`pull_request` (from a forge webhook; RFC 005), and
   `workflow_call`. Unknown GitHub events are accepted and never fire (warned).
6. **Package** `spec` in the core module (no CI-system imports): `Parse([]byte) (*Workflow,
   []Diagnostic)`, `Validate`, `Schema()` (JSON Schema, golden in testdata), positions on every
   diagnostic (file:line:col). Parser: `gopkg.in/yaml.v3` node API to keep positions (already used by
   `adapters/gha`; new for the core module, justified by DEVELOPMENT.md §2.7); no third-party workflow parser (nektos/act's model was considered: MIT, but pulls
   its runtime; QUESTIONS Q21 alternative).

## Acceptance criteria
- [x] `spec.Parse` accepts a corpus of real GitHub workflows (this repo's `.github/workflows`,
      lib-devops' and actions/starter-workflows samples, checked into `spec/testdata/gha/`) with no
      errors for supported keys and a warning per unsupported one.
- [x] Every runbox extension has a schema entry, a parse test, a validation-error test.
- [x] Expressions: grammar and function tests from GitHub's documented examples; type errors
      reported with position.
- [x] `StepKind`, `Trigger`, expression function and context registries; a test registers a new
      kind without editing existing files.
- [x] `runbox spec validate <file>` and `runbox spec schema` (CLI); JSON Schema golden.
- [x] Gate green; caps; ≥ 90 % coverage.

## Open questions
- Q21: base syntax (default GitHub Actions) and how far `uses:` GitHub actions go in v1
  (default: `run`, `docker://`, local/registry runbox workflows and composite actions; JavaScript
  actions in a later ticket, since they need Node and the runner's file-command protocol).

## Progress
- 2026-12-10 branch `claude/job-spec` (from `claude/ci-split` @ `8763c51`; RFC 001/002 on hold).
- `spec/expr` (core module, stdlib only): lexer, parser (GitHub precedence, depth-bounded),
  AST with byte positions, GitHub value rules (truthiness, coercion, case-insensitive `==`/keys,
  object filters `x.*`), evaluator (`&&`/`||` return operands), function registry with GitHub's
  functions, context registry, static checker (`Scope`: allowed contexts, narrowed types,
  status functions only in `if`), `${{ }}` templates with offsets. 100 % coverage.
- `spec` (core module, `gopkg.in/yaml.v3`): `Parse(file, src)` → `*Workflow` + `Diagnostics`
  (file:line:col, warning/error; strict mode with `apiVersion: runbox/v1` + `kind: Workflow`
  turns warnings about ignored GitHub keys into errors). Anchors, aliases and merge keys work.
  Key tables per level; ignored GitHub keys (`permissions`, job `environment`) are table entries.
  Expressions are type-checked after the parse in a per-key scope (GitHub's context
  availability), with `needs`, `matrix` and `steps` narrowed per job. `StepKind` (run, docker,
  local, action) and `TriggerKind` (workflow_dispatch, workflow_call, schedule with a cron
  check, push / pull_request / pull_request_target) registries; a test adds a trigger and a
  step kind by registration only. Extensions: resources, sandbox (preset checked against
  `sandbox.Preset`), volumes, caches, retry (job and step), secrets allow-list, queue; each has a
  parse test and an error test. 99.4 % coverage.
- Corpus `spec/testdata/gha/`: lib-devops (24 files @ `31d12c4`) and 28 actions/starter-workflows
  (placeholders filled as GitHub does; READMEs say how). No errors; warnings pinned in
  `warnings.golden` (`go test ./spec -run Corpus -update`).
- `spec.Schema()`: JSON Schema draft 2020-12, golden `spec/testdata/workflow.schema.json`.
  Triggers add their own entry by implementing `SchemaTrigger` (optional); presets come from
  `sandbox.PresetNames`. Tests: the whole corpus and the extension examples validate; a bad
  value for each extension is rejected (small in-test validator, no new dependency).
- CLI: package `cli` (command tree; commands are types added to a `Group`, no name switch) and
  `cmd/runbox`. `runbox spec validate [-json] [-werror] <file>...|-` (exit 0 / 1 on errors /
  2 on usage) and `runbox spec schema`.
- Corpus also has `runbox-main/`: `origin/main`'s `.github/workflows` (10 files; this branch
  has none of its own yet). No errors; warnings pinned.
- Acceptance mapping: corpus → `TestCorpus`, `TestSchemaAcceptsCorpus`; extensions →
  `TestExtensionsParse`, `TestExtensionErrors`, `TestSchemaRejectsBadExtensions`; expressions →
  `spec/expr` `TestEvalGitHubExamples` (docs examples) and `TestExpressionsInWorkflow`
  (positions); registries → `TestRegisterNewKinds`, `expr` `TestFuncRegistry`; CLI →
  `cli` `TestValidate*`, `TestSchemaCommand`; schema golden → `TestSchemaGolden`.
- Follow-ups: RFC 006 (run GitHub JavaScript and composite actions), RFC 007 (more triggers and
  `environment`).
