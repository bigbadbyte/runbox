package hubrun

import (
	"cmp"
	"fmt"

	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/internal/eval"
	"github.com/bigbadbyte/runbox/run/internal/refuse"
	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// ErrUnsupported: the job uses a key this runner can't honour yet (it is
// refused, never ignored).
var ErrUnsupported = refuse.ErrUnsupported

// jobFor builds the hub job of one instance: container.image and the
// runbox resources: and sandbox: keys.
func jobFor(in exec.Instance, profile, name string, refused []refuse.Rule) (hub.Job, error) {
	j := in.Job
	if err := refuse.Check("hub", j, refused...); err != nil {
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
		if out.Start.Mounts, err = containerMounts(j.Container.Volumes, env); err != nil {
			return out, fmt.Errorf("container.volumes: %w", err)
		}
		if out.Start.ImageAuth, err = imageAuth(j.Container.Credentials, env); err != nil {
			return out, fmt.Errorf("container.credentials: %w", err)
		}
	}
	vols, err := volumeMounts(j.Ext.Volumes, env)
	if err != nil {
		return out, err
	}
	out.Start.Mounts = append(out.Start.Mounts, vols...)
	if j.Ext.Sandbox != nil {
		out.Start.Runtime = j.Ext.Sandbox.Backend.Value // a literal (spec)
	}
	res, err := resources(j.Ext.Resources, env)
	if err != nil {
		return out, err
	}
	if out.Start.Resources, err = withOptions(res, j.Container, env); err != nil {
		return out, fmt.Errorf("container.options: %w", err)
	}
	return out, nil
}

// runsOn is the job's runs-on labels, evaluated.
func runsOn(in exec.Instance) ([]string, error) {
	env := &expr.Env{Contexts: in.Contexts}
	var out []string
	for _, l := range in.Job.RunsOn {
		v, err := eval.String(l, env)
		if err != nil {
			return nil, fmt.Errorf("runs-on: %w", err)
		}
		out = append(out, v)
	}
	return out, nil
}

// withOptions adds container.options' resource flags (--cpus, --memory,
// --pids-limit) to what runbox resources: leaves unset.
func withOptions(res *hub.Resources, c *spec.Container, env *expr.Env) (*hub.Resources, error) {
	if c == nil {
		return res, nil
	}
	opts, err := eval.String(c.Options, env)
	if err != nil {
		return res, err
	}
	o, err := parseOptions(opts, resourceOptions)
	if err != nil || o.Res == (hub.Resources{}) {
		return res, err
	}
	out := o.Res
	if res != nil {
		out = mergeResources(*res, o.Res)
	}
	return &out, nil
}

// mergeResources is r with the fields it leaves zero taken from d.
func mergeResources(r, d hub.Resources) hub.Resources {
	r.CPUs = cmp.Or(r.CPUs, d.CPUs)
	r.MemoryMB = cmp.Or(r.MemoryMB, d.MemoryMB)
	r.DiskMB = cmp.Or(r.DiskMB, d.DiskMB)
	r.Pids = cmp.Or(r.Pids, d.Pids)
	return r
}

// unsupported lists the job keys the hub runner does not run yet (add
// support: drop the entry). container.env is the agent's (the steps' base
// environment); services are Config.Services' (Q43); volumes: and
// container.volumes bind-mount the profile's host volumes (Q42);
// container.credentials pull the image and container.options' resource
// flags size the box (RFC 010). caches: needs Config.Caches
// (Runner.refused).
var unsupported = []refuse.Rule{refuse.ContainerPorts, refuse.Preset, refuse.Uses}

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
