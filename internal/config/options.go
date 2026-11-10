package config

import (
	"encoding/json"
	"flag"
	"fmt"
	"gopkg.in/yaml.v3"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Drivers lists the CI drivers this build supports (keep in sync with
// internal/driver/*; a test checks the registry matches).
var Drivers = []string{"github"}

func knownDriver(d string) bool {
	for _, x := range Drivers {
		if x == d {
			return true
		}
	}
	return false
}

// DefaultRunnerImage is the released runner image; the release workflow pins the
// tag via -ldflags "-X .../config.DefaultRunnerImage=...".
var DefaultRunnerImage = "ghcr.io/bigbadbyte/lib-devops/gha-runner:latest"

type kind int

// bound: the root value of a numeric option is an absolute limit for profiles.
type bound int

const (
	boundNone    bound = iota
	boundCeiling       // profile may only lower it (<= root)
	boundFloor         // profile may only raise it (>= root)
)

const (
	kString kind = iota
	kInt
	kNumber
	kStringList
	kDuration
	kBool
	kRules // registryCache.rules: list of objects (YAML/JSON)
)

// option is the single source of truth for one config key.
type option struct {
	key      string // dotted YAML path == CLI flag name, e.g. "app.clientID"
	kind     kind
	def      string // default in flag syntax ("" = none)
	desc     string
	enum     []string
	min      *float64
	max      *float64
	secret   bool  // never printed by -print-config
	rootOnly bool  // global: not overridable per aux profile
	bound    bound // how a profile value relates to the root value
	// zeroUnlimited: 0 means "no limit" (for ceilings: root 0 caps nothing)
	zeroUnlimited bool
	set           func(c *Config, v string) error
	get           func(c *Config) string
	example       string
}

func fptr(v float64) *float64 { return &v }

func str(p func(*Config) *string) (func(*Config, string) error, func(*Config) string) {
	return func(c *Config, v string) error { *p(c) = v; return nil }, func(c *Config) string { return *p(c) }
}

func integer(p func(*Config) *int) (func(*Config, string) error, func(*Config) string) {
	return func(c *Config, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil {
				return fmt.Errorf("not an integer: %q", v)
			}
			*p(c) = n
			return nil
		}, func(c *Config) string {
			return strconv.Itoa(*p(c))
		}
}

func int64v(p func(*Config) *int64) (func(*Config, string) error, func(*Config) string) {
	return func(c *Config, v string) error {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return fmt.Errorf("not an integer: %q", v)
			}
			*p(c) = n
			return nil
		}, func(c *Config) string {
			return strconv.FormatInt(*p(c), 10)
		}
}

func float(p func(*Config) *float64) (func(*Config, string) error, func(*Config) string) {
	return func(c *Config, v string) error {
			n, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return fmt.Errorf("not a number: %q", v)
			}
			*p(c) = n
			return nil
		}, func(c *Config) string {
			return strconv.FormatFloat(*p(c), 'f', -1, 64)
		}
}

func boolean(p func(*Config) *bool) (func(*Config, string) error, func(*Config) string) {
	return func(c *Config, v string) error {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return fmt.Errorf("not a boolean: %q", v)
			}
			*p(c) = b
			return nil
		}, func(c *Config) string {
			return strconv.FormatBool(*p(c))
		}
}

func dur(p func(*Config) *Duration) (func(*Config, string) error, func(*Config) string) {
	return func(c *Config, v string) error { return p(c).Set(v) }, func(c *Config) string { return p(c).String() }
}

// list: a flag value is comma-separated; "" clears the list.
func list(p func(*Config) *[]string) (func(*Config, string) error, func(*Config) string) {
	return func(c *Config, v string) error {
			out := []string{}
			for _, s := range strings.Split(v, ",") {
				if s = strings.TrimSpace(s); s != "" {
					out = append(out, s)
				}
			}
			*p(c) = out
			return nil
		}, func(c *Config) string {
			return strings.Join(*p(c), ",")
		}
}

func mk(key string, k kind, def, desc string, sg func() (func(*Config, string) error, func(*Config) string)) option {
	s, g := sg()
	return option{key: key, kind: k, def: def, desc: desc, set: s, get: g}
}

var options = buildOptions()

