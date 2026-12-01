package runtime

import (
	"sort"
	"strings"
)

// RunnerEnv builds the runner env (every backend: what the runner image
// reads) in a fixed order: driver env (sorted by
// key), registry mirror, registry cache, volume env, job slot env.
func RunnerEnv(s RunnerSpec) []string {
	var env []string
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, k+"="+s.Env[k])
	}
	if s.RegistryMirror != "" {
		env = append(env, "DOCKERD_REGISTRY_MIRROR="+s.RegistryMirror)
	}
	env = append(env, RegistryCacheEnv(s.RegistryCache)...)
	for _, vm := range s.Mounts {
		if vm.Env != "" {
			env = append(env, vm.Env+"="+vm.Target)
		}
	}
	env = append(env, jobSlotEnv(s.JobSlots)...)
	if len(s.DNS) > 0 {
		// read by the entrypoint: "dns" in the runner's own daemon.json
		env = append(env, "GHA_RUNNER_DNS="+strings.Join(s.DNS, ","))
	}
	return env
}

// RegistryCacheEnv returns the registry cache client env, or nil unless URL,
// token and registries are all set.
func RegistryCacheEnv(g CacheSpec) []string {
	if g.URL == "" || g.Token == "" || len(g.Registries) == 0 {
		return nil
	}
	return []string{"GHA_REGISTRY_CACHE_URL=" + g.URL, "GHA_REGISTRY_CACHE_TOKEN=" + g.Token,
		"GHA_REGISTRY_CACHE_REGISTRIES=" + strings.Join(g.Registries, ","),
		// runner images built before 0.6.0 read the old names
		"GHA_GATEWAY_URL=" + g.URL, "GHA_GATEWAY_TOKEN=" + g.Token,
		"GHA_GATEWAY_REGISTRIES=" + strings.Join(g.Registries, ",")}
}

// jobSlotEnv returns RUNNER_<KIND>_DIR per job slot plus
// GHA_SCALESET_JOB_MOUNTS listing all slot mounts (nil without slots).
// (Runner image contract, renamed in RBX-001 phase 5.)
func jobSlotEnv(slots []JobSlot) []string {
	var env, waitFor []string
	for _, js := range slots {
		env = append(env, "RUNNER_"+strings.ToUpper(js.Kind)+"_DIR="+js.Mount)
		waitFor = append(waitFor, js.Mount)
	}
	if len(waitFor) > 0 {
		// read by the job-started hook: mounts that must be attached before step 1
		env = append(env, "GHA_SCALESET_JOB_MOUNTS="+strings.Join(waitFor, ":"))
	}
	return env
}
