// Package hubrunner is `runbox run|worker|server start -runner hub -config
// <file>` (RFC 011): runbox jobs run in sandboxes of a hub built from the
// adapter's config.yaml. Every profile (the root one included) is a hub
// profile; a job goes to the first profile whose labels hold all of its
// runs-on labels, else to the root profile. runner.runtime auto and the
// precedence list resolve against a boot probe, as in the adapter.
//
// The hub is built once per process and config file (a server's workers
// share it); its sandboxes are removed with their jobs.
package hubrunner

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/bigbadbyte/runbox/cli"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/hubrun"
)

// Name is the runner's -runner name.
const Name = "hub"

// Paths inside every sandbox.
const (
	AgentPath = "/runbox/agent" // the agent binary (bind-mounted read-only)
	Workdir   = "/runbox/work"  // the job's workspace
)

// Environment the runner reads from the caller's environment.
const (
	// EnvAgent is the host path of the runbox-agent binary (default: next
	// to this executable). It must be a static Linux binary.
	EnvAgent = "RUNBOX_AGENT"
	// EnvInstance names the install (adapters/ci/instance): its container
	// prefix, state directory and runner.network default.
	EnvInstance = "RUNBOX_INSTANCE"
)

// passEnv are the caller's variables the agent gets (where actions come
// from, the box's Node and Docker).
var passEnv = []string{agent.EnvNode, agent.EnvDocker, "RUNBOX_ACTIONS_URL", "RUNBOX_ACTIONS_TOKEN"}

func init() { cli.RegisterSandboxRunner(Name, defaultFactory.runner) }

// factory builds runners over hubs it caches by instance and config file.
type factory struct {
	deps  deps
	mu    sync.Mutex
	built map[string]*built
}

var defaultFactory = &factory{deps: realDeps()}

// runner is the cli.RunnerFactory.
func (f *factory) runner(rc cli.RunContext) (exec.Runner, error) {
	if rc.Config == "" {
		return nil, errors.New("-runner hub: needs -config (the sandbox profiles)")
	}
	b, err := f.hub(rc.HostEnv[EnvInstance], rc.Config, rc.HostEnv)
	if err != nil {
		return nil, err
	}
	root, profileFor := b.root, b.profileFor
	if rc.Untrusted {
		root, profileFor = b.untrusted[b.root], b.untrustedFor
	}
	return hubrun.New(hubrun.Config{Hub: b.hub, Client: Client, Profile: root, ProfileFor: profileFor,
		Agent: AgentPath, Prefix: prefixOf(rc.RunID), File: rc.File, Source: rc.Source, Secrets: rc.Secrets,
		Workdir: Workdir, Seed: rc.Workdir, NoNative: rc.NoNative, AgentEnv: agentEnv(rc.HostEnv), Events: rc.Events,
		Caches: rc.Caches, Artifacts: rc.Artifacts, RunID: rc.RunID}), nil
}

// hub is the cached hub of (instance, path), built on first use.
func (f *factory) hub(inst, path string, env map[string]string) (*built, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	key := inst + "\x00" + abs
	f.mu.Lock()
	defer f.mu.Unlock()
	if b, ok := f.built[key]; ok {
		return b, nil
	}
	b, err := build(f.deps, inst, abs, env)
	if err != nil {
		return nil, err
	}
	if f.built == nil {
		f.built = map[string]*built{}
	}
	f.built[key] = b
	return b, nil
}

// prefixOf is the run's sandbox name prefix: short, and distinct per run
// so concurrent runs on one host never pick the same names.
func prefixOf(runID string) string {
	sum := sha256.Sum256([]byte(runID))
	return "r" + hex.EncodeToString(sum[:4])
}

// agentEnv are the passEnv variables the caller set.
func agentEnv(env map[string]string) map[string]string {
	out := map[string]string{}
	for _, k := range passEnv {
		if v, ok := env[k]; ok {
			out[k] = v
		}
	}
	return out
}

// agentHostPath is $RUNBOX_AGENT, else runbox-agent next to the executable.
func agentHostPath(d deps, env map[string]string) (string, error) {
	p := env[EnvAgent]
	if p == "" {
		exe, err := d.executable()
		if err != nil {
			return "", err
		}
		p = filepath.Join(filepath.Dir(exe), "runbox-agent")
	}
	p, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(p); err != nil {
		return "", errors.New("-runner hub: the agent binary: " + err.Error() + " (set " + EnvAgent + ")")
	}
	return p, nil
}
