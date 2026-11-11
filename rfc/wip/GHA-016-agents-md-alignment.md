---
id: GHA-016
title: Align gha-scaleset with AGENTS.md / DEVELOPMENT.md (size caps, coverage floor, CI gates, layout, docs)
state: WIP
owner: "dit-darius"
priority: high
depends: []
created: 2026-11-11
found-in: supervisor request - make gha-scaleset follow the repo's AGENTS.md (headless)
---

# GHA-016 — gha-scaleset vs AGENTS.md / DEVELOPMENT.md

## Context

AGENTS.md + DEVELOPMENT.md define merge-blocking rules (DEVELOPMENT §0, §7):
SOLID/Open-Closed via registries, ports-and-adapters, hard size caps (§2.6),
a coverage floor of 80% as a CI gate (§3.2, core >= 90%), fakes in a
dedicated test-util package, docs and examples in lockstep, per-project
invariants (AGENTS §4) and commands (AGENTS §5).

Audit of gha-scaleset 0.11.3 (`go run ./cmd/sizecaps cmd internal`,
`go test -coverprofile`):

| Rule | State before |
|---|---|
| Coverage floor 80% (CI gate) | total 69.6%; below: cmd/gha-scaleset 32%, driver/github 16%, runtime 17%, diskimg 35%, privdrop 50%. No coverage gate in CI. |
| Size caps §2.6 | 92 findings: 46 complexity > 12, 23 functions > 60 lines (worst: main 207, buildOptions 361, runRegistryCache 145), 4 files > 600 lines (scaler.go 980), 7 structs > 15 fields, 7 functions > 5 params, 4 nesting > 4, 1 interface > 6 methods. No cap check in CI. |
| Fakes in a test-util package | `runtime.Fake` lives in `internal/runtime` (production package); scaler test fakes in `_test.go` files. |
| Open/Closed | CI drivers already a registry (`ci.Register`); runtime is one adapter behind `runtime.Runtime`; config option table is data-driven. OK in principle. |
| CI gates | gofmt, vet (linux+darwin), race tests, schema up to date, cross build, shellcheck. Missing: coverage gate, size caps. |
| Docs | README is current (checked in 0.11.2); no per-project invariants/commands section as AGENTS §4/§5 ask. |

## Goal

Every rule above holds for gha-scaleset and is enforced in CI, so it can't
regress.

## Scope

1. **Size-cap checker** `cmd/sizecaps` (stdlib go/ast, no new dependency):
   function lines, params, complexity, nesting, struct fields, interface
   methods, file lines; exceptions file with mandatory reason; stale
   exceptions fail. Run in CI (`make sizecaps`).
2. **Fix the findings** by splitting (extract functions, sub-structs,
   option structs, file splits). Exceptions only where splitting harms
   clarity and the reason says why (e.g. the declarative option table).
3. **Coverage gate** `make cover` (total >= 80%, per-package floors in a
   file; packages that are thin wiring or need a real host are listed with
   a reason). Raise the low packages with tests behind fakes.
4. **Test-util package** `internal/testutil` for shared fakes (runtime
   fake moves there; `internal/runtime` keeps no test code).
5. **Docs**: gha-scaleset section with domain invariants (AGENTS §4) and the
   gate commands (AGENTS §5), in `tools/gha-scaleset/DEVELOPMENT.md`
   (component-level, generic files stay generic). README links it.
6. `CLAUDE.md` symlink at the repo root (AGENTS.md says it exists; it
   doesn't).

## Design notes

- Behaviour must not change: every refactor commit passes the full suite,
  and the size-cap/coverage numbers are re-measured per step.
- Golden/integration tests: out of scope here (separate tickets if wanted);
  noted in QUESTIONS.md.

## Acceptance criteria

- [ ] `make sizecaps` passes with an exceptions file where every entry has a reason; in CI.
- [ ] `make cover` passes (total >= 80%, per-package floors); in CI.
- [ ] Shared fakes in `internal/testutil`.
- [ ] `tools/gha-scaleset/DEVELOPMENT.md` with invariants + commands; README link.
- [ ] `CLAUDE.md` symlink.
- [ ] Full gate green; CI green on the push; prod unaffected (no behaviour change).

## Completion
- Commit/PR:
- Date:
- Notes:
