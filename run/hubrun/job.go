package hubrun

import (
	"fmt"

	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/internal/eval"
	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// ErrUnsupported: the job uses a key this runner can't honour yet. Keys
// are refused, never ignored (PROJECT.md invariants).
var ErrUnsupported = fmt.Errorf("hubrun: not supported yet")

// jobFor builds the hub job of one instance: container.image and the
// runbox resources: and sandbox: keys.
func jobFor(in exec.Instance, profile, name string) (hub.Job, error) {
	j := in.Job
	if err := supported(j); err != nil {
		return hub.Job{}, err
	}
	env := &expr.Env{Contexts: in.Contexts}
	out := hub.Job{APIVersion: hub.APIVersion, Kind: hub.KindJob, Mode: hub.ModeExec, Profile: profile, Name: name}
	if j.Container != nil {
		img, err := eval.String(j.Container.Image, env)
		if err != nil {
			return out, fmt.Errorf("container.image: %w", err)
		}
		out.Start.Image = img
	}
	if j.Ext.Sandbox != nil {
		out.Start.Runtime = j.Ext.Sandbox.Backend.Value // a literal (spec)
	}
	res, err := resources(j.Ext.Resources, env)
	if err != nil {
		return out, err
	}
	out.Start.Resources = res
	return out, nil
}

// unsupported lists the job keys the hub runner does not run yet (add
// support: drop the entry).
var unsupported = []struct {
	what string
	has  func(*spec.Job) bool
}{
	{"services", func(j *spec.Job) bool { return len(j.Services) > 0 }},
	{"container keys other than image", func(j *spec.Job) bool { return j.Container != nil && containerExtras(j.Container) }},
	{"volumes", func(j *spec.Job) bool { return len(j.Ext.Volumes) > 0 }},
	{"caches", func(j *spec.Job) bool { return len(j.Ext.Caches) > 0 }},
	{"sandbox.preset (the hub profile sets the isolation)", func(j *spec.Job) bool { return j.Ext.Sandbox != nil && j.Ext.Sandbox.Preset.Value != "" }},
	{"reusable workflows (uses)", func(j *spec.Job) bool { return j.Uses.Value != "" }},
}

func containerExtras(c *spec.Container) bool {
	return len(c.Env) > 0 || len(c.Ports) > 0 || len(c.Volumes) > 0 || c.Options.Value != "" || len(c.Credentials) > 0
}

// supported refuses the keys the hub runner does not run yet.
func supported(j *spec.Job) error {
	for _, u := range unsupported {
		if u.has(j) {
			return fmt.Errorf("%w: job %s: %s", ErrUnsupported, j.ID, u.what)
		}
	}
	return nil
}

func resources(r *spec.Resources, env *expr.Env) (*hub.Resources, error) {
	if r == nil {
		return nil, nil
	}
	out := &hub.Resources{}
	for _, f := range []struct {
		what string
		n    *spec.Number
		set  func(float64)
	}{
		{"cpus", r.CPUs, func(v float64) { out.CPUs = v }},
		{"memoryMB", r.MemoryMB, func(v float64) { out.MemoryMB = int64(v) }},
		{"diskMB", r.DiskMB, func(v float64) { out.DiskMB = int64(v) }},
	} {
		if f.n == nil {
			continue
		}
		v, err := eval.Number(*f.n, env)
		if err != nil {
			return nil, fmt.Errorf("resources.%s: %w", f.what, err)
		}
		f.set(v)
	}
	return out, nil
}
