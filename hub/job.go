package hub

import (
	"fmt"
	"net/netip"
	"path"
	"strings"

	"github.com/bigbadbyte/runbox"
)

// Job is SandboxJob v1 (GHA-023 §9): the one document a frontend sends.
// Omitted fields mean "profile default". The `apply` tag says when a field
// takes effect: start (fixed once the sandbox exists) or live (may change on
// a running sandbox, UpdateLive). The JSON Schema carries it as
// x-sandbox-apply (Schema).
type Job struct {
	APIVersion string    `json:"apiVersion" apply:"start"` // "sandbox/v1"
	Kind       string    `json:"kind" apply:"start"`       // "SandboxJob"
	Mode       string    `json:"mode,omitempty" apply:"start"`
	Profile    string    `json:"profile" apply:"start"`
	Name       string    `json:"name,omitempty" apply:"start"`
	Pool       string    `json:"pool,omitempty" apply:"start"`
	Agent      Agent     `json:"agent,omitempty" apply:"start"`
	Start      StartPart `json:"start,omitempty" apply:"start"`
	Live       LivePart  `json:"live,omitempty" apply:"live"`
	Job        JobPart   `json:"job,omitempty" apply:"live"`
}

// The v1 constants.
const (
	APIVersion = "sandbox/v1"
	KindJob    = "SandboxJob"
	ModeAgent  = "agent"
	// ModeExec: the frontend runs processes in the sandbox (wisp). GHA-023 v1
	// reserves it; this module accepts it (proposed GHA-023 amendment, RFC 057).
	ModeExec = "exec"
)

// Agent is what runs inside in agent mode. Env is opaque to the hub: never
// logged and never used for decisions; it becomes the init's environment.
// How the contract is started (the init argv) is the profile's Prepare hook.
type Agent struct {
	Mount    string            `json:"mount,omitempty"`
	Contract string            `json:"contract,omitempty"` // e.g. github/v1; required in agent mode
	Env      map[string]string `json:"env,omitempty"`
}

// StartPart holds fields fixed once the sandbox exists.
type StartPart struct {
	Image     string     `json:"image,omitempty"`
	Runtime   string     `json:"runtime,omitempty"` // a backend name from the profile's allow-list
	Resources *Resources `json:"resources,omitempty"`
	Priority  *int       `json:"priority,omitempty"`
	Lifetime  *Lifetime  `json:"lifetime,omitempty"`
	// Service runs the image's own entrypoint and command (a service such
	// as a database) instead of the idle wait.
	Service bool `json:"service,omitempty"`
	// NetworkOf is the handle of another running sandbox of the same client
	// whose network this one joins: each reaches the other on 127.0.0.1.
	// It runs on that sandbox's backend, is not idle-swept and is removed
	// once that sandbox is gone. Hosts must be empty then.
	NetworkOf string `json:"networkOf,omitempty"`
	// Hosts are extra host name entries (/etc/hosts) inside the sandbox.
	Hosts []Host `json:"hosts,omitempty"`
	// Mounts bind-mount the profile's host volumes (Profile.Volumes) by name.
	Mounts []VolumeMount `json:"mounts,omitempty"`
	// ImageAuth pulls Image with these registry credentials. Like
	// Agent.Env it is opaque: never logged, never in Resolved.
	ImageAuth *ImageAuth `json:"imageAuth,omitempty"`
}

// ImageAuth are registry credentials for the job's image.
type ImageAuth struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// String never shows the password.
func (a ImageAuth) String() string { return sandbox.RegistryAuth(a).String() }

// GoString is String (%#v).
func (a ImageAuth) GoString() string { return a.String() }

// VolumeMount mounts the profile volume Volume at Path (absolute, clean,
// not /), read-only if asked or if the profile says so.
type VolumeMount struct {
	Volume   string `json:"volume"`
	Path     string `json:"path"`
	ReadOnly bool   `json:"readOnly,omitempty"`
}

// Host makes Name resolve to Addr (an IP address) inside the sandbox.
type Host struct {
	Name string `json:"name"`
	Addr string `json:"addr"`
}

// Resources a job may ask for, bounded by the profile.
type Resources struct {
	CPUs     float64 `json:"cpus,omitempty"`
	MemoryMB int64   `json:"memoryMB,omitempty"`
	DiskMB   int64   `json:"diskMB,omitempty"`
	Pids     int64   `json:"pids,omitempty"`
}

// Lifetime holds idle and max as Go durations ("10m", "2h"). In exec mode
// idle counts from the last exec.
type Lifetime struct {
	Idle string `json:"idle,omitempty"`
	Max  string `json:"max,omitempty"`
}

// LivePart holds fields that may change on a running sandbox.
type LivePart struct {
	Volumes []VolumeRef `json:"volumes,omitempty"`
	Metrics Metrics     `json:"metrics,omitempty"`
}

// Metrics holds the per-run metric labels (GHA-023 §9 live.metrics).
type Metrics struct {
	Labels map[string]string `json:"labels,omitempty"`
}

