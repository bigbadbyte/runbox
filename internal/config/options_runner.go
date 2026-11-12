package config

import "github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime"

// timeoutOptions: runner.timeouts (rfc GHA-026), one runner's life on
// every runtime. All ceilings: a profile may only shorten them. Checked
// every 30s (housekeeping), so a runner may outlive a limit by up to that.
func timeoutOptions() []option {
	d := func(key, def, desc string, p func(*Config) *Duration) option {
		return mk("runner.timeouts."+key, kDuration, def, desc,
			func() (func(*Config, string) error, func(*Config) string) { return dur(p) })
	}
	return []option{
		d("start", "0s", "A runner whose image hasn't started its runner process this long after the runner was created (stuck image pull, registration or its dockerd) is replaced; GitHub then hands a waiting job to the replacement. 0 = off. Checked every 30s.",
			func(c *Config) *Duration { return &c.Run.Timeouts.Start }).unlimitedCeiling(),
		d("job", "0s", "A job running longer than this is stopped: its runner is removed (GitHub marks the job failed). 0 = off (GitHub's own job timeout applies). Checked every 30s.",
			func(c *Config) *Duration { return &c.Run.Timeouts.Job }).unlimitedCeiling(),
		d("idle", "30m", "Runners that never get a job are recycled after this long (above minRunners). Was runner.idleTimeout.",
			func(c *Config) *Duration { return &c.Run.Timeouts.Idle }).ceiling(),
		d("lifetime", "6h", "Hard cap on a runner's life from its creation, busy or not. Was runner.maxLifetime.",
			func(c *Config) *Duration { return &c.Run.Timeouts.Lifetime }).ceiling(),
		d("stop", "30s", "How long one removal attempt may take (stop, then kill); a failed attempt is retried and the runner keeps its slot.",
			func(c *Config) *Duration { return &c.Run.Timeouts.Stop }).ceiling(),
		d("admission", "0s", "A runner waiting longer than this for room (its runner.resources.min) logs a warning and counts in gha_scaleset_admission_overdue_total; it keeps waiting (nothing is evicted). 0 = never warn. Was runner.resources.maxWait.",
			func(c *Config) *Duration { return &c.Run.Timeouts.Admission }),
	}
}

// runnerOptions: options for the runner container (image, isolation, registries, lifetimes).
func runnerOptions() []option {
	return []option{
		mk("runner.image", kString, DefaultRunnerImage, "Runner container image. Must contain the actions runner, its own dockerd and the gha-entrypoint (see image/).",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.Run.Image })
			}),
		mk("runner.runtime", kString, "sysbox-runc", "Runtime runners run under (rfc GHA-017). sysbox-runc (default): unprivileged container with its own dockerd and a user namespace. runc: confined container without a user namespace (nested namespaces such as bwrap work; no host devices, read-only /sys). host: process tree on the host in a copy-on-write sandbox, as a systemd service (with user:, the root parent starts and stops them for the daemon). runc and host protect the host from accidents, not from a job escaping on purpose: trusted jobs only. Per profile; must be listed in the root runner.allowedRuntimes. See -h \"Runtimes\".",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.Run.Runtime })
			}).choicesFrom(runtime.Names),
		mk("runner.allowedRuntimes", kStringList, "sysbox-runc", "Runtimes any profile may use (runner.runtime). Listing runc or host acknowledges that their runners are not isolated from the host like sysbox-runc runners (a job with root in the runner can deliberately escape); the daemon then logs a WARN per such profile (rfc GHA-017).",
			func() (func(*Config, string) error, func(*Config) string) {
				return list(func(c *Config) *[]string { return &c.Run.AllowedRuntimes })
			}).root(),
		mk("runner.network", kString, "gha-ci", "Docker network runners attach to. Adopted if it exists, else created (first free /24 in 10.213.0.0/16); the daemon firewalls it at start (internet + DNS only; exceptions: network.allow).",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.Run.Network })
			}).root(),
		mk("runner.registryMirror", kString, "", "Optional registry mirror for the runners' dockerd, e.g. http://10.213.0.1:5000.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.Run.RegistryMirror })
			}),
		mk("runner.registries", kStringList, "", "Registries whose pulls go through the registry cache (needs registryCache.enabled), e.g. docker.io,ghcr.io,quay.io. Others go direct. Image names decide the registry (busybox = docker.io). Empty/null: no registry cache for this profile.",
			func() (func(*Config, string) error, func(*Config) string) {
				return list(func(c *Config) *[]string { return &c.Run.Registries })
			}),
		mk("runner.namePrefix", kString, "", "Runner/container name prefix (default gha-<name>-). Used to find leftovers after restarts.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.Run.NamePrefix })
			}),
	}
}
