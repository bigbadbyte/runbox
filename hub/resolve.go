package hub

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bigbadbyte/runbox"
)

// Resolved is a job after the profile's defaults and the allowed overrides
// are applied (GHA-023 §2: POST answers 201 {handle, resolved}). Agent.Env is
// not part of it.
type Resolved struct {
	Profile    string            `json:"profile"`
	Mode       string            `json:"mode"`
	Name       string            `json:"name"`
	Pool       string            `json:"pool,omitempty"`
	Backend    string            `json:"backend"`
	Image      string            `json:"image,omitempty"`
	AgentMount string            `json:"agentMount,omitempty"`
	Resources  Resources         `json:"resources"`
	Priority   int               `json:"priority"`
	Idle       time.Duration     `json:"idle,omitempty"`
	Max        time.Duration     `json:"max,omitempty"`
	Volumes    []VolumeRef       `json:"volumes,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	Job        JobPart           `json:"job"`
	Service    bool              `json:"service,omitempty"`
	NetworkOf  Handle            `json:"networkOf,omitempty"`
	Hosts      []Host            `json:"hosts,omitempty"`
	Mounts     []sandbox.Mount   `json:"mounts,omitempty"`
	// backends is the allow-list Select uses (narrowed by start.runtime).
	backends []string
}

// Resolve applies profile p (named name) to job j. Every field the job sets
// that differs from the profile default must be overridable and inside its
// bound; otherwise it is a violation. All violations are listed; nothing
// is clamped.
func Resolve(name string, p Profile, j Job) (Resolved, error) {
	r := resolver{name: name, p: p, facts: j.Job}
	if err := j.Validate(); err != nil {
		return Resolved{}, err
	}
	out := Resolved{
		Profile: name, Name: j.Name, Pool: j.Pool, AgentMount: j.Agent.Mount, Job: j.Job,
		Mode: p.mode(), Backend: "", backends: p.Backends,
	}
	if j.Mode != "" && j.Mode != out.Mode {
		r.v.add("mode: %q, profile %q runs %q", j.Mode, name, out.Mode)
	}
	r.start(j.Start, &out)
	out.Volumes, out.Labels = r.live(j.Live)
	if err := r.v.err(); err != nil {
		return Resolved{}, err
	}
	return out, nil
}

type resolver struct {
	name  string
	p     Profile
	facts JobPart
	v     violations
}

func (r *resolver) start(s StartPart, out *Resolved) {
	out.Image = r.choice(keyImage, s.Image, r.p.Image)
	if rt := r.choice(keyRuntime, s.Runtime, ""); rt != "" {
		out.backends = []string{rt}
	}
	res := Resources{}
	if s.Resources != nil {
		res = *s.Resources
	}
	def := r.p.Resources
	out.Resources = Resources{
		CPUs:     r.number(keyCPUs, res.CPUs, def.CPUs),
		MemoryMB: int64(r.number(keyMemoryMB, float64(res.MemoryMB), float64(def.MemoryMB))),
		Pids:     int64(r.number(keyPids, float64(res.Pids), float64(def.Pids))),
	}
	if res.DiskMB != 0 {
		r.v.add("resources.diskMB: not supported by this host yet")
	}
	out.Priority = r.p.Priority
	if s.Priority != nil {
		out.Priority = int(r.number(keyPriority, float64(*s.Priority), float64(r.p.Priority)))
	}
	lt := Lifetime{}
	if s.Lifetime != nil {
		lt = *s.Lifetime
	}
	out.Idle = r.duration(keyIdle, lt.Idle, r.p.Idle)
	out.Max = r.duration(keyMax, lt.Max, r.p.Max)
	out.Service, out.NetworkOf, out.Hosts = s.Service, Handle(s.NetworkOf), s.Hosts
	out.Mounts = r.mounts(s.Mounts)
}

// mounts turns start.mounts into bind mounts of the profile's volumes.
func (r *resolver) mounts(ms []VolumeMount) []sandbox.Mount {
	var out []sandbox.Mount
	for i, m := range ms {
		hv, ok := r.p.Volumes[m.Volume]
		if !ok {
			r.v.add("start.mounts[%d].volume: %q is not a volume of profile %q (%v)", i, m.Volume, r.name, sortedKeys(r.p.Volumes))
			continue
		}
		if t := overlap(m.Path, r.p.Mounts, out); t != "" {
			r.v.add("start.mounts[%d].path: %q overlaps the mount at %q", i, m.Path, t)
			continue
		}
		out = append(out, sandbox.Mount{Source: hv.Path, Target: m.Path, ReadOnly: m.ReadOnly || hv.ReadOnly})
	}
	return out
}

// overlap is the target of a mount in lists that p equals, is inside or
// contains, or "".
func overlap(p string, lists ...[]sandbox.Mount) string {
	for _, ms := range lists {
		for _, m := range ms {
			if inside(p, m.Target) || inside(m.Target, p) {
				return m.Target
			}
		}
	}
	return ""
}

func inside(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

// live checks the live part: volume kinds and label keys must be allowed.
func (r *resolver) live(l LivePart) ([]VolumeRef, map[string]string) {
	if len(l.Volumes) > 0 {
		if b, ok := r.allowed(keyVolumes); ok {
			for i, vol := range l.Volumes {
				if !contains(b.Allow, vol.Kind) {
					r.v.add("live.volumes[%d].kind: %q not allowed (%v)", i, vol.Kind, b.Allow)
				}
			}
		}
	}
	if labels := l.Metrics.Labels; len(labels) > 0 {
		if b, ok := r.allowed(keyLabels); ok {
			for _, k := range sortedKeys(labels) {
				if !contains(b.Allow, k) {
					r.v.add("live.metrics.labels: key %q not allowed (%v)", k, b.Allow)
				}
			}
		}
	}
	return l.Volumes, l.Metrics.Labels
}

// allowed returns key's bound, or records why the job may not override it.
func (r *resolver) allowed(key string) (Bound, bool) {
	b, ok := r.p.Overridable.Fields[key]
	if !ok {
		r.v.add("%s: not overridable in profile %q", key, r.name)
		return Bound{}, false
	}
	if !r.p.Overridable.When.matches(r.facts) {
		r.v.add("%s: profile %q allows overrides only for matching jobs (when)", key, r.name)
		return Bound{}, false
	}
	return b, true
}

func (r *resolver) number(key string, val, def float64) float64 {
	if val < 0 {
		r.v.add("%s: %v must not be negative", key, val)
		return def
	}
	if val == 0 || val == def {
		return def
	}
	b, ok := r.allowed(key)
	if !ok {
		return def
	}
	if limit, _ := strconv.ParseFloat(b.Max, 64); val > limit {
		r.v.add("%s: %v exceeds max %s", key, val, b.Max)
		return def
	}
	return val
}

func (r *resolver) duration(key, val string, def time.Duration) time.Duration {
	if val == "" {
		return def
	}
	d, err := time.ParseDuration(val)
	if err != nil || d < 0 {
		r.v.add("%s: %q is not a duration", key, val)
		return def
	}
	if d == def {
		return def
	}
	b, ok := r.allowed(key)
	if !ok {
		return def
	}
	if limit, _ := time.ParseDuration(b.Max); d > limit || d == 0 {
		r.v.add("%s: %s outside (0, %s]", key, d, b.Max)
		return def
	}
	return d
}

func (r *resolver) choice(key, val, def string) string {
	if val == "" || val == def {
		return def
	}
	b, ok := r.allowed(key)
	if !ok {
		return def
	}
	if !contains(b.Allow, val) {
		r.v.add("%s: %q not allowed (%v)", key, val, b.Allow)
		return def
	}
	return val
}

func contains(list []string, s string) bool { return sandbox.NewSet(list...).Has(s) }

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// limits turns resolved resources into backend limits.
func (r Resolved) limits() sandbox.Limits {
	return sandbox.Limits{
		CPUMillis:   int64(math.Round(r.Resources.CPUs * 1000)),
		MemoryBytes: r.Resources.MemoryMB << 20,
		Pids:        r.Resources.Pids,
	}
}
