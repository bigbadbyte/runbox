# QUESTIONS — runbox

Open decisions for the supervisor (AGENTS.md §3 headless mode in the ai-os repository: each has
its ticket, whether it blocks, the default used meanwhile, and alternatives). Q13–Q18 moved here
from ai-os `QUESTIONS.md` on 2026-12-02 and keep their numbers; new questions continue at Q19.

## Q48. `metrics.legacyNames` default

- **RFC:** [012](rfc/wip/012-ci-cd-and-one-command-install.md). **Blocking:** no.
- runbox 1.0 serves every `runbox_*` series also as `gha_scaleset_*` (default on, "removed in
  2.0.0"). Ported: under `-instance runbox1` the key defaults to true, so an upgraded 1.0
  host's dashboards keep working; elsewhere it defaults to false and changes nothing.
- **Default:** as above (no feature degrades for a 1.0 host; fresh installs pay double scrape
  size until they set `metrics.legacyNames: false`).
- **Alternatives:** default false for fresh installs (needs a "fresh vs upgraded" marker, e.g.
  the installer writing `legacyNames: false` into new configs); or drop the key at the switch.

## Q47. Branch pre-releases pile up

- **RFC:** [012](rfc/wip/012-ci-cd-and-one-command-install.md). **Blocking:** no.
- Every shipped push to a `claude/*` branch publishes a tag, a GitHub pre-release and two
  image tags.
- **Default:** keep them; a manual workflow deletes branch pre-releases older than 30 days
  (`.github/workflows/cleanup.yaml`: dry run by default; release, tag and image version).
- **Alternatives:** publish only on manual dispatch; or keep only the newest N per branch.

## Q46. darwin/arm64 binaries

- **RFC:** [012](rfc/wip/012-ci-cd-and-one-command-install.md). **Blocking:** no.
- 1.0 shipped `runbox` for darwin/arm64. On this branch the GitHub adapter is Linux-only; the
  `runbox` CLI (submit, logs, `run -runner local`) builds for macOS.
- **Default:** linux/amd64 and linux/arm64 only.
- **Alternative:** also ship the `runbox` CLI for darwin/arm64.

## Q45. Host names for fresh installs: runbox 1.0's or gha-scaleset's

- **RFC:** [012](rfc/wip/012-ci-cd-and-one-command-install.md). **Blocking:** no.
- The adapter uses gha-scaleset's host names (network `gha-ci`, chains `GHA-CI`, label
  `io.bbb.gha-scaleset.managed`, sockets `/run/gha-dns/…`, metrics `gha_scaleset_*`). runbox 1.0
  renamed most of them (chains `RUNBOX`, label `io.github.bigbadbyte.runbox.managed`, runners
  `rbx-…`, metrics `runbox_*`, users `runbox*`). The upgrade must keep a 1.0 host's names, so
  the adapter needs 1.0's name set anyway.
- **Default:** 1.0's names for fresh installs too (one scheme going forward).
- **Alternative:** gha-scaleset's names for fresh installs, 1.0's only on upgraded hosts.

## Q44. Untrusted runs on this server: no backend meets the `untrusted` preset

- **RFC:** [011](rfc/archive/011-hub-runner-from-config-and-soak.md) (slice 3); Q32.
- **Blocking:** no.
- **Context:** the hub runner runs untrusted runs under the `untrusted` preset (hardened +
  `host_kernel_shielded` = `userns`, `tenant_uid_isolation`, `syscall_filter`,
  `host_kernel_shielded`). On this host: sysbox lacks `host_kernel_shielded` and
  `tenant_uid_isolation`; gVisor (runsc, registered) lacks `userns` and `tenant_uid_isolation`;
  kata needs `/dev/kvm` (absent). So every untrusted job fails with `isolation_unavailable`
  (checked live 2026-12-15). That is safe but means fork pull requests never run here.
- **Default used:** keep the preset as is (fail closed).
- **Alternatives:** (1) require only `host_kernel_shielded` + `syscall_filter` for untrusted
  runs (gVisor qualifies: the workload never reaches the host kernel; its sentry runs as host
  root with reduced capabilities); (2) a config key choosing the requirement (root-only, never
  below a floor); (3) enable nested KVM on the VPS for kata.

## Q43. Job services on the hub runner: how they are networked and what is honoured

- **RFC:** [008](rfc/archive/008-services-volumes-caches.md) slice 4.
- **Blocking:** no.
- **Context:** GitHub runs a container job's services on a per-job bridge network, where the
  key is the host name. A job without a container reaches them on `localhost` through mapped
  ports instead. Most workflows use one of the two forms. Hub sandboxes default to no network
  (`network.none`); the hub had no per-job network, alias or image-entrypoint support.
