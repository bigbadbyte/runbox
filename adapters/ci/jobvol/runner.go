package jobvol

import (
	"strings"

	"github.com/bigbadbyte/runbox"
)

// Manager does the root operations of per-job volumes: Set directly (as
// root), privhelper.Client through the root helper.
type Manager interface {
	Prepare(runner string) error
	Attach(runner, kind string, key []string, pid int) (string, error)
	Release(runner string) error
	Slots() ([]string, error)
}

var _ Manager = Set{}

// EnvMounts lists the slot mounts the image's job-started hook waits for
// before the first step (gha-scaleset's name; RFC 002: a CI profile's
// own, set once at startup).
var EnvMounts = "GHA_SCALESET_JOB_MOUNTS"

// RunnerSpec is the runner's slot mounts (receiving, so the later attach
// shows up inside) and env: RUNNER_<KIND>_DIR per kind plus EnvMounts
// (gha-scaleset's jobSlotEnv).
func RunnerSpec(vols []Volume, runner string) ([]sandbox.Mount, []string) {
	if len(vols) == 0 {
		return nil, nil
	}
	var ms []sandbox.Mount
	var env, wait []string
	for _, v := range vols {
		ms = append(ms, sandbox.Mount{Source: SlotDir(v.Base, runner), Target: v.Mount, Receive: true})
		env = append(env, "RUNNER_"+strings.ToUpper(v.Kind)+"_DIR="+v.Mount)
		wait = append(wait, v.Mount)
	}
	return ms, append(env, EnvMounts+"="+strings.Join(wait, ":"))
}
