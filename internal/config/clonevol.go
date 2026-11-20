package config

// Cloned volumes (rfc GHA-032): the predefined volume "docker" gives every
// runner a writable copy-on-write clone of a shared base at /var/lib/docker.
// Selected finished jobs refresh the base. Configured under
// volumes.docker.source.clone; every other volume keeps the hostPath
// shorthand (source: directory).

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/clonevol"
)

// VolDocker is the predefined cloned volume.
const VolDocker = "docker"

// DockerMountPath is where the cloned docker volume is mounted (fixed).
const DockerMountPath = "/var/lib/docker"

// VolumeSource is a volume's source: exactly one type (rfc GHA-032).
// Only clone is configurable; hostPath is the directory shorthand.
type VolumeSource struct {
	Clone *CloneSource `yaml:"clone,omitempty"`
}

// CloneSource: each runner gets a writable clone of the active base.
type CloneSource struct {
	Backend string        `yaml:"backend,omitempty"`
	URI     string        `yaml:"uri,omitempty"`     // host dir holding the base slots
	MaxSize string        `yaml:"maxSize,omitempty"` // a base never exceeds this ("" = unlimited)
	Image   CloneImage    `yaml:"image,omitempty"`   // daemon-managed btrfs image at uri (no spare disk)
	Refresh RefreshPolicy `yaml:"refresh,omitempty"`
}

// CloneImage: the daemon creates a btrfs file system in an image file and
// loop-mounts it at uri (root phase, direct I/O, discard), for hosts
// without a spare disk. Off unless Size is set.
type CloneImage struct {
	File        string `yaml:"file,omitempty"` // default <uri>.img
	Size        string `yaml:"size,omitempty"` // file system size; "" = no image (uri must already be btrfs)
	Preallocate bool   `yaml:"preallocate,omitempty"`
}

// Managed: the daemon provides uri's file system from an image.
func (c *CloneSource) Managed() bool { return c != nil && c.Image.Size != "" }

// ImageFile: the image path (default <uri>.img).
func (c *CloneSource) ImageFile() string {
	if c.Image.File != "" {
		return filepath.Clean(c.Image.File)
	}
	return filepath.Clean(c.URI) + ".img"
}

// RefreshPolicy: which finished jobs may become the next base, and how often.
type RefreshPolicy struct {
	Interval Duration      `yaml:"interval,omitempty"`
	When     []RefreshRule `yaml:"when,omitempty"`
	Prepare  []PrepareStep `yaml:"prepare,omitempty"`
}

// RefreshRule: all set fields must match (rules are ORed). Facts come from
// the CI driver only (rfc GHA-023 §10.2). Patterns are anchored.
type RefreshRule struct {
	Repo      string   `yaml:"repo,omitempty"`
	Workflows []string `yaml:"workflows,omitempty"`
	Events    []string `yaml:"events,omitempty"`
	Result    string   `yaml:"result,omitempty"`
	// Refs and ProtectedRef come from the CI system's API at job end (one
	// lookup per finished job that the other fields already matched).
	Refs         []string `yaml:"refs,omitempty"`
	ProtectedRef *bool    `yaml:"protectedRef,omitempty"`
}

// PrepareStep: one step applied to a finished clone before it may become
// the base. Types: files (delete paths matching regexps).
type PrepareStep struct {
	Type   string   `yaml:"type,omitempty"`
	Delete []string `yaml:"delete,omitempty"`
}

// DefaultRefreshInterval: new data becomes visible no sooner than this.
const DefaultRefreshInterval = 10 * time.Minute

// Clone returns the docker volume's clone source (nil when not configured).
func (v VolumesConfig) Clone() *CloneSource { return v[VolDocker].Source.Clone }

func (c *CloneSource) applyDefaults() {
	if c.Backend == "" {
		c.Backend = "btrfs"
	}
	if c.Refresh.Interval.Duration == 0 {
		c.Refresh.Interval.Duration = DefaultRefreshInterval
	}
	for i := range c.Refresh.Prepare {
		if c.Refresh.Prepare[i].Type == "" {
			c.Refresh.Prepare[i].Type = "files"
		}
	}
}