- **Default used:** the `hubrun.Services` port. Its default is `NetworkServices`: each service is
  a sibling hub sandbox (`<job>-svc-<key>`, same client and profile) started with
  `start.service` (the image's own entrypoint/cmd) and `start.networkOf: <job box>`. That is
  Docker's `--network container:`, so the service shares the job box's network namespace. The
  job box gets `start.hosts` `<key> → 127.0.0.1`, so both `localhost:<port>` and `<key>:<port>`
  work, with or without a profile network. New core features: `init.image`, `network.share`
  and `hosts` (engine backends; `hostrun` and the others reject them). The profile must allow
  each service image (override `image`). Honoured: `image`, `env`, `ports` as `N` or `N:N`
  (mapping one port to another can't work on a shared network, so it is refused), and
  `options` limited to `--health-cmd/-interval/-timeout/-retries/-start-period` (other options
  are refused). The health command runs with `sh -c` in the service until it passes, with
  Docker's defaults. The steps see `job.services.<key>.{id, network: "", ports}`. Service
  `volumes` (profile host volumes, Q42) and `credentials` are honoured since RFC 010. Services are removed before the job box on
  success, failure and cancel; the hub also sweeps a service whose job box is gone, and never
  idle-sweeps one.
- **Alternatives:** (1) a per-job engine network that runbox creates, with the key as a network
  alias (GitHub's container-job form, but `localhost` doesn't work, and the hub would need to
  create and remove networks); (2) services inside the job box via a nested dockerd (sysbox
  only); (3) done by RFC 010: service `volumes` and `credentials`.

## Q42. Runbox `volumes:` and container extras on the hub runner

- **Answered 2026-12-13 (owner):** "no docker volumes. Bind-mounts only [ie volumes mapped to
  host's paths]." Built as: the hub profile names host directories (`Profile.Volumes`, name →
  absolute host path, optionally read-only); a job mounts them by name (`start.mounts`), never
  by host path. Runbox `volumes:`, `container.volumes` and service `volumes` (`name:/path[:ro]`)
  map onto that; raw host paths stay refused. RFC 010.

- **RFC:** [008](rfc/archive/008-services-volumes-caches.md) slice 3; open work in
  [010](rfc/archive/010-hub-volumes-and-container-extras.md).
- **Blocking:** yes for runbox `volumes:` on the hub runner; no for the rest.
- **Context:** runbox `volumes:` are `{name, path, readOnly}`. The hub's only volume field is
  `live.volumes` (`kind: repo | workflow`, `mountPath`), and the hub validates and records it but
  mounts nothing (README "hub" limits). No backend attaches a per-repo or per-workflow volume;
  the GitHub adapter does it with its privilege helper and cloned volumes. Mapping `volumes:` onto
  `live.volumes` now would drop them silently.
- **Default used:** `volumes:` stays refused on the hub runner. `container.env` is honoured: it
  is the box's environment, under the workflow and job `env`, and not in the `env` context (as
  on GitHub). `container.ports`, `volumes` (host paths), `options` and `credentials` are each
  refused with their own error (`run/internal/refuse`); the profile owns mounts, network and
  registry access.
- **Alternatives:** (1) the hub mounts `live.volumes` itself from a profile-configured
  directory per kind (`<root>/<kind>/<repo|workflow key>`), then hubrun maps `name: repo |
  workflow` to them; (2) named runbox volumes backed by engine named volumes (`Keep.Volumes`);
  (3) allow a documented `options` subset (`--cpus`, `--memory` → `resources`).

## Q41. Caches and artifacts: how the agent reaches the stores, and the stream format

- **RFC:** [008](rfc/archive/008-services-volumes-caches.md).
- **Blocking:** no.
- **Context:** job `caches:`, `actions/cache` and the artifact actions run in the agent (in the
  box for the hub runner), but the stores (`run/store.Caches`, `Artifacts`) live with the
  runner on the host. The box gets no store credentials and no host paths.
- **Default used:** an agent port `agent.Transfers` (restore/save a cache, put/get/list
  artifacts). The local runner implements it in-process (`run/pack` on the host paths). The
  hub runner: the agent sends a `request` event and reads the `Reply` as one JSON line on its
  stdin, which stays open after the input; the runner packs/unpacks in the box with the agent
  binary's `pack`/`unpack` commands and moves the stream between the box and the store. The
  stream is a gzip'd tar whose entries are named by the index of the path asked for, so it
  unpacks into the same list of paths anywhere; uid/gid cleared, links kept as links, special
  files skipped; unpacking is confined to the asked paths (`os.Root`). The cache store comes
  from the runner's config (CLI: a directory; none: `caches:` is refused as before).
  Artifacts: `runbox run -artifacts DIR` makes a new run id per invocation (also
  `github.run_id`); server and worker runs use the run's id and the server's store through the
  lease. The store keeps a name once, so `overwrite: true` runs the real upload action;
  `retention-days`/`compression-level` are validated but ignored (the store's policy). Job
  caches on server/worker runs stay on the worker's host (`-cache-dir`), not on the server.
- **Alternatives:** (1) bind-mount a per-job cache volume into the box (fast, but the box sees
  the store); (2) an HTTP cache service in the box speaking GitHub's cache API (the real
  actions run unchanged; more surface); (3) zstd instead of gzip.

## Q40. Running GitHub actions: where they are fetched, where Node comes from

- **RFC:** [006](rfc/archive/006-github-actions-steps.md).
- **Blocking:** no.
- **Context:** an action step needs the action's files and, for JavaScript actions, a Node
  runtime; Docker actions need a container engine. The agent runs inside the box (hub runner)
  or on the host (local runner).
- **Default used:** the agent fetches actions where it runs, through the `actions.Source`
  port: `Git` (shallow fetch of the ref, cache keyed by the resolved commit; public
  repositories, or a token in `RUNBOX_ACTIONS_TOKEN`, masked). The box therefore needs `git`
  and network to the forge. Node is `RUNBOX_NODE`, else `node` on the box's PATH (the job
  image provides it, as GitHub's images do); none: the step fails naming both. Docker actions
  need `docker` in the box; none: the step fails. Native replacements (`actions/checkout` →
  git) are on by default; GitHub's defaults for inputs are kept. A step asking for what the
  native checkout doesn't do (ssh-key, sparse-checkout, filter, lfs, submodules, the
  pull_request_target/workflow_run events) runs the real action; `-native=false` keeps all real.
- **Alternatives:** (1) fetch on the host before the job and bind-mount the actions read-only
  (no network in the box; needs hub profile mounts); (2) a runbox-provided read-only Node
  mount; (3) a registry mirror `Source`; (4) native replacements off by default.

## Q39. Deployment environments: what approval holds, what a refusal fails

