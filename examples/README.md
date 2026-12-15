# runbox examples

Workflows for runbox itself (`runbox run`, `runbox submit`, a runbox server) and the hub
runner configs they run on. GitHub runner configs (sandbox-adapter-gha) are in
[adapters/gha/examples](../adapters/gha/examples). A larger suite that uses every feature,
with the expected outcome in each file's header, is [testdata/soak](../testdata/soak).

| File | Shows |
|---|---|
| [hub/01-two-profiles.yaml](hub/01-two-profiles.yaml) | hub runner config: `runtime: auto` and its precedence, `jobImages`, limits, host volumes, aux profiles picked by `runs-on` |
| [workflows/01-go-ci.yml](workflows/01-go-ci.yml) | CI: container, a service with a health check, `resources:`, `caches:`, a host volume, an artifact |
| [workflows/02-matrix-release.yml](workflows/02-matrix-release.yml) | release: inputs, a matrix with `exclude`, artifacts between jobs, job outputs, `secrets:` allow-list, step `retry:` |
| [workflows/03-deploy.yml](workflows/03-deploy.yml) | deployment environments: a branch rule, reviewers (`runbox approve`), per-environment vars and secrets, `concurrency` |
| [workflows/04-nightly.yml](workflows/04-nightly.yml) | `schedule` and `workflow_dispatch` on a registered workflow, an aux profile, `timeout-minutes`, `if: failure()` |

Every workflow runs on `hub/01-two-profiles.yaml` as written, so their images, volumes and
labels must stay in step with it. The tests check that: `spec` parses each workflow with no
warnings and validates it against the workflow schema; `adapters/ci/config` validates the hub
configs against the config schema; `adapters/ci/hubrunner` loads them and runs every workflow
on a fake engine with nothing refused.

Live, on the soak host: `deploy/soak/examples.sh` (in the soak bundle) runs all four with
`runbox run -runner hub` in a copy of a small Go/Node project
([testdata/examples-ws](../testdata/examples-ws)) and checks each one's log.

```sh
runbox run -runner hub -config examples/hub/01-two-profiles.yaml examples/workflows/01-go-ci.yml
runbox submit -input version=1.2.3 -f examples/workflows/02-matrix-release.yml
runbox workflows push -name nightly examples/workflows/04-nightly.yml
```
