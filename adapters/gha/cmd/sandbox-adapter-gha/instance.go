package main

import (
	"errors"
	"strings"

	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/instance"
	"github.com/bigbadbyte/runbox/adapters/gha/netfw"
	"github.com/bigbadbyte/runbox/adapters/gha/netsetup/dockernet"
	"github.com/bigbadbyte/runbox/adapters/gha/resources"
	"github.com/bigbadbyte/runbox/adapters/gha/slices"
	"github.com/bigbadbyte/runbox/adapters/gha/stage"
)

// Host-isolation names (RFC 002): -instance <name> or env
// GHA_SCALESET_INSTANCE gives this install its own set; none = gha-scaleset's.
const (
	instanceFlag = "instance"
	instanceEnv  = "GHA_SCALESET_INSTANCE"
)

var (
	defaultStateDir = instance.Default.StateDir // without $STATE_DIRECTORY
	runDir          = instance.Default.RunDir   // runtime files without a state dir
	switchGuard     = instance.Default.SwitchGuard
)

// instanceName is the -instance value in args (it wins), else env's.
func instanceName(args []string, env envSource) (string, error) {
	name, _ := env.lookup(instanceEnv)
	for i, a := range args {
		if a == "--" {
			break
		}
		k, v, eq := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if !strings.HasPrefix(a, "-") || k != instanceFlag {
			continue
		}
		if !eq {
			if i+1 >= len(args) {
				return "", errors.New("-instance: missing name")
			}
			v = args[i+1]
		}
		name = v
	}
	return name, nil
}

// selectInstance picks this process's instance and applies its names.
func selectInstance(args []string, d *deps) error {
	name, err := instanceName(args, d.env)
	if err != nil {
		return err
	}
	in, err := instance.Named(name)
	if err != nil {
		return err
	}
	if err := applyInstance(in); err != nil {
		return err
	}
	if d.prefix == "" {
		d.prefix = in.EnginePrefix
	}
	return nil
}

// applyInstance sets in's names in every package that uses one, and its
// option defaults.
func applyInstance(in instance.Instance) error {
	err := config.SetDefaults(map[string]string{
		"runner.network": in.Network, "runner.sandbox.host.dir": in.HostDir, "dns.control": in.DNSControl,
		"registryCache.control": in.CacheControl, "registryCache.dir": in.CacheDir,
	})
	if err != nil {
		return err
	}
	app.KeepPrefix, app.HostUnitPrefix, app.HostUsernsBlock = in.KeepPrefix, in.HostUnitPrefix, in.UsernsBlock
	app.DiskDirs[0] = in.StateDir
	slices.SetBase(in.SliceBase)
	resources.SetNames(in.SliceBase, in.HostUnitPrefix)
	netfw.SetChainPrefix(in.Chain)
	dockernet.LabelManaged = in.NetLabel
	stage.Dir = in.StageDir
	defaultStateDir, runDir, switchGuard = in.StateDir, in.RunDir, in.SwitchGuard
	return nil
}
