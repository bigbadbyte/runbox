# Switching a host from gha-scaleset to sandbox-adapter-gha

sandbox-adapter-gha reads gha-scaleset 0.23.0's config unchanged (keys, defaults, env
`GHA_SCALESET_*`, flags) and keeps its metric names, so dashboards and alerts keep working.
This page is the one-time switch on a host that runs gha-scaleset today, and the way back.

**Not yet done on a real host.** Two features still need a live check before production
relies on them (see [Live checks](#live-checks-before-the-first-production-host)).

A **runbox 1.0** host (units `runbox*.service`) takes the release tarball's
[`deploy/upgrade-from-1.0.sh`](#upgrade-a-runbox-10-host) instead: in place, same names.

## What changes, what stays

| | gha-scaleset | sandbox-adapter-gha |
|---|---|---|
| binary, unit | `/usr/local/bin/gha-scaleset`, `gha-scaleset.service` | `/usr/local/bin/sandbox-adapter-gha`, `sandbox-adapter-gha.service` |
| config | `/etc/gha-scaleset/config.yaml` | `/etc/sandbox-adapter-gha/config.yaml` (same content works) |
| state dir | `/var/lib/gha-scaleset` | `/var/lib/sandbox-adapter-gha` (job store, per-run metrics, runner disks) |
| staging mounts | `/run/gha-scaleset/stage` | `/run/sandbox-adapter-gha/stage` |
| runner containers | `gha-<name>-xxxxxxxx`, labels `io.bbb.gha-scaleset.*` | `sandbox-gha.gha.gha-<name>-xxxxxxxx`, labels `io.bbb.sandbox.*` |
| sticky state | `gha-sticky/default_<set>`, volume `gha-sticky-default_<set>-docker` | `gha-sticky/gha.default_<set>`, volume `gha-sticky-gha.default_<set>-docker` |
| same | scale set on GitHub (reused by name), runner network `gha-ci` and its label, firewall chains `GHA-CI`/`GHA-CI-IN`, runner slices, volume host paths and `.slots`, clone pools and managed images, `gha-dns` / `gha-registry-cache` services, metric names, runner image | |

Consequences:

- **Running runners are not handed over.** The adapter can't adopt gha-scaleset's containers
  (other labels). Because both use the same runner name prefix, volume slots and clone pools,
  the adapter **refuses to start while any gha-scaleset runner is running** (message names
  them). Stop gha-scaleset first and let its busy runners finish.
- **Sticky runners start fresh once** (QUESTIONS Q15): the first job on a sticky profile
  fetches packages and images again. The old image and volume stay until removed by hand.
- The scale set itself stays: queued jobs wait on GitHub while no process listens and are
  taken by the adapter when it starts.

## Switch

As root, on the host. Each step can be repeated.

1. **Install** (starts nothing, stops nothing):

   ```sh
   sudo ./deploy/install-switch.sh ./sandbox-adapter-gha
   install -m 0600 /etc/gha-scaleset/config.yaml /etc/sandbox-adapter-gha/config.yaml
   ```

   Key files the config names by path (e.g. `app.privateKeyFile: /etc/gha-scaleset/app.pem`)
   can stay where they are. Keep `user:` as it is (`gha-scaleset` works; it is already in the
   needed groups) or set `user: sandbox-adapter-gha`.

2. **Check** (root phase checks only, then config, engine, image contract and GitHub):

   ```sh
   sandbox-adapter-gha -config /etc/sandbox-adapter-gha/config.yaml -check
   ```

   While gha-scaleset still runs runners this fails with "gha-scaleset runners still
   running": everything before that point is fine.

3. **Drain gha-scaleset.** Stopping it leaves busy runners running and removes idle ones:

   ```sh
   systemctl disable --now gha-scaleset
   watch docker ps --filter label=io.bbb.gha-scaleset.managed=true   # wait until empty
   ```

   Jobs queued meanwhile wait on GitHub.

4. **Start the adapter:**

   ```sh
   systemctl enable --now sandbox-adapter-gha
   journalctl -fu sandbox-adapter-gha
   ```

   Expect `hub started`, `adopted runners count=0`, then `runner started` per runner up to
   `minRunners` and per queued job. With `metrics.listen`, `/readyz` turns 200.

5. **Verify** with a real job: one workflow run per profile (`deploy/smoke-workflow.yml` from
   gha-scaleset works). Check `gha_scaleset_jobs_completed_total` moves, and for a profile with
   `volumes.repo`/`workflow` that the job sees its volume.

6. **Clean up** (after a few days without rollback):

   ```sh
   docker rmi gha-sticky/default_<scale set>                 # per sticky profile
   docker volume rm gha-sticky-default_<scale set>-docker
   rm -rf /var/lib/gha-scaleset/disks                        # runner disk images, if any are left
   ```

   Keep `/etc/gha-scaleset` and the `gha-scaleset` binary while `gha-dns` and
   `gha-registry-cache` run from it (they are gha-scaleset's services; the adapter only talks
   to them).

## Rollback

The same steps the other way round: stop the adapter and let its busy runners finish, then
start gha-scaleset.

```sh
systemctl disable --now sandbox-adapter-gha
watch docker ps --filter label=io.bbb.sandbox.managed=true --filter name=sandbox-gha   # wait until empty
systemctl enable --now gha-scaleset
```

gha-scaleset doesn't know the adapter's runners either. Start it only once they are gone:
unlike the adapter, it has no guard against the other's runners.

Clone pools: the adapter promotes bases with gha-scaleset's layout, so gha-scaleset continues
from the newest base. Sticky profiles start fresh again unless the old image is still there.

## Upgrade a runbox 1.0 host

From the unpacked release tarball, as root (RFC 012):

```sh
sudo ./runbox-<v>/deploy/upgrade-from-1.0.sh            # dry run: checks, prints each step
sudo ./runbox-<v>/deploy/upgrade-from-1.0.sh --apply    # upgrade
sudo /usr/local/share/runbox/upgrade-from-1.0.sh --rollback   # back to 1.0
```

- **Before changing anything** it loads every unit's config with the new adapter under
  `-instance runbox1` (the unit's env and secret files included); a config that doesn't load
  stops it.
- **Changes:** one drop-in `50-upgrade-from-1.0.conf` per 1.0 unit whose `ExecStart` runs
  `sandbox-adapter-gha -instance runbox1` with the unit's own `-config` and subcommand; new
  binaries (`runbox` becomes the CLI, the `gha-scaleset` link points to the adapter).
- **Stays:** unit files and their drop-ins (state dirs), configs, network, chains
  `RUNBOX`/`RUNBOX-IN`, slices, DNS/cache sockets and data, env `RUNBOX_<KEY>`, metric names
  (`runbox_*`, and `gha_scaleset_*` while `metrics.legacyNames`, default on under runbox1), and
  the scale set.
- **Runners:** neither daemon adopts the other's. `--apply` stops runbox and waits until 1.0's
  busy runners finish (`--timeout SEC`, default 3600; on timeout it starts 1.0 again and
  changes nothing; `--force` removes them). Rollback waits for the adapter's runners the same way.
- **Backup** in `/var/backups/runbox/upgrade-from-1.0-<time>` (binaries, units, unit states).
  If the new daemon doesn't log `listening` within 90 s, it rolls back by itself (`--no-wait`
  skips the wait). The registry cache storage unit (a oneshot that mounts the cache image) is
  not restarted; its new `ExecStart` applies at the next boot.
- **Later releases:** run the newer tarball's `upgrade-from-1.0.sh --apply`; on an upgraded
  host it only replaces the binaries and restarts the units. `install.sh` and `uninstall.sh`
  refuse an upgraded host.

Tested by `scripts/test-upgrade.sh` (throwaway sysbox container with 1.0's units and binary):
dry run, drain timeout, `--force`, automatic rollback, apply, re-run, rollback restores 1.0's
binary and units byte for byte. Not covered there: a listening scale set (no GitHub).

## Live checks before the first production host

Two features couldn't be tried in the development sandbox. Check them on the first host (or a
staging host) before relying on them:

1. **Per-job volumes** (`volumes.repo` / `volumes.workflow`): a job on a sysbox runner sees
   `<hostPath>/<owner>/<repo>` at its `mountPath`, early (on `job_claim`) and on job start;
   `gha_scaleset_volume_attach_total{result="ok"}` counts it.
2. **`runner.runtime: host`** under systemd: a runner starts as unit `gha-host-runner-*`, runs a
   job (incl. `docker run` inside), and its unit and root dir are gone after it exits.

Also worth one look: a sticky profile keeps state across two jobs; a cloned volume promotes a
base after a matching job; `systemctl reload sandbox-adapter-gha` applies a changed `maxRunners`.