func buildOptions() []option {
	o := []option{
		mk("driver", kString, "github", "CI system this profile connects to. Each driver needs a matching runner image (contract label io.bbb.gha-scaleset.contract).",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.Driver })
			}),
		mk("url", kString, "", "GitHub org (or repo/enterprise) URL the scale set is registered at, e.g. https://github.com/bigbadbyte.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.URL })
			}),
		mk("name", kString, "bbb-ci", "Scale set name. Unique within the runner group; always announced as a label.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.Name })
			}),
		mk("labels", kStringList, "self-hosted,linux,x64", "Extra labels announced to GitHub besides the name. A job is routed here when ALL its runs-on labels are in this set (case-insensitive). Changing labels recreates the scale set on restart (only when it has no runners). CLI: comma-separated; empty string clears.",
			func() (func(*Config, string) error, func(*Config) string) {
				return list(func(c *Config) *[]string { return &c.Labels })
			}),
		mk("runnerGroup", kString, "default", "Runner group the scale set belongs to (controls which repos may use it).",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.RunnerGroup })
			}),
		mk("minRunners", kInt, "0", "Idle runners kept warm. Target = min(maxRunners, minRunners + assigned jobs). At the root this is the floor for every profile: an aux profile may raise its own minRunners but not go below the root's. The sum of all active profiles' minRunners must fit within the root maxRunners.",
			func() (func(*Config, string) error, func(*Config) string) {
				return integer(func(c *Config) *int { return &c.MinRunners })
			}),
		mk("maxRunners", kInt, "4", "Maximum concurrent runner containers. At the root this is the server-wide cap: all profiles together never run more than this. An aux profile may lower its own maxRunners but not exceed the root's.",
			func() (func(*Config, string) error, func(*Config) string) {
				return integer(func(c *Config) *int { return &c.MaxRunners })
			}),
		mk("app.clientID", kString, "", "GitHub App Client ID (Iv...) or numeric App ID. App needs Organization > Self-hosted runners: Read & write.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.App.ClientID })
			}),
		mk("app.installationID", kInt, "", "GitHub App installation ID (number in the installation settings URL).",
			func() (func(*Config, string) error, func(*Config) string) {
				return int64v(func(c *Config) *int64 { return &c.App.InstallationID })
			}),
		mk("app.privateKeyFile", kString, "", "Path to the GitHub App private key (PEM). Keep it root:root 0600.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.App.PrivateKeyFile })
			}),
		mk("app.privateKey", kString, "", "GitHub App private key inline (PEM text), instead of app.privateKeyFile; set exactly one. Prefer the file or env GHA_SCALESET_APP_PRIVATEKEY: inline keys end up in config backups, and on the CLI in the process list. Never printed by -print-config.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.App.PrivateKey })
			}),
		mk("token", kString, "", "Personal access token alternative to the GitHub App (not recommended). Prefer env GHA_SCALESET_TOKEN over the CLI.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.Token })
			}),
		mk("runner.image", kString, DefaultRunnerImage, "Runner container image. Must contain the actions runner, its own dockerd and the gha-entrypoint (see image/).",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.Run.Image })
			}),
		mk("runner.runtime", kString, "sysbox-runc", "Docker runtime for runner containers. sysbox-runc gives each runner its own unprivileged dockerd.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.Run.Runtime })
			}),
		mk("runner.network", kString, "gha-ci", "Docker network runners attach to. Adopted if it exists, else created (first free /24 in 10.213.0.0/16); the daemon firewalls it at start (internet + DNS only; exceptions: network.allow).",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.Run.Network })
			}),
		mk("runner.resources.max.cpus", kNumber, "4", "CPU limit per runner (cores, fractional allowed; CFS quota). 0 = unlimited.",
			func() (func(*Config, string) error, func(*Config) string) {
				return float(func(c *Config) *float64 { return &c.Run.Resources.Max.CPUs })
			}),
		mk("runner.resources.max.memoryMB", kInt, "10240", "Memory limit per runner in MiB (memory.max, no extra swap).",
			func() (func(*Config, string) error, func(*Config) string) {
				return int64v(func(c *Config) *int64 { return &c.Run.Resources.Max.MemoryMB })
			}),
		mk("runner.resources.max.pids", kInt, "16384", "Max processes per runner container.",
			func() (func(*Config, string) error, func(*Config) string) {
				return int64v(func(c *Config) *int64 { return &c.Run.Resources.Max.Pids })
			}),
		mk("runner.resources.max.diskMB", kInt, "0", "Hard cap on each runner's own disk (its writable layer and its /var/lib/docker): an ext4 image of exactly this size, created at runner start and removed with it. 0 = no cap (shares the host disk).",
			func() (func(*Config, string) error, func(*Config) string) {
				return int64v(func(c *Config) *int64 { return &c.Run.Resources.Max.DiskMB })
			}),
		mk("runner.resources.max.ioReadMBps", kInt, "0", "Per-runner read bandwidth limit in MB/s on the disk holding its data (cgroup io.max). 0 = unlimited.",
			func() (func(*Config, string) error, func(*Config) string) {
				return int64v(func(c *Config) *int64 { return &c.Run.Resources.Max.IOReadMBps })
			}),
		mk("runner.resources.max.ioWriteMBps", kInt, "0", "Per-runner write bandwidth limit in MB/s (cgroup io.max). 0 = unlimited.",
			func() (func(*Config, string) error, func(*Config) string) {
				return int64v(func(c *Config) *int64 { return &c.Run.Resources.Max.IOWriteMBps })
			}),
		mk("runner.resources.max.ioReadIOPS", kInt, "0", "Per-runner read operations per second limit (cgroup io.max riops). 0 = unlimited.",
			func() (func(*Config, string) error, func(*Config) string) {
				return int64v(func(c *Config) *int64 { return &c.Run.Resources.Max.IOReadIOPS })
			}),
		mk("runner.resources.max.ioWriteIOPS", kInt, "0", "Per-runner write operations per second limit (cgroup io.max wiops). 0 = unlimited.",
			func() (func(*Config, string) error, func(*Config) string) {
				return int64v(func(c *Config) *int64 { return &c.Run.Resources.Max.IOWriteIOPS })
			}),
		mk("runner.resources.min.cpus", kNumber, "0", "Guaranteed CPUs per runner: booked against host.capacity - host.reserve before a runner starts (no room = the job stays queued at GitHub), and the runner's CPU share under contention (cpu.weight; also its io.weight). Idle CPU stays usable by anyone. 0 = no guarantee, not booked.",
			func() (func(*Config, string) error, func(*Config) string) {
				return float(func(c *Config) *float64 { return &c.Run.Resources.Min.CPUs })
			}),
		mk("runner.resources.min.memoryMB", kInt, "0", "Guaranteed memory per runner in MiB: booked like min.cpus (plus a check of MemAvailable) and protected from reclaim (memory.low; runners then run in gha-runners.slice). <= max.memoryMB. 0 = no guarantee.",
			func() (func(*Config, string) error, func(*Config) string) {
				return int64v(func(c *Config) *int64 { return &c.Run.Resources.Min.MemoryMB })
			}),
		mk("runner.resources.min.diskMB", kInt, "0", "Guaranteed disk per runner in MiB, booked against the host's free disk. Needs max.diskMB (the cap) >= it. 0 = no guarantee.",
			func() (func(*Config, string) error, func(*Config) string) {
				return int64v(func(c *Config) *int64 { return &c.Run.Resources.Min.DiskMB })
			}),
		mk("runner.resources.maxWait", kDuration, "0s", "A runner waiting longer than this for room (its min) logs a warning and counts in gha_scaleset_admission_overdue_total; it keeps waiting (nothing is evicted). 0 = never warn.",
			func() (func(*Config, string) error, func(*Config) string) {
				return dur(func(c *Config) *Duration { return &c.Run.Resources.MaxWait })
			}),
		mk("runner.priority", kInt, "0", "When several profiles wait for room, higher priority gets it first (ties: first come first served). While one waits, other profiles only start runners that leave it its room.",
			func() (func(*Config, string) error, func(*Config) string) {
				return integer(func(c *Config) *int { return &c.Run.Priority })
			}),
		mk("host.capacity.cpus", kNumber, "0", "CPUs the server has for runner mins (cores). 0 = detected (online CPUs).",
			func() (func(*Config, string) error, func(*Config) string) {
				return float(func(c *Config) *float64 { return &c.Host.Capacity.CPUs })
			}),
		mk("host.capacity.memoryMB", kInt, "0", "Memory the server has in MiB. 0 = detected (MemTotal).",
			func() (func(*Config, string) error, func(*Config) string) {
				return int64v(func(c *Config) *int64 { return &c.Host.Capacity.MemoryMB })
			}),
		mk("host.capacity.diskMB", kInt, "0", "Disk in MiB for runner disks. 0 = detected (free space of the runner disk's filesystem at start).",
			func() (func(*Config, string) error, func(*Config) string) {
				return int64v(func(c *Config) *int64 { return &c.Host.Capacity.DiskMB })
			}),
		mk("host.reserve.cpus", kNumber, "0", "CPUs never booked for runners (OS, other services on the host).",
			func() (func(*Config, string) error, func(*Config) string) {
				return float(func(c *Config) *float64 { return &c.Host.Reserve.CPUs })
			}),
		mk("host.reserve.memoryMB", kInt, "0", "Memory in MiB never booked for runners.",
			func() (func(*Config, string) error, func(*Config) string) {
				return int64v(func(c *Config) *int64 { return &c.Host.Reserve.MemoryMB })
			}),
		mk("host.reserve.diskMB", kInt, "0", "Disk in MiB never booked for runners.",
			func() (func(*Config, string) error, func(*Config) string) {
				return int64v(func(c *Config) *int64 { return &c.Host.Reserve.DiskMB })
			}),
		mk("limits.cpus", kNumber, "0", "Total CPUs all runners may use together (root: server-wide slice gha-runners.slice; profile: its own sub-slice, may only lower the root's). 0 = no cap.",
			func() (func(*Config, string) error, func(*Config) string) {
				return float(func(c *Config) *float64 { return &c.Limits.CPUs })
			}),
		mk("limits.memoryMB", kInt, "0", "Total memory in MB all runners may use together (root: server-wide; profile: its own, may only lower). 0 = no cap.",
			func() (func(*Config, string) error, func(*Config) string) {
				return int64v(func(c *Config) *int64 { return &c.Limits.MemoryMB })
			}),
		mk("user", kString, "", "After the root setup phase (network, firewall, directories, disk images, slices), run as this user, keeping only the capabilities per-job volumes need (none without them). The user needs Docker access (docker group). \"\" = stay root.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.User })
			}),
		mk("network.allow", kStringList, "", "Private destinations runners may reach despite the firewall: <ip|cidr>[:<port>[/tcp|/udp]] (no port = all ports, default tcp). Hostnames not accepted. Everything else about the network (subnet, bridge IP, bridge, DNS) is detected.",
			func() (func(*Config, string) error, func(*Config) string) {
				return list(func(c *Config) *[]string { return &c.Network.Allow })
			}),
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
			}),
		mk("runner.idleTimeout", kDuration, "30m", "Runners that never get a job are recycled after this long (above minRunners).",
			func() (func(*Config, string) error, func(*Config) string) {
				return dur(func(c *Config) *Duration { return &c.Run.IdleTimeout })
			}),
		mk("runner.namePrefix", kString, "", "Runner/container name prefix (default gha-<name>-). Used to find leftovers after restarts.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.Run.NamePrefix })
			}),
		mk("metrics.listen", kString, "", "Address for the Prometheus endpoint (/metrics, plus /healthz and /readyz), e.g. 127.0.0.1:9464. Empty disables. Binding a public address exposes runner/job counts per profile; prefer localhost or a firewalled port.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.Metrics.Listen })
			}),
		mk("metrics.runLabels", kBool, "false", "Add workflow_run_id, job_id and event to every gha_scaleset_runner_* and runner_container_* series, so no join with gha_scaleset_runner_job_info is needed. No extra series in the daemon (a runner runs one job), but it changes the label set of all runner series (recording rules and dashboards matching exact label sets) and an idle runner's series restart when it picks up its job (rfc GHA-013).",
			func() (func(*Config, string) error, func(*Config) string) {
				return boolean(func(c *Config) *bool { return &c.Metrics.RunLabels })
			}),
		mk("metrics.exemplars", kBool, "true", "Attach an exemplar {workflow_run_id, runner, event} to every observation of the job histograms (gha_scaleset_job_*, job_container_*, job_duration/queue, runner_startup/prep): which run is behind a bucket, no extra series. Served in the OpenMetrics format when the scraper asks for it (Prometheus stores them with --enable-feature=exemplar-storage, others ignore them). false: plain text format only, as before 0.10.0. Note: OpenMetrics writes le=\"16.0\" where text has le=\"16\"; Prometheus stores what it gets, so its _bucket series start anew once (histogram_quantile / sum by (le) unaffected).",
			func() (func(*Config, string) error, func(*Config) string) {
				return boolean(func(c *Config) *bool { return &c.Metrics.Exemplars })
			}),
		mk("metrics.nativeHistograms", kBool, "false", "Also expose every histogram as a Prometheus native histogram (sparse buckets, ~9% wide), in the protobuf format only. The classic _bucket/_sum/_count series stay as they are, so text scrapers (vmagent, Vector, curl) see no change. Prometheus 3.8+: scrape_native_histograms: true in the scrape config (2.40-3.7: --enable-feature=native-histograms); keep the classic series with always_scrape_classic_histograms: true.",
			func() (func(*Config, string) error, func(*Config) string) {
				return boolean(func(c *Config) *bool { return &c.Metrics.NativeHistograms })
			}),
		mk("metrics.perRun.enabled", kBool, "false", "Also export the per-job histograms per workflow run: gha_scaleset_run_job_* (and run_job_container_*) with workflow_run_id and event labels, next to the unchanged gha_scaleset_job_* ones. High cardinality: ~85 series per job (~2 KiB daemon memory, ~18 KiB of /metrics); Prometheus keeps scraped series for its own retention regardless of metrics.perRun.ttl. Off by default (rfc GHA-013).",
			func() (func(*Config, string) error, func(*Config) string) {
				return boolean(func(c *Config) *bool { return &c.Metrics.PerRun.Enabled })
			}),
		mk("metrics.perRun.ttl", kDuration, "24h", "How long a job's per-run series stay exported after the job ended (daemon memory and scrape size only). Kept across daemon restarts.",
			func() (func(*Config, string) error, func(*Config) string) {
				return dur(func(c *Config) *Duration { return &c.Metrics.PerRun.TTL })
			}),
		mk("metrics.perRun.maxRuns", kInt, "2000", "Safety cap on workflow runs kept in the per-run histograms; the oldest (by last finished job) are dropped first, with a log line.",
			func() (func(*Config, string) error, func(*Config) string) {
				return integer(func(c *Config) *int { return &c.Metrics.PerRun.MaxRuns })
			}),
		mk("registryCache.enabled", kBool, "false", "Run pulls of runner.registries through the registry cache (gha-scaleset registry-cache, own service). Caches public and private images; a runner gets cached content only after the upstream registry accepted that runner's own credentials (rfc GHA-006).",
			func() (func(*Config, string) error, func(*Config) string) {
				return boolean(func(c *Config) *bool { return &c.RegistryCache.Enabled })
			}),
		mk("registryCache.listen", kString, "10.213.0.1:5500", "Address the registry cache listens on and runners reach (the runner network's gateway IP; opened in the runner firewall).",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.RegistryCache.Listen })
			}),
		mk("registryCache.control", kString, "/run/gha-registry-cache/control.sock", "Unix socket between daemon and registry cache (runner registration). Never exposed to runners.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.RegistryCache.Control })
			}),
		mk("registryCache.dir", kString, "/srv/gha/registry-cache", "Cache directory (owned by the registry cache user).",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.RegistryCache.Dir })
			}),
		mk("registryCache.storage.limit", kString, "", "Cache size limit, e.g. 50GiB, 512MiB; required with cap: hard (the disk image is exactly this size). Empty (cap: soft or image: none only): min(50 GiB, 30% of the filesystem, 50% of its free space at first start); the decision is logged.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.RegistryCache.Storage.Limit })
			}),
		mk("registryCache.storage.cap", kString, "hard", "hard: the cache lives on an ext4 image of exactly the limit (storage.image, default <dir>.img), so it can never use more disk; it also never stores beyond the limit (full = images pass through uncached). soft: plain directory, the sweeper enforces the limit.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.RegistryCache.Storage.Cap })
			}),
		mk("registryCache.storage.preallocate", kBool, "false", "With the disk image (cap: hard): reserve the whole limit on disk up front (fallocate) instead of a sparse file.",
			func() (func(*Config, string) error, func(*Config) string) {
				return boolean(func(c *Config) *bool { return &c.RegistryCache.Storage.Preallocate })
			}),
		mk("registryCache.storage.image", kString, "", "With cap: hard, the ext4 image file holding the cache, loop-mounted at registryCache.dir on the host by gha-registry-cache-storage.service (gha-scaleset registry-cache-storage, root) before the cache starts. Empty: <dir>.img. \"none\": plain directory (the limit is then only enforced by the cache itself, not by the filesystem). Grows online when the limit grows; shrinking is refused.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.RegistryCache.Storage.Image })
			}),
		mk("registryCache.eviction.strategy", kString, "lru", "What to evict above highWater: lru (least recently used), oldest (first stored), ttl (only entries older than maxAge).",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.RegistryCache.Eviction.Strategy })
			}),
		mk("registryCache.eviction.highWater", kInt, "90", "Sweep when the cache exceeds this percent of the limit.",
			func() (func(*Config, string) error, func(*Config) string) {
				return integer(func(c *Config) *int { return &c.RegistryCache.Eviction.HighWater })
			}),
		mk("registryCache.eviction.lowWater", kInt, "80", "Sweep down to this percent of the limit.",
			func() (func(*Config, string) error, func(*Config) string) {
				return integer(func(c *Config) *int { return &c.RegistryCache.Eviction.LowWater })
			}),
		mk("registryCache.eviction.sweepInterval", kDuration, "5m", "How often the sweeper runs.",
			func() (func(*Config, string) error, func(*Config) string) {
				return dur(func(c *Config) *Duration { return &c.RegistryCache.Eviction.SweepInterval })
			}),
		mk("registryCache.eviction.maxAge", kDuration, "720h", "ttl strategy: entries older than this are evicted. Any strategy: layers no cached image refers to are removed after this long unused.",
			func() (func(*Config, string) error, func(*Config) string) {
				return dur(func(c *Config) *Duration { return &c.RegistryCache.Eviction.MaxAge })
			}),
		mk("registryCache.eviction.exclude", kStringList, "", "Regexes on <registry>/<repository> never evicted, e.g. ^docker\\.io/library/(alpine|busybox)$.",
			func() (func(*Config, string) error, func(*Config) string) {
				return list(func(c *Config) *[]string { return &c.RegistryCache.Eviction.Exclude })
			}),
		mk("registryCache.staleOnError", kBool, "true", "Keep jobs running while a registry is unreachable: serve cached images (public ones to any runner, private ones only to a runner that pulled them before). Never on 401/403/404.",
			func() (func(*Config, string) error, func(*Config) string) {
				return boolean(func(c *Config) *bool { return &c.RegistryCache.StaleOnError })
			}),
		mk("registryCache.staleMaxAge", kDuration, "168h", "With staleOnError: serve a cached image only if its last successful upstream check is newer than this.",
			func() (func(*Config, string) error, func(*Config) string) {
				return dur(func(c *Config) *Duration { return &c.RegistryCache.StaleMaxAge })
			}),
		mk("registryCache.rules", kRules, "", "Per-image rules (rfc GHA-010), first match on <registry>/<repo> wins; each overrides eviction.maxAge or sets eviction.pin, staleOnError, staleMaxAge, upstreamTimeout, or cache: false for matching images. YAML list in the file; on the CLI/env as JSON, e.g. --registryCache.rules='[{\"match\":\"^docker\\\\.io/\",\"eviction\":{\"maxAge\":\"7d\"}}]'.",
			func() (func(*Config, string) error, func(*Config) string) {
				return func(c *Config, v string) error {
						var rs []CacheRule
						if strings.TrimSpace(v) != "" {
							dec := yaml.NewDecoder(strings.NewReader(v))
							dec.KnownFields(true)
							if err := dec.Decode(&rs); err != nil {
								return fmt.Errorf("registryCache.rules: %w", err)
							}
						}
						c.RegistryCache.Rules = rs
						return nil
					}, func(c *Config) string {
						if len(c.RegistryCache.Rules) == 0 {
							return ""
						}
						b, _ := json.Marshal(c.RegistryCache.Rules)
						return string(b)
					}
			}),
		mk("registryCache.upstreamTimeout", kDuration, "30s", "Timeout for manifest requests to upstream registries (blob transfers: 30m).",
			func() (func(*Config, string) error, func(*Config) string) {
				return dur(func(c *Config) *Duration { return &c.RegistryCache.UpstreamTimeout })
			}),
		mk("logLevel", kString, "info", "Log level.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.LogLevel })
			}),
		mk("logFormat", kString, "text", "Log format.",
			func() (func(*Config, string) error, func(*Config) string) {
				return str(func(c *Config) *string { return &c.LogFormat })
			}),
	}
	for i := range o {
		if strings.HasPrefix(o[i].key, "registryCache.") {
			o[i].rootOnly = true // one registry cache per host
		}
		switch o[i].key {
		case "driver":
			o[i].enum = Drivers
		case "metrics.listen", "metrics.perRun.enabled", "metrics.perRun.ttl", "metrics.runLabels", "metrics.exemplars", "metrics.nativeHistograms", "user", "network.allow":
			o[i].rootOnly = true
		case "metrics.perRun.maxRuns":
			o[i].min = fptr(1)
			o[i].rootOnly = true
		case "runner.resources.max.diskMB", "runner.resources.max.ioReadMBps", "runner.resources.max.ioWriteMBps",
			"runner.resources.max.ioReadIOPS", "runner.resources.max.ioWriteIOPS", "limits.cpus", "limits.memoryMB":
			o[i].min = fptr(0)
			o[i].bound = boundCeiling
			o[i].zeroUnlimited = true
		case "runner.resources.min.cpus", "runner.resources.min.memoryMB", "runner.resources.min.diskMB":
			o[i].min = fptr(0)
		case "host.capacity.cpus", "host.capacity.memoryMB", "host.capacity.diskMB",
			"host.reserve.cpus", "host.reserve.memoryMB", "host.reserve.diskMB":
			o[i].min = fptr(0)
			o[i].rootOnly = true
		case "registryCache.storage.cap":
			o[i].enum = []string{"hard", "soft"}
			o[i].rootOnly = true
		case "registryCache.eviction.strategy":
			o[i].enum = []string{"lru", "oldest", "ttl"}
			o[i].rootOnly = true
		case "registryCache.eviction.highWater", "registryCache.eviction.lowWater":
			o[i].min = fptr(1)
			o[i].rootOnly = true
		case "logLevel":
			o[i].enum = []string{"debug", "info", "warn", "error"}
			o[i].rootOnly = true
		case "logFormat":
			o[i].enum = []string{"text", "json"}
			o[i].rootOnly = true
		case "minRunners":
			o[i].min = fptr(0)
			o[i].bound = boundFloor
		case "runner.resources.max.pids", "runner.resources.max.cpus":
			o[i].min = fptr(0)
			o[i].bound = boundCeiling
			o[i].zeroUnlimited = true
		case "maxRunners":
			o[i].min = fptr(1)
			o[i].bound = boundCeiling
		case "runner.resources.max.memoryMB":
			o[i].min = fptr(512)
			o[i].bound = boundCeiling
		case "runner.maxLifetime", "runner.idleTimeout":
			o[i].bound = boundCeiling
		case "runner.runtime", "runner.network":
			// Isolation boundary: a profile must not swap sysbox-runc for runc
			// or join another network (bypassing the firewall).
			o[i].rootOnly = true
		case "token", "app.privateKey":
			o[i].secret = true
		}
	}
	return o
}

