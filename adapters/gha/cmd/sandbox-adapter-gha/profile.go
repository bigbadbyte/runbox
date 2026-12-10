package main

import (
	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/jobvol"
	"github.com/bigbadbyte/runbox/adapters/gha/profile"
	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
)

// prof is this binary's CI profile (RFC 002): the GitHub one.
var prof = profile.GitHub

// applied is the profile applyProfile last set (zero: none yet).
var applied profile.Profile

// applyProfile sets p's user-visible names in every package that uses one.
// Call before selectInstance (the instance env name is the profile's).
func applyProfile(p profile.Profile) error {
	if p == applied {
		return nil
	}
	if err := p.Validate(); err != nil {
		return err
	}
	if err := config.SetEnvPrefix(p.EnvPrefix); err != nil {
		return err
	}
	config.SetNamePrefix(p.NamePrefix)
	if names := ci.Names(); len(names) > 0 {
		config.Drivers = names
	}
	if err := config.SetDefaults(map[string]string{"driver": p.DefaultDriver}); err != nil {
		return err
	}
	app.SetLabelPrefix(p.LabelPrefix)
	scaler.PhasesFile = p.PhasesFile
	jobvol.EnvMounts = p.Env("JOB_MOUNTS")
	envDocFile, instanceEnv = p.Env("CONFIG_DOC"), p.Env("INSTANCE")
	prof, applied = p, p
	return nil
}
