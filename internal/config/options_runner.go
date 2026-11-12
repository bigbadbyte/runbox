package config

import "github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime"

// runnerOptions: options for the runner container (image, isolation, registries, lifetimes).
func runnerOptions() []option {
	return []option{
		mk("runner.image", kString, DefaultRunnerImage, "Runner container image. Must contain the actions runner, its own dockerd and the gha-entrypoint (see image/).",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.Run.Image })
			}),
		mk("runner.runtime", kString, "sysbox-runc", "Runtime runners run under (rfc GHA-017). sysbox-runc (default): unprivileged container with its own dockerd and a user namespace. runc: confined container without a user namespace (nested namespaces such as bwrap work; no host devices, read-only /sys). host: process tree on the host in a copy-on-write sandbox, as a systemd service (the daemon must stay root: no user:). runc and host protect the host from accidents, not from a job escaping on purpose: trusted jobs only. Per profile; must be listed in the root runner.allowedRuntimes. See -h \"Runtimes\".",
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
		mk("runner.maxLifetime", kDuration, "6h", "Hard cap on a runner container's lifetime (Go duration).",
			func() (func(*Config, string) error, func(*Config) string) {
				return dur(func(c *Config) *Duration { return &c.Run.MaxLifetime })
			}).ceiling(),
		mk("runner.idleTimeout", kDuration, "30m", "Runners that never get a job are recycled after this long (above minRunners).",
			func() (func(*Config, string) error, func(*Config) string) {
				return dur(func(c *Config) *Duration { return &c.Run.IdleTimeout })
			}).ceiling(),
		mk("runner.namePrefix", kString, "", "Runner/container name prefix (default gha-<name>-). Used to find leftovers after restarts.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.Run.NamePrefix })
			}),
	}
}