// flagValue adapts an option to flag.Value; it records which flags were set so
// only explicit flags override the file.
type flagValue struct {
	o   option
	raw *string
	hit *bool
}

func (f flagValue) String() string { return "" }
func (f flagValue) Set(v string) error {
	*f.raw, *f.hit = v, true
	return nil
}

// Flags registers one --<dotted.key> flag per option on fs and returns an
// apply function that overlays only the flags actually given onto a Config.
func Flags(fs *flag.FlagSet) func(c *Config) error {
	type reg struct {
		o   option
		raw string
		hit bool
	}
	regs := make([]*reg, len(options))
	for i, o := range options {
		r := &reg{o: o}
		regs[i] = r
		usage := o.desc
		if o.def != "" {
			usage += fmt.Sprintf(" (default %q)", o.def)
		}
		if len(o.enum) > 0 {
			usage += " [" + strings.Join(o.enum, "|") + "]"
		}
		usage += " " + o.profileRule()
		fs.Var(flagValue{o: o, raw: &r.raw, hit: &r.hit}, o.key, usage)
	}
	return func(c *Config) error {
		for _, r := range regs {
			if !r.hit {
				continue
			}
			if err := r.o.set(c, r.raw); err != nil {
				return fmt.Errorf("--%s: %w", r.o.key, err)
			}
		}
		return nil
	}
}

