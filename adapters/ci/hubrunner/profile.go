package hubrunner

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/ci/app"
	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/hub"
)

// profileOf is profile p as an exec-mode hub profile: the runner's image,
// network, limits and lifetime, the agent mounted read-only, extra
// volumes offered by name (a job binds them with volumes:), and the
// overrides a runbox job may ask for: an image of runner.jobImages and
// resources up to runner.resources.max.
func profileOf(p config.Profile, rt app.Runtime, agentPath string) hub.Profile {
	r := p.Run
	mx := r.Resources.Max
	return hub.Profile{
		Backends:    []string{rt.Backend},
		Mode:        hub.ModeExec,
		Image:       r.Image,
		Network:     sandbox.Network(r.Network),
		Mounts:      []sandbox.Mount{{Source: agentPath, Target: AgentPath, ReadOnly: true}},
		Volumes:     volumesOf(p.Volumes),
		Resources:   hub.Resources{CPUs: mx.CPUs, MemoryMB: mx.MemoryMB, Pids: mx.Pids},
		Max:         r.Timeouts.Lifetime.Duration,
		StopGrace:   r.Timeouts.Stop.Duration,
		Overridable: hub.Overrides{Fields: overrides(r)},
	}
}

// untrustedOf is p for untrusted runs (fork pull requests, Q32): the
// untrusted preset is required, so only a backend that has it may run the
// job (any registered one, else the job fails saying why); no host
// volumes.
func untrustedOf(p hub.Profile, backends []string) hub.Profile {
	req, _ := sandbox.Preset(UntrustedPreset)
	p.Require = sandbox.Require(p.Require, req)
	p.Backends = backends
	p.Volumes = nil
	return p
}

// UntrustedPreset is the isolation preset untrusted runs require.
const UntrustedPreset = "untrusted"

// untrustedName is profile id's untrusted twin's hub name: "<name>_u"
// ("_" is never in a profile's own name), shortened with a hash past the
// hub's 32 characters.
func untrustedName(id string) string {
	n := app.NamesOf(id).Profile + "_u"
	if len(n) > maxHubName {
		sum := sha256.Sum256([]byte(id))
		n = n[:maxHubName-11] + "-" + hex.EncodeToString(sum[:4]) + "_u"
	}
	return n
}

// maxHubName is the hub's limit on profile names.
const maxHubName = 32

// volumesOf are the extra directory volumes, by name; read-only unless
// their mode has w.
func volumesOf(v config.VolumesConfig) map[string]hub.HostVolume {
	out := map[string]hub.HostVolume{}
	for _, x := range v.Extra() {
		o, err := x.Mount(false)
		out[x.Name] = hub.HostVolume{Path: x.HostPath, ReadOnly: err != nil || o.ReadOnly}
	}
	return out
}

// overrides: the images and resources a job may choose.
func overrides(r config.RunnerConfig) map[string]hub.Bound {
	out := map[string]hub.Bound{"image": {Allow: append([]string{r.Image}, slices.DeleteFunc(slices.Clone(r.JobImages), func(s string) bool {
		return s == r.Image
	})...)}}
	mx := r.Resources.Max
	for key, v := range map[string]float64{"resources.cpus": mx.CPUs, "resources.memoryMB": float64(mx.MemoryMB), "resources.pids": float64(mx.Pids)} {
		if v > 0 {
			out[key] = hub.Bound{Max: strconv.FormatFloat(v, 'f', -1, 64)}
		}
	}
	return out
}
