package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/jobvol"
	"github.com/bigbadbyte/runbox/adapters/gha/privhelper"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/hostrun"
	"github.com/bigbadbyte/runbox/uidslots"
)

// Runtime host (rfc GHA-017/026): this binary is every host runner's
// sandbox helper too (systemd starts `<self> host-runner-sandbox <spec>`).
// Its root side is hostrun.Local: in this process when it is root, else in
// the root parent behind the privilege helper.

// helperArg selects the sandbox helper mode (gha-scaleset's HelperArg).
const helperArg = "host-runner-sandbox"

// sandboxHelper runs the helper mode when argv asks for it.
func sandboxHelper(args []string) (int, bool) {
	if len(args) > 1 && args[1] == helperArg {
		return hostrun.Helper(args[2:]), true
	}
	return 0, false
}

func usesHost(cfg *config.Config) bool { return cfg.Run.Runtime == "host" }

// usesHostAny: some profile runs on runtime host.
func usesHostAny(res *config.Resolved) bool {
	return slices.ContainsFunc(res.Profiles, func(p config.Profile) bool { return usesHost(p.Config) })
}

// hostLocal is the root side of runtime host from this process's own
// config: binds limited to the configured volumes (gha-scaleset's
// helperPolicy), user namespace slots with runner.sandbox.host.userns
// (runner.sandbox.host.* are root keys).
func hostLocal(res *config.Resolved, stageDir string, p privs) (*hostrun.Local, error) {
	ho := app.HostOptionsOf(res.Profiles[0].Config)
	self := p.self
	if self == nil {
		self = os.Executable
	}
	exe, err := self()
	if err != nil {
		return nil, err
	}
	l := &hostrun.Local{Sys: hostrun.HostSys{}, Dir: ho.Dir, Helper: []string{exe, helperArg}, Allowed: allowedBinds(res, stageDir)}
	if ho.Userns {
		if l.Slots, err = hostSlots(ho.Dir); err != nil {
			return nil, err
		}
	}
	return l, nil
}

func hostSlots(dir string) (*uidslots.Allocator, error) {
	return uidslots.New(app.HostUsernsBlock, app.HostSlotsDir(dir), "")
}

// allowedBinds: the profiles' volume host paths, their staging mounts
// (<stageDir>/<profile>-...) and the job volumes' slot trees.
func allowedBinds(res *config.Resolved, stageDir string) func(string) bool {
	var allowed []string
	for _, p := range res.Profiles {
		vs := append([]config.Volume{p.Volumes.Shared()}, extraVolumes(p)...)
		for _, v := range vs {
			if v.HostPath != "" {
				allowed = append(allowed, filepath.Clean(v.HostPath), filepath.Join(stageDir, p.ID+"-"))
			}
		}
		for _, jv := range jobvol.FromConfig(p.Config) {
			allowed = append(allowed, filepath.Join(jv.Base, ".slots")+"/")
		}
	}
	return func(path string) bool {
		path = filepath.Clean(path)
		for _, a := range allowed {
			dir := strings.TrimSuffix(a, "/")
			if path == dir || strings.HasPrefix(path, dir+"/") || strings.HasSuffix(a, "-") && strings.HasPrefix(path, a) {
				return true
			}
		}
		return false
	}
}

func extraVolumes(p config.Profile) []config.Volume {
	var out []config.Volume
	for _, x := range p.Volumes.Extra() {
		out = append(out, x.Volume)
	}
	return out
}

// hostPolicy is what the root parent lets the child ask for host runners:
// every profile's sandboxes, slices and sticky keys.
func hostPolicy(res *config.Resolved, prefix string) *privhelper.HostPolicy {
	if prefix == "" {
		prefix = engine.DefaultPrefix
	}
	hp := &privhelper.HostPolicy{UnitPrefix: app.HostUnitPrefix, Slices: map[string]bool{"": true}}
	for _, p := range res.Profiles {
		owner := app.NamesOf(p.ID).Owner
		hp.Prefix = append(hp.Prefix, prefix+owner+".")
		hp.Slices[app.RunnerSlice(res, p.ID)] = true
		if k := app.Keep(p.ID, p.Config, ""); k.Key != "" {
			hp.Sticky = append(hp.Sticky, hostrun.StickyKey(owner, k.Key))
		}
	}
	return hp
}

// hostOptions are runtime host's backend options: Local when this process
// is root (or isn't root and isn't a dropped child: preflight refuses),
// else the root parent's helper.
func hostOptions(res *config.Resolved, d deps) (app.HostOptions, error) {
	ho := app.HostOptionsOf(res.Profiles[0].Config)
	ho.HostDNS = d.hostDNS
	if ho.Userns {
		a, err := hostSlots(ho.Dir)
		if err != nil {
			return ho, err
		}
		ho.Checks = []func(context.Context) error{func(context.Context) error { return a.Check() }}
	}
	if d.child() && usesHostAny(res) {
		c, ok := d.openHelper()
		fc, isFile := c.(privhelper.FileCaller)
		if !ok || !isFile {
			return ho, errors.New("runner.runtime host: no privilege helper on fd 3")
		}
		ho.Root = privhelper.HostClient{C: fc, Dir: ho.Dir}
		return ho, nil
	}
	l, err := hostLocal(res, d.stages(), d.privs)
	ho.Root = l
	return ho, err
}
