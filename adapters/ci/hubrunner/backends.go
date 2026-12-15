package hubrunner

import (
	"context"
	"fmt"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/ci/app"
	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/instance"
	"github.com/bigbadbyte/runbox/backends/gvisor"
	"github.com/bigbadbyte/runbox/backends/kata"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/engine/docker"
)

func dockerEngine() (engine.Engine, error) { return docker.New() }

// runtimes are the engine runtimes' backends, by runner.runtime, over one
// engine. Runtime host needs the adapter's root side and is not offered.
type runtimes struct {
	names []string
	by    map[string]app.Backend
	// extra are backends only untrusted runs may pick (no runner.runtime
	// names them): the ones that shield the host kernel.
	extra []sandbox.Backend
}

// strict are the extra backends' constructors.
var strict = []func(engine.Options) (*engine.Backend, error){gvisor.New, kata.New}

// hostRuntime is the runtime this runner does not build.
const hostRuntime = "host"

// backends builds every engine runtime's backend for res.
func backends(d deps, res *config.Resolved, in instance.Instance) (runtimes, error) {
	e, err := d.newEngine()
	if err != nil {
		return runtimes{}, fmt.Errorf("engine: %w", err)
	}
	cfg := res.Profiles[0].Config
	a := cfg.Run.ImageAuth
	o := engine.Options{Engine: e, Image: cfg.Run.Image, Prefix: in.EnginePrefix, StateDir: stateDir(d, in),
		ImageAuth: engine.ImageAuth{Username: a.Username, Password: a.Password}, PrivilegeGain: true}
	out := runtimes{by: map[string]app.Backend{}}
	for _, r := range app.Runtimes {
		if r.Name == hostRuntime {
			continue
		}
		b, err := r.New(app.BackendOptions{Engine: o})
		if err != nil {
			return runtimes{}, err
		}
		out.names = append(out.names, r.Name)
		out.by[r.Name] = b
	}
	for _, mk := range strict {
		b, err := mk(o)
		if err != nil {
			return runtimes{}, err
		}
		out.extra = append(out.extra, b)
	}
	return out, nil
}

// prober checks that this host runs runtime name: its backend's
// preflight. The image's runtime label is not checked: exec-mode jobs
// never run the image's entrypoint.
func (rs runtimes) prober(ctx context.Context) config.Prober {
	return func(name string) error {
		b, ok := rs.by[name]
		if !ok {
			return fmt.Errorf("runtime %q is not offered by the hub runner", name)
		}
		if err := b.Preflight(ctx); err != nil {
			return fmt.Errorf("preflight: %w", err)
		}
		return nil
	}
}

// ordered are the backends in app.Runtimes order, then the extra ones.
func (rs runtimes) ordered() []sandbox.Backend {
	out := make([]sandbox.Backend, len(rs.names), len(rs.names)+len(rs.extra))
	for i, n := range rs.names {
		out[i] = rs.by[n]
	}
	return append(out, rs.extra...)
}

// backendNames are every backend's name, in ordered order.
func backendNames(bs []sandbox.Backend) []string {
	out := make([]string, len(bs))
	for i, b := range bs {
		out[i] = b.Name()
	}
	return out
}