// validateDockerVolume: the docker volume is configured only through
// source.clone; mount path fixed; sizes and rules valid.
func validateDockerVolume(x Volume) []error {
	key := "volumes." + VolDocker
	if x.Source.Clone == nil {
		if x.HostPath != "" || x.MaxSize != "" {
			return []error{fmt.Errorf("%s: configure it with source.clone (a plain hostPath can't be mounted at %s)", key, DockerMountPath)}
		}
		return nil
	}
	var errs []error
	if x.HostPath != "" {
		errs = append(errs, fmt.Errorf("%s: hostPath and source.clone are exclusive (use source.clone.uri)", key))
	}
	if x.MountPath != "" && filepath.Clean(x.MountPath) != DockerMountPath {
		errs = append(errs, fmt.Errorf("%s.mountPath: fixed at %s", key, DockerMountPath))
	}
	if x.Unsafe {
		errs = append(errs, fmt.Errorf("%s.unsafe: not allowed", key))
	}
	errs = append(errs, x.Source.Clone.validate(key+".source.clone")...)
	return append(errs, validateCloneSizes(key, x)...)
}

// cloneOnlyFields: source and maxSize belong to volumes.docker only.
func cloneOnlyFields(key string, x Volume) []error {
	var errs []error
	if x.Source.Clone != nil {
		errs = append(errs, fmt.Errorf("%s.source: only volumes.%s can be a cloned volume", key, VolDocker))
	}
	if x.MaxSize != "" {
		errs = append(errs, fmt.Errorf("%s.maxSize: only for volumes.%s", key, VolDocker))
	}
	return errs
}

func (c *CloneSource) validate(key string) []error {
	var errs []error
	if _, ok := clonevol.Lookup(c.Backend); !ok {
		errs = append(errs, fmt.Errorf("%s.backend: %q is not one of %v", key, c.Backend, clonevol.Names()))
	}
	if !filepath.IsAbs(c.URI) {
		errs = append(errs, fmt.Errorf("%s.uri: an absolute host directory is required", key))
	} else if h := filepath.Clean(c.URI); IsUnsafeHostPath(h) || contains(forbiddenManagedHostPaths, h) {
		errs = append(errs, fmt.Errorf("%s.uri: %s is not allowed; use a dedicated directory", key, h))
	}
	errs = append(errs, c.validateImage(key)...)
	if c.Refresh.Interval.Duration < time.Minute {
		errs = append(errs, fmt.Errorf("%s.refresh.interval: at least 1m", key))
	}
	for i, r := range c.Refresh.When {
		errs = append(errs, r.validate(fmt.Sprintf("%s.refresh.when[%d]", key, i))...)
	}
	for i, p := range c.Refresh.Prepare {
		errs = append(errs, p.validate(fmt.Sprintf("%s.refresh.prepare[%d]", key, i))...)
	}
	return errs
}

// validateImage: a managed image is btrfs only, at least 1 GiB, outside uri.
func (c *CloneSource) validateImage(key string) []error {
	im := c.Image
	if im.Size == "" {
		if im.File != "" || im.Preallocate {
			return []error{fmt.Errorf("%s.image: file/preallocate need image.size", key)}
		}
		return nil
	}
	var errs []error
	sz, err := ParseSize(im.Size)
	switch {
	case err != nil:
		errs = append(errs, fmt.Errorf("%s.image.size: %w", key, err))
	case sz < 1<<30:
		errs = append(errs, fmt.Errorf("%s.image.size: at least 1GiB", key))
	}
	if info, ok := clonevol.Lookup(c.Backend); ok && info.ImageFS == "" {
		errs = append(errs, fmt.Errorf("%s.image: backend %s has no managed image (provide its file system yourself; zfs: zpool create <pool> <file>)", key, c.Backend))
	}
	f := c.ImageFile()
	if !filepath.IsAbs(f) {
		errs = append(errs, fmt.Errorf("%s.image.file: an absolute path is required", key))
	} else if u := filepath.Clean(c.URI); f == u || strings.HasPrefix(f, u+"/") {
		errs = append(errs, fmt.Errorf("%s.image.file: %s is inside uri %s (the image holds uri's file system)", key, f, u))
	}
	return errs
}

func validateCloneSizes(key string, x Volume) []error {
	var errs []error
	vol, err := ParseSize(x.MaxSize)
	if err != nil {
		errs = append(errs, fmt.Errorf("%s.maxSize: %w", key, err))
	}
	base, err := ParseSize(x.Source.Clone.MaxSize)
	if err != nil {
		errs = append(errs, fmt.Errorf("%s.source.clone.maxSize: %w", key, err))
	}
	if img, err := ParseSize(x.Source.Clone.Image.Size); err == nil && img > 0 && base > 0 && base*2 > img {
		errs = append(errs, fmt.Errorf("%s.source.clone.maxSize (%s) must be at most half of source.clone.image.size (%s): a refresh stages a new base next to the active one",
			key, x.Source.Clone.MaxSize, x.Source.Clone.Image.Size))
	}
	if vol > 0 && base > 0 && base >= vol {
		errs = append(errs, fmt.Errorf("%s.source.clone.maxSize (%s) must be smaller than %s.maxSize (%s): a fresh runner needs room to grow",
			key, x.Source.Clone.MaxSize, key, x.MaxSize))
	}
	return errs
}

func (r RefreshRule) validate(key string) []error {
	var errs []error
	if r.Repo == "" && len(r.Workflows) == 0 && len(r.Events) == 0 && r.Result == "" && len(r.Refs) == 0 && r.ProtectedRef == nil {
		errs = append(errs, fmt.Errorf("%s: empty rule would match every job; set at least one of repo, workflows, events, result, refs, protectedRef", key))
	}
	for _, p := range append(append([]string{r.Repo}, r.Workflows...), r.Refs...) {
		if _, err := anchored(p); err != nil {
			errs = append(errs, fmt.Errorf("%s: %q: %w", key, p, err))
		}
	}
	return errs
}

func (p PrepareStep) validate(key string) []error {
	if p.Type != "files" {
		return []error{fmt.Errorf("%s.type: %q is not one of [files]", key, p.Type)}
	}
	if len(p.Delete) == 0 {
		return []error{fmt.Errorf("%s.delete: at least one path pattern", key)}
	}
	var errs []error
	for _, d := range p.Delete {
		if _, err := anchored(d); err != nil {
			errs = append(errs, fmt.Errorf("%s.delete: %q: %w", key, d, err))
		}
	}
	return errs
}

// anchored compiles a pattern as ^(?:p)$ ("" matches anything).
func anchored(p string) (*regexp.Regexp, error) {
	if p == "" {
		return regexp.MustCompile(".*"), nil
	}
	return regexp.Compile("^(?:" + p + ")$")
}

// NeedsRef: the rule tests the run's ref facts (an API lookup).
func (r RefreshRule) NeedsRef() bool { return len(r.Refs) > 0 || r.ProtectedRef != nil }

// MatchesRef: the ref fields of r match (fork runs never match a ref).
func (r RefreshRule) MatchesRef(ref string, protected, fork bool) bool {
	if fork && r.NeedsRef() {
		return false
	}
	if len(r.Refs) > 0 && !anyMatch(r.Refs, ref) {
		return false
	}
	return r.ProtectedRef == nil || *r.ProtectedRef == protected
}

// Matches: every set field of r except the ref ones matches the job facts.
func (r RefreshRule) Matches(repo, workflow, event, result string) bool {
	if r.Repo != "" && !matchAnchored(r.Repo, repo) {
		return false
	}
	if len(r.Workflows) > 0 && !anyMatch(r.Workflows, workflow) {
		return false
	}
	if len(r.Events) > 0 && !contains(r.Events, event) {
		return false
	}
	return r.Result == "" || r.Result == result
}

func matchAnchored(p, s string) bool {
	re, err := anchored(p)
	return err == nil && re.MatchString(s)
}

func anyMatch(ps []string, s string) bool {
	for _, p := range ps {
		if matchAnchored(p, s) {
			return true
		}
	}
	return false
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// checkCloneDisk: a cloned /var/lib/docker and the per-runner disk image
// (runner.resources.max.diskMB, which also holds /var/lib/docker) are
// exclusive; volumes.docker.maxSize is the cloned volume's limit instead.
func checkCloneDisk(c *Config) error {
	if c.Volumes.Clone() != nil && (c.Run.Resources.Max.DiskMB > 0 || c.Run.Resources.Min.DiskMB > 0) {
		return errors.New("volumes.docker (cloned) and runner.resources.max/min.diskMB both provide /var/lib/docker: use one (volumes.docker.maxSize limits the clone)")
	}
	return nil
}