- **RFC:** [007](rfc/archive/007-more-triggers-and-environments.md) (slice 2).
- **Blocking:** no.
- **Context:** one queue item runs all of a run's jobs on one worker (Q27/Q28), so runbox
  can't hold a single job of a running run the way GitHub does.
- **Default used:** approval holds the **whole run**: it is stored as `waiting` and not
  queued until a reviewer (a principal named in the environment's `reviewers`, or an
  `admin`) approves it; one approval covers every environment the run uses, and the
  approver must review all of them. Reject fails the run and its jobs; cancel works too. A job
  whose environment doesn't allow the run's ref (`branches`; no ref: refused) **fails
  without running**, and the rest of the run goes on (jobs that need it are skipped). The
  environment name is worked out when the run is queued, from `github` (the trigger payload)
  and `inputs`; a name that can't be worked out refuses the job. No wait timer (`"wait"` is
  rejected in the file) and no deployment records or `url` display yet. An environment that
  isn't configured protects nothing (GitHub makes one on first use).
- **Alternatives:** (1) per-job approval by splitting a run into one queue item per job
  (bigger change to RFC 005's scheduling); (2) refuse the whole run on a branch mismatch;
  (3) a `wait` timer; (4) names from `vars` too (needs the values at queue time).

## Q38. More `on:` events: what fires, and how `workflow_run` follows runs

- **RFC:** [007](rfc/archive/007-more-triggers-and-environments.md) (slice 1).
- **Blocking:** no.
- **Context:** RFC 007 adds `release`, `issues`, `issue_comment`, `merge_group` and
  `workflow_run`. GitHub runs some of these from the default branch, and `workflow_run` can
  follow workflows on the forge or runbox's own runs.
- **Default used:** filters as GitHub's: `types:` (none: every type, unlike pull requests);
  a type GitHub never sends is a warning. `workflow_run` needs `workflows:` (globs) and takes
  `branches`/`branches-ignore` on the followed run's head branch. The github context's `ref` is
  the release tag (`refs/tags/<tag>`), the merge queue branch, or the repository's default
  branch (issues, comments, workflow_run). runbox always runs the newest registered version
  (it has no per-branch workflow files). An `issue_comment` on a fork's pull request runs
  trusted, as on GitHub. `workflow_run` fires both from forge deliveries and when a runbox run
  ends (type `completed`; `github.event.workflow_run` with `name`, `conclusion`,
  `head_branch`); a chain stops after 3 (`trigger.MaxChain`, as GitHub). Followers run trusted
  even after an untrusted run, as on GitHub. Gitea/Forgejo send the same headers and payloads
  for these events, so the `github` forge reads them.
- **Alternatives:** (1) `issue_comment` on fork pull requests untrusted (safer than GitHub);
  (2) followers of untrusted runs untrusted; (3) only forge `workflow_run`, not runbox's own;
  (4) a separate `gitea` forge.

## Q37. Management endpoints: how far admin reaches, where API-issued tokens live

- **RFC:** [009](rfc/archive/009-control-plane-follow-ups.md) (slice 8).
- **Blocking:** no.
- **Context:** slice 8 asks for `pools`, `workers` and `tokens` endpoints. Tokens issued over
  the API must outlive a restart; who may call these endpoints is open.
- **Default used:** new scope `admin` (issued only on purpose, e.g. `runbox server token root
  admin`). Routes under `/api/v1/admin/`: `GET pools` (pools with their runners), `DELETE
  pools/{pool}/runners/{id}`, `GET workers` (live leases: worker, run, workflow, attempt,
  expiry; a worker that holds nothing isn't listed, as workers aren't registered), `GET|POST
  tokens`, `DELETE tokens/{name}`. Tokens: port `api.TokenStore` (`Auth` + `List`/`Issue`/
  `Revoke`), default `server.TokenFile` = the `-tokens` file, re-read on each request (an issue
  or revoke, or a hand edit, applies at once) and rewritten atomically 0600, other lines and
  comments kept. Token names are unique among API-issued tokens; an admin token may issue
  any scope, `admin` included. Contract tests: `control/api/tokentest`. CLI: `runbox admin
  pools|revoke-runner|workers|tokens|issue-token|revoke-token`. Webhooks stay in the `-hooks`
  file (Q33).
- **Alternatives:** (1) an admin may issue only scopes it holds (moot while admin is all-powerful);
  (2) tokens in the store (sqlite) instead of the file; (3) token expiry; (4) hooks managed
  over the API (Q33 alt 1); (5) registered workers (a heartbeat list, idle ones too).

## Q36. OIDC sign-in: which issuer, claims and scope mapping

- **RFC:** [009](rfc/archive/009-control-plane-follow-ups.md) (slice 7).
- **Blocking:** no (static tokens keep working; OIDC is off unless `-oidc` is given).
- **Context:** RFC 009 asks for an OIDC `Auth`. Which issuer the owner will use (GitHub Actions
  tokens, Google, Keycloak, Dex…), and which claims carry group membership, is unknown.
- **Default used:** `control/oidc.Verifier` checks a bearer JWT: RS256 or ES256 only (no
  `none`, no HMAC), key by `kid` from the issuer's JWKS (discovery `jwks_uri` or `jwks_url`;
  https, plain http only on loopback; keys kept, refetched for an unknown `kid` at most every
  30 s), `iss` equal, `aud` holding the audience, `exp` required, `nbf` honoured, 1 min clock
  skew. The principal is `oidc:<sub>` (or `name_claim`); its scopes are those of every rule
  whose claim equals, or is a list holding, the rule's value. No rule matched: no scopes.
  `runbox server start -oidc oidc.json` chains it after the `-tokens` file. Example:
  `{"issuer": "https://token.actions.githubusercontent.com", "audience": "runbox", "rules":
  [{"claim": "repository_owner", "value": "bigbadbyte", "scopes": ["runs:write"]}]}`.