// VolumeRef asks for a per-job volume of a kind the profile allows, mounted
// at MountPath (absolute; empty = the frontend's default for the kind).
type VolumeRef struct {
	Kind      string `json:"kind"` // repo | workflow
	MountPath string `json:"mountPath,omitempty"`
}

// JobPart is the job's identity, set only by the frontend from its CI
// system's API, never from job-supplied configuration. `when:` conditions
// of override bounds read it.
type JobPart struct {
	Driver       string   `json:"driver,omitempty"`
	ID           string   `json:"id,omitempty"`
	Owner        string   `json:"owner,omitempty"`
	Repository   string   `json:"repository,omitempty"`
	WorkflowKey  []string `json:"workflowKey,omitempty"`
	RunID        string   `json:"runID,omitempty"`
	Event        string   `json:"event,omitempty"`
	Ref          string   `json:"ref,omitempty"`
	ProtectedRef bool     `json:"protectedRef,omitempty"`
	Fork         bool     `json:"fork,omitempty"`
}

// volumeKinds are the v1 volume kinds.
var volumeKinds = map[string]bool{"repo": true, "workflow": true}

// Validate checks the v1 shape (version, kind, mode, required fields, names,
// volume kinds), listing every violation. Bounds against a profile are
// Resolve's job.
func (j Job) Validate() error {
	var v violations
	if j.APIVersion != APIVersion {
		v.add("apiVersion: %q, want %q", j.APIVersion, APIVersion)
	}
	if j.Kind != KindJob {
		v.add("kind: %q, want %q", j.Kind, KindJob)
	}
	if j.Mode != "" && j.Mode != ModeAgent && j.Mode != ModeExec {
		v.add("mode: unknown %q (%s | %s)", j.Mode, ModeAgent, ModeExec)
	}
	if !validPart(j.Profile) {
		v.add("profile: %q must be 1-32 chars of [A-Za-z0-9_-]", j.Profile)
	}
	if j.Name != "" && !validName(j.Name) {
		v.add("name: %q must be 1-%d chars of [A-Za-z0-9_-]", j.Name, maxNameLen)
	}
	if j.Mode == ModeAgent && j.Agent.Contract == "" {
		v.add("agent.contract: required in agent mode")
	}
	j.Start.validate(&v)
	j.Live.validate(&v)
	return v.err()
}

func (s StartPart) validate(v *violations) {
	if _, _, ok := parseHandle(s.NetworkOf); s.NetworkOf != "" && !ok {
		v.add("start.networkOf: %q is not a sandbox handle", s.NetworkOf)
	}
	if s.NetworkOf != "" && len(s.Hosts) > 0 {
		v.add("start.hosts: not with start.networkOf (the shared network's sandbox has them)")
	}
	for i, h := range s.Hosts {
		if _, err := netip.ParseAddr(h.Addr); err != nil || !sandbox.ValidHostName(h.Name) {
			v.add("start.hosts[%d]: %q -> %q needs a host name and an IP address", i, h.Name, h.Addr)
		}
	}
	s.validateMounts(v)
}

// validateMounts checks start.mounts and start.imageAuth.
func (s StartPart) validateMounts(v *violations) {
	for i, m := range s.Mounts {
		if !validName(m.Volume) || !cleanHostPath(m.Path) {
			v.add("start.mounts[%d]: %q -> %q needs a volume name and an absolute, clean path other than /", i, m.Volume, m.Path)
		}
	}
	if a := s.ImageAuth; a != nil && (a.Username == "" || a.Password == "" || s.Image == "") {
		v.add("start.imageAuth: needs start.image, a username and a password")
	}
}

func (l LivePart) validate(v *violations) {
	for i, vol := range l.Volumes {
		if !volumeKinds[vol.Kind] {
			v.add("live.volumes[%d].kind: %q (repo | workflow)", i, vol.Kind)
		}
		if m := vol.MountPath; m != "" && (!path.IsAbs(m) || path.Clean(m) != m || m == "/") {
			v.add("live.volumes[%d].mountPath: %q (absolute, clean, not /)", i, m)
		}
	}
}

// maxNameLen keeps "<profile>.<name>" within the core's 64-char name limit.
const maxNameLen = 31

func validPart(s string) bool { return len(s) <= 32 && validChars(s) }

func validName(s string) bool { return len(s) <= maxNameLen && validChars(s) }

func validChars(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_'
		if !ok {
			return false
		}
	}
	return true
}

// violations collects every problem so a 422 can list them all.
type violations []string

func (v *violations) add(f string, a ...any) { *v = append(*v, fmt.Sprintf(f, a...)) }

func (v violations) err() error {
	if len(v) == 0 {
		return nil
	}
	return &InvalidJobError{Violations: append([]string(nil), v...)}
}

// InvalidJobError lists every violation of a job (HTTP 422). It wraps
// ErrInvalidJob.
type InvalidJobError struct {
	Violations []string
}

func (e *InvalidJobError) Error() string {
	return ErrInvalidJob.Error() + ": " + strings.Join(e.Violations, "; ")
}

// Unwrap makes errors.Is(err, ErrInvalidJob) true.
func (e *InvalidJobError) Unwrap() error { return ErrInvalidJob }