// ApplyEnv overlays GHA_SCALESET_<KEY> environment variables (dots -> "_",
// upper-case, e.g. GHA_SCALESET_APP_CLIENTID). Lets secrets like the token stay
// out of argv. Precedence: defaults < file < env < flags.
func ApplyEnv(c *Config, getenv func(string) (string, bool)) error {
	getenv = deprecatedEnv(getenv)
	// Exact names only, so GHA_SCALESET_AUX_* (see AuxEnv) never matches here.
	for _, o := range options {
		if strings.HasPrefix(o.key, "volumes.") {
			continue
		}
		if v, ok := getenv(EnvName(o.key)); ok {
			if err := o.set(c, v); err != nil {
				return fmt.Errorf("%s: %w", EnvName(o.key), err)
			}
		}
	}
	return nil
}

// EnvName returns the environment variable for a dotted key.
func EnvName(key string) string { return "GHA_SCALESET_" + envSuffix(key) }

func envSuffix(key string) string { return strings.ToUpper(strings.ReplaceAll(key, ".", "_")) }

func optionByKey(key string) (option, bool) {
	for _, o := range options {
		if o.key == key {
			return o, true
		}
	}
	return option{}, false
}

// profileRule is the short per-option tag shown in flag help and the schema.
func (o option) profileRule() string {
	switch {
	case o.rootOnly:
		return "{global: root only}"
	case o.bound == boundCeiling:
		return "{profile: may only lower root value}"
	case o.bound == boundFloor:
		return "{profile: may only raise root value}"
	}
	return "{profile: free override}"
}

