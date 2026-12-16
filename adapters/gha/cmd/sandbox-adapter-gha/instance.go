package main

import (
	"errors"
	"strconv"
	"strings"

	"github.com/bigbadbyte/runbox/adapters/ci/app"
	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/instance"
	"github.com/bigbadbyte/runbox/adapters/ci/netfw"
	"github.com/bigbadbyte/runbox/adapters/ci/netsetup/dockernet"
	"github.com/bigbadbyte/runbox/adapters/ci/resources"
	"github.com/bigbadbyte/runbox/adapters/ci/slices"
	"github.com/bigbadbyte/runbox/adapters/ci/stage"
)

// Host-isolation names (RFC 002): -instance <name> or env
// GHA_SCALESET_INSTANCE gives this install its own set; none = gha-scaleset's.
const instanceFlag = "instance"

var instanceEnv = "GHA_SCALESET_INSTANCE"

var (
	defaultStateDir = instance.Default.StateDir // without $STATE_DIRECTORY
	runDir          = instance.Default.RunDir   // runtime files without a state dir
	switchGuard     = instance.Default.SwitchGuard
	metricNS        = "" // the instance's metric namespace; "" = the profile's
	legacyMetricNS  = "" // metrics.legacyNames' second namespace; "" = none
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
	if in.EnvAlias != "" {
		d.env = d.env.aliased(in.EnvAlias, config.EnvPrefix())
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
		"metrics.legacyNames": strconv.FormatBool(in.LegacyMetricNS != ""),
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
	metricNS, legacyMetricNS = in.MetricNS, in.LegacyMetricNS
	config.SetNamePrefix(cmpOr(in.NamePrefix, prof.NamePrefix))
	return nil
}

// alsoNS is the second metric namespace metrics.legacyNames asks for: the
// instance's previous one, if it has one.
func alsoNS(legacyNames bool) string {
	if !legacyNames {
		return ""
	}
	return legacyMetricNS
}