- **Alternatives:** (1) the CLI signs in (device flow) and stores the ID token; (2) rules with
  all-of conditions (claim A and claim B) instead of any-rule-adds-scopes; (3) more algorithms
  (PS256, EdDSA); (4) several issuers.

## Q35. Secret and variable scopes: which layers, and where they live

- **RFC:** [009](rfc/archive/009-control-plane-follow-ups.md) (slice 7); environments: RFC 007.
- **Blocking:** no.
- **Context:** RFC 009 asks for scopes "global / project / environment". runbox is single
  tenant (Q23) and has no project object; job `environment` isn't decoded yet (RFC 007).
- **Default used:** a "project" is a workflow name. Port `kv.Scopes` (a `kv.Store` with
  `In(Scope)`), default `kv.Layered` (global store plus one store per scope); `kv.FileScopes`
  keeps each scope in a file beside the global one (`secrets.db.workflow.ci`, sealed with the
  same key). A run reads the global values with its workflow's scope on top (the scope wins);
  a run whose workflow name is a file path gets the global ones only. API: `?scope=workflow:<name>`
  on `/api/v1/vars|secrets`; CLI: `runbox vars|secrets … -scope workflow:<name>`. The same
  tokens (`vars:*`, `secrets:write`) cover every scope. Environment scope: a new `Kind` when
  RFC 007 decodes `environment`, applied per job.
- **Alternatives:** (1) a scope per repository (from the trigger payload) instead of per
  workflow; (2) per-scope token restrictions (a token may write only `workflow:ci`); (3) one
  file holding all scopes (fewer files, but every write rewrites all of them).

## Q34. Admission: capacity as a per-run ceiling