// ProfileRulesHelp explains, per option, how aux profiles relate to the root.
// Generated from the option table, so help text cannot drift from enforcement.
func ProfileRulesHelp() string {
	var global, ceil, floor, free []string
	for _, o := range options {
		switch {
		case o.rootOnly:
			global = append(global, o.key)
		case o.bound == boundCeiling:
			ceil = append(ceil, o.key)
		case o.bound == boundFloor:
			floor = append(floor, o.key)
		default:
			free = append(free, o.key)
		}
	}
	wrap := func(keys []string) string {
		var b strings.Builder
		line := "      "
		for i, k := range keys {
			if i < len(keys)-1 {
				k += ","
			}
			if len(line)+len(k)+1 > 100 {
				b.WriteString(line + "\n")
				line = "      "
			}
			line += " " + k
		}
		return b.String() + line + "\n"
	}
	var b strings.Builder
	b.WriteString(`Profiles (one daemon, several GitHub orgs/repos/clients):
  The root of the config is the "default" profile (active only when it has a url).
  aux.<name> adds a profile: its own scale set + listener, with values overriding
  the root for that profile only:
    file:  aux: {gloss: {url: https://github.com/gloss, app: {installationID: 2}}}
    flag:  --aux.gloss.app.installationID 2
    env:   GHA_SCALESET_AUX_GLOSS_APP_INSTALLATIONID=2
  Per profile: root (defaults < file < env < flags) < aux file < aux env < aux flags.

  How each option relates to the root:

    GLOBAL - set at the root only; a profile may not set it:
`)
	b.WriteString(wrap(global))
	b.WriteString(`
    CAPPED BY ROOT (ceiling) - a profile inherits the root value and may only LOWER it:
`)
	b.WriteString(wrap(ceil))
	b.WriteString(`      maxRunners is also a server-wide cap: all profiles together never run more
      than the root maxRunners at once (extra jobs stay queued in GitHub).

    RAISED FROM ROOT (floor) - a profile inherits the root value and may only RAISE it:
`)
	b.WriteString(wrap(floor))
	b.WriteString(`      The sum of all active profiles' minRunners must fit within the root maxRunners.

    UP TO EACH PROFILE - inherited from the root, freely overridable:
`)
	b.WriteString(wrap(free))
	b.WriteString(`       volumes.<name>.* (all fields of every volume, and new volumes; see "Volumes")
      Exceptions: runner.namePrefix is never inherited (default gha-<profile>-);
      two profiles may not register the same scale set (url + runnerGroup + name);
      profiles of different GitHub owners may not share a volumes.*.hostPath
      (repo and workflow volumes are already split per owner/repo, so they may be shared).
`)
	return b.String()
}

