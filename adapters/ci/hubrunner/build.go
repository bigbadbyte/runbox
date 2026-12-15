package hubrunner

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/ci/app"
	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/instance"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/hub"
)

// Client is the hub client (and owner) of the runner's sandboxes.
const Client = "runbox"

// deps are what build reaches outside the process for (tests replace them).
type deps struct {
	newEngine  func() (engine.Engine, error)
	executable func() (string, error)
	mkdir      func(string, os.FileMode) error
	log        *slog.Logger
}

func realDeps() deps {
	return deps{newEngine: dockerEngine, executable: os.Executable, mkdir: os.MkdirAll, log: slog.Default()}
}

// built is a started hub and how jobs map to its profiles.
type built struct {
	hub    *hub.Hub
	root   string  // the root profile's hub name
	routes []route // aux profiles, in config order
	res    *config.Resolved
	// untrusted maps each profile's hub name to its untrusted twin's.
	untrusted map[string]string
}

// route is one aux profile's hub name and labels.
type route struct {
	name   string
	labels []string
}

// build loads path, resolves the runtimes, and starts the hub.
func build(d deps, inst, path string, env map[string]string) (*built, error) {
	in, err := instance.Named(inst)
	if err != nil {
		return nil, err
	}
	if in.Name != "" {
		if err := config.SetDefaults(map[string]string{"runner.network": in.Network}); err != nil {
			return nil, err
		}
	}
	res, err := load(path, env)
	if err != nil {
		return nil, err
	}
	agentPath, err := agentHostPath(d, env)
	if err != nil {
		return nil, err
	}
	bs, err := backends(d, res, in)
	if err != nil {
		return nil, err
	}
	if err := res.ApplyRuntimes(bs.prober(context.Background())); err != nil {
		return nil, err
	}
	logProbe(d.log, res.Probe)
	return start(res, bs, agentPath)
}

// load is the adapter's load order without flags: defaults < file < env,
// resolved locally (no CI system).
func load(path string, env map[string]string) (*config.Resolved, error) {
	cfg := config.Default()
	if err := config.LoadFile(cfg, path); err != nil {
		return nil, err
	}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	if err := config.ApplyEnv(cfg, lookup); err != nil {
		return nil, err
	}
	var environ []string
	for k, v := range env {
		environ = append(environ, k+"="+v)
	}
	aux, err := config.AuxEnv(environ)
	if err != nil {
		return nil, err
	}
	res, err := config.ResolveLocal(cfg, aux, nil)
	if err != nil {
		return nil, err
	}
	return res, config.CheckPorted(res)
}

// start builds the hub profiles and client, and starts the hub.
func start(res *config.Resolved, bs runtimes, agentPath string) (*built, error) {
	all := bs.ordered()
	reg, err := sandbox.NewRegistry(all...)
	if err != nil {
		return nil, err
	}
	hc := hub.Config{Registry: reg, Profiles: map[string]hub.Profile{}, Clients: map[string]hub.Client{}}
	b := &built{res: res, untrusted: map[string]string{}}
	var names []string
	for _, p := range res.Profiles {
		rt, err := app.RuntimeFor(p.Config)
		if err != nil {
			return nil, err
		}
		n, u := app.NamesOf(p.ID).Profile, untrustedName(p.ID)
		hc.Profiles[n] = profileOf(p, rt, agentPath)
		hc.Profiles[u] = untrustedOf(hc.Profiles[n], backendNames(all))
		hc.StopGrace = max(hc.StopGrace, p.Run.Timeouts.Stop.Duration)
		names = append(names, n, u)
		b.untrusted[n] = u
		if p.ID == config.DefaultProfile {
			b.root = n
		} else {
			b.routes = append(b.routes, route{name: n, labels: p.AllLabels()})
		}
	}
	if b.root == "" {
		b.root = names[0]
	}
	hc.Clients[Client] = hub.Client{Owner: Client, Profiles: names, MaxSandboxes: res.GlobalMax}
	h, err := hub.New(hc)
	if err != nil {
		return nil, err
	}
	rep := h.Start(context.Background())
	b.hub = h
	return b, errors.Join(rep.Errors...)
}

// untrustedFor is profileFor's untrusted twin.
func (b *built) untrustedFor(labels []string) string { return b.untrusted[b.profileFor(labels)] }

// profileFor is the first aux profile whose labels hold every runs-on
// label (case-insensitive), else the root profile.
func (b *built) profileFor(labels []string) string {
	for _, r := range b.routes {
		if holdsAll(r.labels, labels) {
			return r.name
		}
	}
	return b.root
}

func holdsAll(have, want []string) bool {
	if len(want) == 0 {
		return false
	}
	for _, w := range want {
		found := false
		for _, h := range have {
			found = found || strings.EqualFold(h, w)
		}
		if !found {
			return false
		}
	}
	return true
}

// logProbe logs the boot runtime probe, one line per runtime.
func logProbe(log *slog.Logger, probe config.RuntimeProbe) {
	for _, s := range probe {
		if s.Err == nil {
			log.Info("runtime probe", "runtime", s.Name, "available", true)
		} else {
			log.Info("runtime probe", "runtime", s.Name, "available", false, "why", s.Err.Error())
		}
	}
}

// stateDir is the instance's state directory when it can be made, else
// "" (the engine's temp default).
func stateDir(d deps, in instance.Instance) string {
	if d.mkdir(in.StateDir+"-hub", 0o700) == nil {
		return in.StateDir + "-hub"
	}
	return ""
}
