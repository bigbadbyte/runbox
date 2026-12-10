# rfc/ — design tickets

Every unit of design or delivery work on runbox is a Markdown ticket here. The **directory a
ticket lives in is its state**; the `state:` front-matter field must match it.

| Directory | `state:` | Meaning |
|---|---|---|
| `backlog/` | `TODO` | Proposed or partially implemented; not actively owned. |
| `wip/` | `WIP` | Actively being worked on. At most **one per owner**. |
| `on_hold/` | `ON_HOLD` | Parked on purpose; the ticket says why. |
| `archive/` | `DONE` | Acceptance criteria met; commit(s) and date recorded at the bottom. |

Process and engineering rules: [AGENTS.md](../AGENTS.md) and [DEVELOPMENT.md](../DEVELOPMENT.md)
(unchanged copies of the shared manuals, as on `main`). In short: change state by editing
`state:` **and** `git mv`-ing the file; respect `depends:`; TDD; gate (`scripts/gate.sh`) green
before a ticket is done; docs move with code; follow-ups become new `backlog/` tickets.

Related repositories:
- **ai-os** (wisp): RFC 057 built the library, RFC 061 moved it here; wisp's own switch to the
  released module stays there.
- **lib-devops** `tools/gha-scaleset`: the reference the GHA adapter ports (see each ticket for
  the exact commit).

## IDs and naming

`<id>-<kebab-title>.md`, three digits, sequential (next free id:
`ls rfc/*/ | grep -oE '^[0-9]+' | sort -n | tail -1`, plus one). Amendments are new tickets titled
`RFC amendment: <id> — <change>`.

## Ticket template

```markdown
---
id: "NNN"
title: "..."
state: TODO
owner: unassigned
depends: []
---

# RFC NNN — Title

## Status
## Problem
## Goal / scope
## Design
## Acceptance criteria
- [ ] Testable statements, each mapped to at least one test.
## Open questions
```