// numeric returns an option's value as a comparable number (durations in ns).
func (o option) numeric(c *Config) (float64, bool) {
	v := o.get(c)
	if o.kind == kDuration {
		d, err := time.ParseDuration(v)
		return float64(d), err == nil
	}
	f, err := strconv.ParseFloat(v, 64)
	return f, err == nil
}

// Dump renders the resolved config: global keys, then every key of every
// active profile as "[profile]" sections (secrets masked).
func Dump(r *Resolved) string {
	var b strings.Builder
	fmt.Fprintf(&b, "global.minRunners=%d\nglobal.maxRunners=%d\n", r.GlobalMin, r.GlobalMax)
	// global (root-only) keys, from the resolved root
	if r.rootCfg != nil {
		for _, o := range options {
			if !o.rootOnly {
				continue
			}
			v := o.get(r.rootCfg)
			if o.secret && v != "" {
				v = "***"
			}
			fmt.Fprintf(&b, "%s=%s\n", o.key, v)
		}
	} else {
		fmt.Fprintf(&b, "logLevel=%s\nlogFormat=%s\nmetrics.listen=%s\nmetrics.perRun.enabled=%t\n", r.LogLevel, r.LogFormat, r.MetricsListen, r.Metrics.PerRun.Enabled)
	}
	for _, p := range r.Profiles {
		fmt.Fprintf(&b, "\n[%s]\n", p.ID)
		for _, o := range options {
			if o.rootOnly {
				continue
			}
			v := o.get(p.Config)
			if o.secret && v != "" {
				v = "***"
			}
			fmt.Fprintf(&b, "%s=%s\n", o.key, v)
		}
		names := make([]string, 0, len(p.Volumes))
		for n := range p.Volumes {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			x := p.Volumes[n]
			fmt.Fprintf(&b, "volumes.%s.hostPath=%s\nvolumes.%s.mountPath=%s\nvolumes.%s.mode=%s\nvolumes.%s.unsafe=%t\n",
				n, x.HostPath, n, x.MountPath, n, x.Mode, n, x.Unsafe)
		}
	}
	return b.String()
}