- **RFC:** [009](rfc/archive/009-control-plane-follow-ups.md) (slice 6).
- **Blocking:** no.
- **Context:** workers and pools should lease only runs a host can admit.
- **Default used:** a worker's or pool runner's capacity (`-cpus/-memory-mb/-disk-mb`; a pool's
  `runner.resources.max`) is a ceiling per run: a run is leased only if the most any of its
  jobs asks in literal `resources:` fits. Nothing is booked across a worker's parallel runs,
  and `resources:` given by an expression count as nothing (they're known only at run time).
  The server's in-process workers have no limit.
- **Alternatives:** (1) live free room: workers report what they can admit now (as GHA-041
  `advertise: admittable`) and the queue books it per lease; (2) refuse expression
  `resources:` at submit, or evaluate them against inputs; (3) a server-wide default capacity.

## Q33. Webhooks: which forges, and where hooks are configured

- **RFC:** [009](rfc/archive/009-control-plane-follow-ups.md) (slice 5), [007](rfc/backlog/007-more-triggers-and-environments.md).
- **Blocking:** no.
- **Context:** `POST /api/v1/hooks/{forge}` needs a forge format and per-hook secrets.
- **Default used:** one forge, `github` (GitHub's `X-Hub-Signature-256` HMAC-SHA256; Gitea and
  Forgejo send the same header). Hooks live in a JSON file (`runbox server start -hooks`,
  re-read per delivery): name → forge, secret, optional workflow list. Events: push,
  pull_request, pull_request_target. Each forge is a `trigger.Forge` (add one: a type plus
  `RegisterForge`); hook storage is the `trigger.Hooks` port.
- **Alternatives:** (1) hooks managed over the API (scope `admin`, with slice 8); (2) GitLab's
  `X-Gitlab-Token` format next; (3) one secret for the whole server.

## Q32. How untrusted runs (fork pull requests) are isolated

- **Answered 2026-12-15 (owner):** "enforce is OK" — alternative (1): untrusted runs always get
  the strictest sandbox settings whatever the worker, and a worker without a sandbox refuses
  them. Built in RFC 011 slice 3: `-runner local` refuses untrusted runs; `-runner hub` runs
  them under the `untrusted` preset (or fails the job), and its workers lease them by default.

- **RFC:** [009](rfc/archive/009-control-plane-follow-ups.md) (slice 5), RFC 005 design 8.
- **Blocking:** no.
- **Context:** RFC 009 says untrusted events run "with the `untrusted` sandbox preset". The
  local runner isolates nothing, and today's runners don't pick a preset per run.
- **Default used:** untrusted runs get no secrets (ledger) and are leased only by workers that
  list the label `untrusted` themselves (`runbox worker -label untrusted …`); `AnyLabel`
  workers, including the server's in-process ones, never take them. Whoever gives a worker
  that label vouches that it isolates (e.g. a hub runner with the `untrusted` preset).
- **Alternatives:** (1) the worker applies the `untrusted` preset itself when `run.Untrusted`
  (needs per-run presets in `run/hubrun`); (2) refuse untrusted events outright until (1)
  exists; (3) require owner approval per fork run (GitHub's "approve and run").

## Q31. Workflow registry: name rules and how `runbox submit` names a registered workflow

- **RFC:** [009](rfc/archive/009-control-plane-follow-ups.md) (slice 4).
- **Blocking:** no.
- **Context:** registered workflows need names safe in URLs and files; the CLI must tell a file
  argument from a registered name.
- **Default used:** a name is a letter or digit, then letters, digits, `.`, `_` or `-` (at most
  100). `runbox submit -registered <name>` runs the newest version, `-version <v> <name>` a pinned
  one; without either the argument is a file, as before. `-name` doesn't combine with them.
- **Alternatives:** (1) `runbox submit name@version` syntax (like `uses:`); (2) treat an argument
  that isn't an existing file as a registered name (shorter, but a typo submits the wrong thing);
  (3) allow `/` in names for namespaces (`team/ci`).

## Q30. Re-run failed jobs: run their succeeded `needs` again?

- **RFC:** [009](rfc/archive/009-control-plane-follow-ups.md) (slice 2).
- **Blocking:** no.
- **Context:** GitHub's "re-run failed jobs" keeps the succeeded jobs and reuses their outputs.
  The run store keeps job states but not job outputs, so a re-run can't feed a failed job the
  outputs of a `needs` job it doesn't run again.
- **Default used:** `rerun -failed` plans the jobs that didn't succeed (failed, timed-out,
  cancelled, skipped because of those) and, through the plan, every job they need: succeeded
  `needs` run again, so their outputs are fresh. A plain `rerun` runs the whole workflow again.
  Either way it is a new run (new id) from the same source, inputs, priority and labels.
- **Alternatives:** (1) store job outputs (`store.Job.Outputs`, worker reports them) and seed the
  `needs` context, so only failed jobs run (GitHub parity); (2) refuse `-failed` when a failed
  job needs a succeeded one.

## Q29. Secrets at rest: AES-256-GCM (standard library) instead of age?

- **RFC:** [005](rfc/archive/005-control-plane.md) (design 6, 7).
- **Blocking:** no.
- **Context:** the RFC says the default `SecretStore` is an "age-encrypted local file". age is
  a new dependency (`filippo.io/age`); DEVELOPMENT §2.7 asks to avoid new ones when the
  standard library does the job.
- **Default used:** `control/kv.File` with a key: one JSON file sealed with AES-256-GCM
  (random nonce per write, format label `runbox-kv/v1` as associated data), rewritten
  atomically with mode 0600. The key is 32 random bytes, 64 hex digits in a key file
  (`runbox server key`; `runbox server start -secrets-key <file>`, never a flag value).
  Variables use the same store without a key. A run gets all vars, and the union of its jobs'
  declared `secrets:` (all if a job declares none, as on GitHub).
- **Alternatives:** (1) age (recipients/identities, key rotation by re-encrypting); (2) Vault
  or SOPS; (3) per-scope stores (global/project/environment, RFC design 7) once projects
  exist (Q23). All fit behind `kv.Store`.

## Q28. `runbox` CI driver: how do runner containers join, and which runs may they take?

- **RFC:** [005](rfc/archive/005-control-plane.md) (design 1, 4, 8).
- **Blocking:** no.
- **Context:** the host daemon's scaler starts one sandbox per job and gives it a single-use
  registration (`ci.Pool.Register`). Job code runs in that sandbox, so whatever it gets must not
  open other runs to it.
- **Default used:**
  1. The pool's token has a new scope `pools:run` (register/revoke runners, read demand). Each
     `Register` gets a fresh `rbr_…` token from the server, bound to the runner's name, good for
     **one** lease (then only that run's calls). They live in server memory: after a server
     restart unused ones fail and the scaler replaces those runners.
  2. A run's queue item carries the union of its jobs' literal `runs-on` labels (expressions
     are skipped); a worker needs all of them. A worker without `-label` serves any run (`*`),
     so `runbox server -runner local` and `runbox worker` keep working as before.
  3. Demand = queued + leased runs this pool's labels can serve; the driver polls it (5 s) and
     reports Started/Completed for its own runners from the server's view.
- **Alternatives:** (1) persist registrations in the store; (2) runners share the pool token
  (simpler, but a job could lease other runs); (3) per-job queue items (Q27) with exact labels.

## Q27. Control plane: queue whole runs or single jobs?

- **RFC:** [005](rfc/archive/005-control-plane.md) (design 4).
- **Blocking:** no.
- **Context:** the design matches jobs to pools by `runs-on` labels. That needs the server to
  walk each run's DAG (`needs`, outputs between jobs, matrix) and hand single jobs to workers.
  `run/exec` already does that walk inside one process.
- **Default used:** one queue item per run (priority and the workflow `concurrency` group); the
  worker that leases it runs every job with `run/exec` and reports per-job state and events.
  Per-job dispatch stays possible behind the same `sched.Queue` (items carry labels already).
- **Alternatives:** (1) per-job items now, the server driving the DAG; (2) per-run items with
  the run's union of `runs-on` labels as the worker requirement.

## Q26. RFC 004 closed without services, volumes and cache/artifact use: OK as a follow-up?

- **RFC:** [004](rfc/archive/004-job-runner-and-cli.md) (design 2, 4) →
  [008](rfc/archive/008-services-volumes-caches.md).
- **Blocking:** no.
- **Context:** RFC 004's acceptance criteria are all met (planner, agent, end to end on the fake
  and live on sysbox, the repo's CI via `runbox run`, gate). Its design text also names
  services as sibling sandboxes, `volumes`, and `CacheStore` use. Those keys are refused, never
  ignored; the cache and artifact ports exist with local defaults but no runner uses them yet.
- **Default used:** RFC 004 archived; the rest is RFC 008 (backlog, depends on 004). RFC 005
  (control plane) starts next.
- **Alternatives:** (1) do RFC 008 before RFC 005; (2) reopen RFC 004.

## Q25. `runbox run`: where does the hub runner get its hub configuration?

- **Answered 2026-12-15 (owner):** "Yes, the same config.yaml." Jobs still come by CLI
  (`runbox run`) or the REST API (submission; the SSE stream for live status). Isolation is
  per profile (root/default profile included), as in gha-scaleset: default = the first
  runtime available on the host from a precedence list (sysbox first); a boot precheck probes
  the list and fails when a profile names a runtime the host can't run. RFC 011.

- **RFC:** [004](rfc/archive/004-job-runner-and-cli.md) (design 2, 5).
- **Blocking:** no for the CLI and the in-process runners; yes for `runbox run -runner hub` as a
  shipped command.
- **Context:** `run/hubrun` is done and tested end to end against `hub.New` and the fake
  backend. The core has no hub config file format or loader: frontends build `hub.Config` in Go
  (the GitHub adapter from its own `config.yaml`). The CLI needs profiles, backends and the
  agent's bind mount from somewhere.
- **Default used:** the CLI ships only the `local` runner; `hubrun` is a library a frontend
  registers with `cli.RegisterRunner`. RFC 005 (control plane) brings the server-side config.
- **Alternatives:** (1) a small `runbox.yaml` (profiles + backend names) read by the CLI;
  (2) reuse the adapter's config schema; (3) make the CLI a client of the RFC 005 server only.

## Q24. Credentials for a real-GitHub dev runner pool?

- **2026-12-15 (used):** with Administration RW and Actions read the PAT ran the test scale set
  `rbxsoak` (RFC 011 goal 5, done). Test workflows live on lib-devops branch `claude/rbxsoak`
  (pushed with the bbb key; the PAT has no Contents write). After review: revoke the PAT and
  delete that branch (`sudo ./gh-uninstall.sh` removes the scale set).

- **2026-12-15 (owner):** a temporary fine-grained PAT for `bigbadbyte/lib-devops` (expires
  2027-01-14; stored root-only at `/etc/rbxsoak/github.token`, never in the repo). Checked: it
  reads the repo and its files, but has only Metadata read: runners, registration tokens and
  Actions answer 403 (they need **Administration: Read and write**, and **Actions: Read** to
  follow runs). Waiting for those two permissions on the same token.

- **Answered 2026-12-13 (owner):** "later; for now we'll test with the custom workdef" — test
  with runbox's own job definitions (the `runbox` driver / `runbox run`), no GitHub pool yet.

- **RFC:** [002](rfc/on_hold/002-generic-ci-layer.md) (host isolation, local dev deploy).
- **Blocking:** no. Everything up to a live GitHub run is tested with fakes.
- **Ask:** a GitHub App (or fine-grained token) for a throwaway test repo or org, so a dev
  instance (`-instance <name>`) can register its own scale set next to the live runbox.
- **Default used:** no live GitHub run; the dev deploy recipe is documented and tested with the
  fake driver.
- **Alternatives:** reuse the live App with a separate scale-set name and runner group (riskier:
  shares the App's rate limit and permissions).

## Q21. Which CI syntax does the runbox job spec build on?

- **Answered 2026-12-10 (owner):** yes, GitHub Actions syntax (the default below).
- **Ticket:** [RFC 003](rfc/backlog/003-job-spec.md).
- **Default used:** GitHub Actions workflow syntax as is, plus typed runbox-only fields
  (`resources`, `sandbox`, `volumes`, `caches`, `retry`, `secrets`, `queue`); v1 `uses:` covers
  `run`, `docker://`, runbox workflows and composite actions; JavaScript actions later.
- **Alternatives:** GitLab CI syntax; a runbox-only schema (Tekton-like); reuse nektos/act's
  parser instead of our own.

## Q22. Web UI in the control plane v1?

- **Answered 2026-12-10 (owner):** yes, API + CLI first.
- **Ticket:** [RFC 005](rfc/archive/005-control-plane.md). **Blocking:** no.
- **Default used:** API + CLI first, a small read-only UI later.

## Q23. Multi-tenant control plane in v1?

- **Answered 2026-12-10 (owner):** yes, one tenant with scoped tokens.
- **Ticket:** [RFC 005](rfc/archive/005-control-plane.md). **Blocking:** no.
- **Default used:** one tenant with scoped API tokens; projects/users later.

## Q20. Two runbox lineages: which one is runbox, and what happens to the other?

- **Clarified 2026-12-15 (owner):** "proven stable" = bundled, deployed on the server, given
  work (runbox's own YAML job definitions) that it handles flawlessly with every feature
  tested, then the same with GitHub jobs. Not done yet: RFC 011 builds towards it.

- **Answered 2026-12-13 (owner):** "main is the current live and continue being so until this
  refactoring is proven stable. Refactoring continues in this dedicated branch." So `main`
  stays runbox 1.0 (live); work stays on `claude/job-spec`; RFC 001 (switch) waits on "proven
  stable", not on a decision.

- **Answered 2026-12-10 (owner):** "We ARE doing runbox. Same project, massive refactoring. Lets
  stay in our branch for now." Work continues on `claude/import` / `claude/ci-split`; merging
  with `main` comes later. Release: mocked locally first, isolated from the host's live runbox.

- **Ticket:** [RFC 001](rfc/on_hold/001-first-release-and-switch.md), RFC 002.
- **Context:** `origin/main` (gha-scaleset's history, renamed) released **runbox v1.0.0**
  (2026-12-02) and runs on bbb-invoices. `claude/import` (wisp's sandbox library + the
  `sandbox-adapter-gha` port of gha-scaleset 0.23.0 onto the hub) shares no commit with it.
  Main's own PROGRESS: "Decide which becomes `main` / default before publishing"; it treats
  this line as GHA-023 (CI-neutral hub + CI adapters), done elsewhere and coming for review.
- **Blocking:** yes for RFC 001 (release/switch) and RFC 002's package moves; no for docs.
- **Default used:** nothing merged, nothing renamed; both branches stay as they are. RFC 001's
  release plan (Q18 tags `v0.2.0`/`adapters/gha/v0.1.0`) is on hold: `v1.0.0` already exists.
- **Alternatives:** (a) main stays runbox; this line becomes GHA-023 work on top of main (the
  library as packages under main's module, the adapter replacing main's `internal/runtime`,
  ported to main's 1.0 names and re-synced against `v1.0.0`, not lib-devops `31d12c4`);
  (b) the library moves to its own repository/module and main imports it; (c) this line
  becomes `main` (would undo a live release; not recommended).

## Q19. Copy AGENTS.md / DEVELOPMENT.md into runbox?

- **Answered 2026-12-10:** copied unchanged (identical to ai-os and to `main`'s copies).
- **Ticket:** [rfc/README.md](rfc/README.md).
- **Context:** runbox now keeps its own RFCs, questions and handoff. The shared process files
  live in ai-os and must stay identical across repositories; the agent may not edit them.
- **Blocking:** no.
- **Default used:** `rfc/README.md` points to ai-os `AGENTS.md` / `DEVELOPMENT.md`; the same
  rules (ticket states, gate, size caps, coverage floor) apply.
- **Alternatives:** copy both files unchanged into runbox (self-contained once open-sourced).

## Q13. Which gha-scaleset host services must the adapter have before it replaces gha-scaleset?

- **Ticket:** [RFC 001](rfc/on_hold/001-first-release-and-switch.md) (was ai-os RFC 061) (Step 3 progress, Open question 3).
- **Context:** `libs/go/sandbox-adapter-gha` runs runners through the hub (live-tested on sysbox).
  It now has metrics and the runner **firewall** (`-setup-network`, root, gha-scaleset's `netfw`
  verbatim; the systemd unit runs it before every start) and, since 2026-11-30, the registry
  cache and DNS forwarder links (it uses gha-scaleset's running services). It still lacks: job
  volumes (repovol), staging, sticky runners, capped disk, cloned volumes, start timeout, the
  job store, and gha-scaleset's periodic firewall drift check (the unit re-installs the rules
  at every start).
- **Blocking:** no for building; yes before production replaces gha-scaleset (only if that
  deployment uses one of the missing services).
- **Default used:** firewall built as a separate root step (the adapter stays unprivileged);
  the rest are listed as missing in the adapter README.
- **Alternatives:** port the others only when a deployment needs them (repovol needs root and
  id-mapped mounts).
- **Answered 2026-11-30 (supervisor):** production uses **all** of them; the feature set must
  not degrade. So the adapter replaces gha-scaleset only once it has every one: job volumes
  (repovol), staging, sticky runners, capped disk, cloned volumes, start timeout, job store,
  and the firewall drift check. Order agreed: drift check, job store, start timeout, then the
  rest. Drift check, job store and start timeout done 2026-11-30. Found while porting the job store: the
  per-runner resource metrics (rfc GHA-008/013, `metrics.runLabels`, `metrics.perRun`) are also
  missing and also needed for parity; added to the list.
  2026-11-30 (sudo granted): a key-by-key check found more gaps than the list above (gha-scaleset
  has 99 config keys; the adapter covered about 35). The full inventory, with status and plan per
  key, flag and metric, is in `libs/go/sandbox-adapter-gha/PARITY.md`. One mismatch to fix
  first: the adapter read `runner.resources.{cpus,memoryMB,pids}`, which gha-scaleset rejects;
  its keys are `runner.resources.max.*`.
  **Status 2026-12-02:** every PARITY.md row is ported in `bigbadbyte/runbox` branch
  `claude/import`; only live host checks remain (see PROGRESS.md).

## Q14. sandbox-adapter-gha: drop privileges with gha-scaleset's `user:`, or systemd's `User=`?

- **Ticket:** [RFC 001](rfc/on_hold/001-first-release-and-switch.md) (was ai-os RFC 061) (Step 3, `libs/go/sandbox-adapter-gha`).
- **Context:** per-job volumes (`volumes.repo/workflow`) need root for each attach, for the
  whole run. The adapter's unit used `User=` plus a root `ExecStartPre=+... -setup-network`;
  that leaves no root process to do attaches.
- **Blocking:** no.
- **Default used (agreed design 2026-12-01, root helper):** gha-scaleset's model and key. The
  service starts as root, runs the root phase in-process, then with `user:` re-runs itself as
  that user with **no** capability (gha-scaleset kept CAP_SYS_ADMIN etc.). The root parent stays
  and does only validated per-job volume operations over a socket pair (`privhelper`). The unit
  (`deploy/sandbox-adapter-gha.service`) now has no `User=` and no mount-namespace sandboxing
  (attach mounts must be in the host namespace), like gha-scaleset's. `-setup-network` still
  works as a standalone root step.
- **Alternatives:** `User=` with ambient capabilities (no helper, but the whole process keeps
  CAP_SYS_ADMIN); a separate root helper service with its own unit and socket (two units to
  deploy and keep in step).
- **Cloned volumes (2026-12-01, same rule):** gha-scaleset's dropped daemon kept CAP_SYS_ADMIN
  and CAP_FOWNER to snapshot, delete and limit btrfs subvolumes itself. The adapter keeps no
  capability, so the root parent owns the clone pools (package `clonemgr`: clone, staging mount,
  release, promote, swap loop, free-space checks) and the unprivileged side asks over the helper
  (`clone.prepare`, `clone.release`, `clone.promote`, `clone.list`, `clone.open`). The refresh
  rules (and the GitHub ref lookup) stay in the unprivileged side; root only promotes runners of
  configured volumes named like ours. One visible difference: with `user:`, gha-scaleset made the
  first (empty) base owned by the service user; here it is root-owned, as gha-scaleset without
  `user:`. Alternative: run clone ops in the child with CAP_FOWNER + CAP_SYS_ADMIN (gha-scaleset's
  way; breaks "no caps").

## Q16. sandbox-adapter-gha `host` runtime: where does it live?

- **Ticket:** [RFC 001](rfc/on_hold/001-first-release-and-switch.md) (was ai-os RFC 061) (table: `runtime/host` → module
  `host` jail, or a port of gha-scaleset's host runtime as a new module backend).
- **Context:** the module's `jail` can't run a runner: no image root (overlay of the runner
  image), no holder container on the runner network, no systemd unit with limits and a closed
  device policy, no nested dockerd, no user namespace option. gha-scaleset's host runtime has all
  of that (~2,000 lines).
- **Blocking:** no.
- **Default used:** port it into the module as a new backend package `hostrun` (name
  `hostrun`), frontend-neutral: everything comes from `sandbox.Spec`; the holder goes through the
  engine port; root work (unpack, overlay, units) behind a `Root` port with an in-process
  implementation; the adapter plugs its privilege helper in as another `Root`. The `jail` stays
  as is (wisp uses it).
- **Alternatives:** keep it inside the adapter (faster, not reusable); or grow `jail` into it
  (mixes two different threat models in one backend).
- **Status (2026-12-01):** default implemented: `hostrun` backend plus adapter wiring
  (`app/host.go`, `cmd/sandbox-adapter-gha/host.go`, `privhelper` host ops). Live root test of
  a real runner still open.

## Q15. sandbox-adapter-gha sticky runners: start fresh once after the switch?

- **Ticket:** [RFC 001](rfc/on_hold/001-first-release-and-switch.md) (was ai-os RFC 061) (Step 3, `libs/go/sandbox-adapter-gha`).
- **Context:** gha-scaleset keeps a sticky runner's state as image `gha-sticky/default_<name>`
  and volume `gha-sticky-default_<name>-docker`. The sandbox module puts the owner in every kept
  name (one owner never starts from another's state), so the adapter uses
  `gha-sticky/gha.default_<name>` and `gha-sticky-gha.default_<name>-docker`.
- **Blocking:** no.
- **Default used:** new names. The first sticky runner after the switch starts from a clean
  image (one slow job: packages and Docker images are fetched again). gha-scaleset's old image
  and volume stay until removed by hand (`docker rmi gha-sticky/default_<name>`,
  `docker volume rm gha-sticky-default_<name>-docker`); the switch notes will list that.
- **Alternatives:** retag the old image and copy the old volume to the new names as a one-off
  switch step (keeps the state, needs a script); or a module option to drop the owner from kept
  names (weaker separation between owners).

## Q17. runbox adapter: names and privilege-helper choices made while porting

- **Ticket:** [RFC 001](rfc/on_hold/001-first-release-and-switch.md) (was ai-os RFC 061) (Step 3; repo `bigbadbyte/runbox`,
  branch `claude/import`).
- **Context:** while porting the last gha-scaleset features, three choices had no exact
  gha-scaleset counterpart, because the adapter runs the scaler with **no** root rights and asks
  a small root "helper" process for anything privileged.
- **Blocking:** no.
- **Defaults used:**
  1. **Cloned volume keys** across profiles: `clonemgr.Key(profile, name)`. The root profile
     keeps the plain name; an aux profile uses `<profile>.<name>`. Metrics still label the plain
     volume name, as gha-scaleset does.
  2. **Root-only metric reads** (Docker disk usage under `/var/lib/docker`, nested containers
     under the runner's Docker data) go through new helper requests `res.disk` / `res.nested`.
     The helper only answers for a 64-hex container id whose name is one of this config's
     runners (engine prefix + owner + `.` + runner name), and caps the nested list at 1000.
     cgroup and `/proc` files are world-readable, so the unprivileged process reads them directly.
  3. **Clone metrics when dropped:** the pools live in the root parent, so `clone.prepare` now
     returns the setup time, `clone.promote` the skip reason, and a new `clone.stats` returns a
     pool's sizes and free space (only for configured volume names).
- **Alternatives:** (2) give the service user read access to `/var/lib/docker` (weaker); or drop
  disk/nested series when dropped (degrades metrics, against Q13).

## Q18. runbox: approve the first release and the production switch?

- **Ticket:** [RFC 001](rfc/on_hold/001-first-release-and-switch.md) (was ai-os RFC 061) (Step 3, roadmap step 1); repo
  `bigbadbyte/runbox`, branch `claude/import`. Switch steps and rollback:
  `adapters/gha/SWITCH.md`.
- **Context:** everything in PARITY.md is ported; gate and all root tests (in throwaway
  containers) are green. Ready for release except for the decisions below.
- **Blocking:** yes for the release (tags) and the production switch; no for anything else.
- **Asks:**
  1. **Tags.** Proposed: core `v0.2.0` (wisp already tagged `libs/sandbox/v0.1.0`),
     `engine/docker/v0.2.0`, `adapters/gha/v0.1.0`; the release commit drops the `replace`
     directives. Binaries: `scripts/build-adapter.sh 0.1.0` (linux amd64/arm64; default runner
     image `ghcr.io/bigbadbyte/lib-devops/gha-runner:0.23.0`, the one gha-scaleset 0.23.0
     pins). Who tags and pushes, and is `claude/import` merged to `main` first?
  2. **Live checks on the first host**, which the dev sandbox can't do: per-job volumes on a
     sysbox runner (`volumes.repo`/`workflow`) and `runner.runtime: host` under systemd
     (SWITCH.md "Live checks"). Which host, and may the agent run them there?
  3. **Switch guard.** Default used: the adapter refuses to start (and `-check` fails) while any
     running container has `io.bbb.gha-scaleset.managed=true`, because it can't adopt those
     runners and they share its name prefix, volume slots and clone pools (its stale cleanup
     would detach their volumes mid-job). Alternative: skip such names in the stale cleanup
     and start anyway (faster switch, more code paths to trust).
  4. **Root-test image.** `scripts/test-root.sh` builds `runbox-root-test:1` locally from
     `scripts/root-test.Dockerfile` (ubuntu:noble + btrfs-progs): the runner image has no
     `mkfs.btrfs`. OK, or publish it?
- **Default used:** nothing tagged or released; the switch is documented, not done.
- **Alternatives:** (1) start the adapter at `v1.0.0` as gha-scaleset's successor; (2) a staging
  host first.
