---
id: BASE-001
title: Never republish an existing chart version
state: TODO
owner: ""
priority: high
depends: []
created: 2026-10-19
found-in: insurance-broker chart work (insurance-broker rfc OPS-011, QUESTIONS.md)
---

# BASE-001 — Never republish an existing chart version

## Context
`oci://ghcr.io/bigbadbyte/charts/base:0.1.3` (OCI digest
`sha256:4a73e88c7aa359ed581caefc573004cac25876e5a45141b92a0aa14eccde340e`) does
**not** contain the code of git tag `base-v0.1.3` (`e53c8fb`). It matches
`helm/base` at `56fcd97`, i.e. it includes four later commits (`$.**.raw`,
hostalias, extended examples, config-traverse) while `Chart.yaml` still says
`0.1.3`. Reproduce:

```bash
helm pull oci://ghcr.io/bigbadbyte/charts/base --version 0.1.3 --untar -d /tmp/b
git archive base-v0.1.3 helm/base | tar -x -C /tmp/t
diff -rq /tmp/b/base /tmp/t/helm/base     # 9 files differ
```

Cause: `.github/workflows/chart-base-release.yaml` releases on
`workflow_dispatch` regardless of whether the version changed ("Manual dispatch
— forcing release"), and OCI tags are overwritable. Consumers pinning `0.1.3`
can silently get different templates.

## Goal
A version, once published, never changes; the git tag and the artifact always
match.

## Scope
In: the release workflow; releasing the current content as a new version.
Out: changing chart behaviour.

## Design notes
- Before pushing, check the registry (`helm show chart oci://…/base --version X`)
  and fail if the version exists — also for manual dispatch.
- Release the current `helm/base` content as **0.1.4** and tag it `base-v0.1.4`.
- Leave `0.1.3` as is (consumers may have vendored it, e.g. insurance-broker
  vendors this exact artifact).

## Acceptance criteria
- [ ] Running the release for an already-published version fails without pushing.
- [ ] `0.1.4` published; its content equals tag `base-v0.1.4`.
- [ ] Release docs state that versions are immutable.

## Validation
Dispatch the workflow twice for the same version; the second run fails.

## Completion
- Commit/PR:
- Date:
- Notes:
