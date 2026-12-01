// Package jobvol is gha-scaleset's per-job volumes (internal/runtime
// repovol.go): directories chosen per job ("repo": <owner>/<repo>,
// "workflow": <owner>/<repo>/<workflow file>). The job is only known once
// it starts, after the runner is running. So every runner gets an empty
// per-runner slot per kind at start, bound with slave propagation
// (sandbox.Mount.Receive), and when the job starts the host binds the
// chosen directory onto the slot, ID-mapped into the runner's user
// namespace. The new mount shows up inside.
//
// Host layout under a volume's base directory:
//
//	<base>/<key parts...>/   persistent data (created on demand, 1001:1001 0750)
//	<base>/.slots/<runner>/  per-runner slot (removed with the runner)
//
// The slot root (<base>/.slots) is made a shared mount once. Every
// operation here needs root; the unprivileged adapter asks the root
// helper (privhelper) for them.
package jobvol

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// RunnerUID and RunnerGID own the volume directories (the image's runner).
const RunnerUID, RunnerGID = 1001, 1001

// Kinds are the per-job volume kinds (config.VolRepo, config.VolWorkflow).
const (
	KindRepo     = "repo"
	KindWorkflow = "workflow"
)

// keyParts is how many key parts each kind has.
var keyParts = map[string]int{KindRepo: 2, KindWorkflow: 3}

const slotsDir = ".slots"

var keyPartRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

// KeyDir returns base/<parts...> (lower-cased), rejecting any component
// that could escape base or collide with the slot tree.
func KeyDir(base string, parts ...string) (string, error) {
	if len(parts) == 0 {
		return "", errors.New("empty volume key")
	}
	clean := make([]string, len(parts))
	for i, p := range parts {
		if !keyPartRE.MatchString(p) || strings.HasPrefix(p, ".") {
			return "", fmt.Errorf("refusing volume path component %q", p)
		}
		clean[i] = strings.ToLower(p)
	}
	return filepath.Join(append([]string{base}, clean...)...), nil
}

// WorkflowKey derives the workflow-volume key of a job: its own repository
// plus the workflow file name without .yml/.yaml. Keyed by the RUNNING
// repository, so a reusable workflow called from several repositories
// gets one directory per caller, never a shared one.
//
// ref looks like "owner/repo/.github/workflows/ci.yml@refs/heads/main".
func WorkflowKey(owner, repo, ref string) ([]string, error) {
	path, _, _ := strings.Cut(ref, "@")
	i := strings.Index(path, "/.github/workflows/")
	if i < 0 {
		return nil, fmt.Errorf("unrecognized jobWorkflowRef %q", ref)
	}
	file := path[i+len("/.github/workflows/"):]
	if file == "" || strings.Contains(file, "/") {
		return nil, fmt.Errorf("unrecognized workflow file in %q", ref)
	}
	name := strings.TrimSuffix(strings.TrimSuffix(file, ".yml"), ".yaml")
	if name == "" {
		return nil, fmt.Errorf("empty workflow name in %q", ref)
	}
	return []string{owner, repo, name}, nil
}

// Key is the directory key of kind for a job.
func Key(kind, owner, repo, workflowRef string) ([]string, error) {
	switch kind {
	case KindRepo:
		return []string{owner, repo}, nil
	case KindWorkflow:
		return WorkflowKey(owner, repo, workflowRef)
	}
	return nil, fmt.Errorf("unknown job volume kind %q", kind)
}

// SlotDir is the per-runner slot of a volume.
func SlotDir(base, runner string) string { return filepath.Join(base, slotsDir, runner) }

// Mounter performs the host's mount operations (HostMounter; fakes in tests).
type Mounter interface {
	// EnsureShared makes dir a shared mount point (idempotent).
	EnsureShared(dir string) error
	// AttachIDMapped binds src onto dst, ID-mapped into the user namespace
	// of process pid (the runner's init), always nosuid+nodev, plus ro/noexec.
	AttachIDMapped(src, dst string, pid int, readOnly, noExec bool) error
	// Detach unmounts everything mounted on dst (none is no error).
	Detach(dst string) error
}

// Volume is one per-job volume kind.
type Volume struct {
	Kind     string // KindRepo | KindWorkflow
	Base     string // host base directory
	Mount    string // mount point inside runners
	ReadOnly bool   // mode without w
	NoExec   bool   // mode without x
}

// chown is os.Chown (tests: record instead of needing root).
var chown = os.Chown

// prepareSlot creates the runner's empty slot and makes sure the slot tree
// propagates mounts.
func (v Volume) prepareSlot(m Mounter, runner string) error {
	root := filepath.Join(v.Base, slotsDir)
	if err := os.MkdirAll(root, 0o711); err != nil {
		return err
	}
	if err := m.EnsureShared(root); err != nil {
		return fmt.Errorf("make %s a shared mount: %w", root, err)
	}
	slot := SlotDir(v.Base, runner)
	if err := os.Mkdir(slot, 0o750); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	_ = chown(slot, RunnerUID, RunnerGID)
	return nil
}

// attach mounts base/<key...> into the runner's slot, creating it on demand.
func (v Volume) attach(m Mounter, runner string, key []string, pid int) (string, error) {
	if len(key) != keyParts[v.Kind] {
		return "", fmt.Errorf("%s volume key %q: want %d parts", v.Kind, strings.Join(key, "/"), keyParts[v.Kind])
	}
	dir, err := KeyDir(v.Base, key...)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	base := filepath.Clean(v.Base)
	for d := dir; d != base && strings.HasPrefix(d, base+"/"); d = filepath.Dir(d) {
		_ = chown(d, RunnerUID, RunnerGID) // the key dirs only, never base or above
	}
	if err := m.AttachIDMapped(dir, SlotDir(v.Base, runner), pid, v.ReadOnly, v.NoExec); err != nil {
		return "", fmt.Errorf("attach %s: %w", dir, err)
	}
	return dir, nil
}

// release detaches and removes the runner's slot. Repeatable.
func (v Volume) release(m Mounter, runner string) error {
	slot := SlotDir(v.Base, runner)
	if err := m.Detach(slot); err != nil {
		return err
	}
	if err := os.Remove(slot); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// slots lists runner names that have a slot.
func (v Volume) slots() ([]string, error) {
	es, err := os.ReadDir(filepath.Join(v.Base, slotsDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range es {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// Set is the configured per-job volumes, done directly (as root). It is
// what the scaler uses in a root process and what the root helper serves.
type Set struct {
	Vols []Volume
	M    Mounter
}

// Kinds lists the configured kinds in order.
func (s Set) Kinds() []string {
	out := make([]string, len(s.Vols))
	for i, v := range s.Vols {
		out[i] = v.Kind
	}
	return out
}

func (s Set) vol(kind string) (Volume, error) {
	for _, v := range s.Vols {
		if v.Kind == kind {
			return v, nil
		}
	}
	return Volume{}, fmt.Errorf("job volume %q is not configured", kind)
}

// Prepare creates the runner's slot of every kind.
func (s Set) Prepare(runner string) error {
	for _, v := range s.Vols {
		if err := v.prepareSlot(s.M, runner); err != nil {
			return fmt.Errorf("prepare %s volume slot: %w", v.Kind, err)
		}
	}
	return nil
}

// Attach binds kind's directory for key into the runner's slot; pid is
// the runner's init. Returns the host directory.
func (s Set) Attach(runner, kind string, key []string, pid int) (string, error) {
	v, err := s.vol(kind)
	if err != nil {
		return "", err
	}
	return v.attach(s.M, runner, key, pid)
}

// Release detaches and removes the runner's slots of every kind.
func (s Set) Release(runner string) error {
	var errs []error
	for _, v := range s.Vols {
		if err := v.release(s.M, runner); err != nil {
			errs = append(errs, fmt.Errorf("release %s volume slot: %w", v.Kind, err))
		}
	}
	return errors.Join(errs...)
}

// Slots lists the runners that have a slot of any kind.
func (s Set) Slots() ([]string, error) {
	var out []string
	for _, v := range s.Vols {
		names, err := v.slots()
		if err != nil {
			return nil, fmt.Errorf("list %s volume slots: %w", v.Kind, err)
		}
		for _, n := range names {
			if !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}
