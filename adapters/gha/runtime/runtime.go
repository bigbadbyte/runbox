// Package runtime is the registry of runner runtimes (`runner.runtime`):
// each name with what it can do. It is gha-scaleset's internal/runtime
// registry (rfc GHA-022) without the backends: in the adapter a runtime is
// a sandbox module backend, wired by app. Config reads only the registry,
// and rejects features a runtime lacks, naming the key. A runtime declares
// only what the adapter has ported for it, so a config that needs more
// fails at load instead of silently running without it.
package runtime

import (
	"fmt"
	"sort"
	"sync"
)

// Isolation is how a runner is separated from the host.
type Isolation string

// Isolation levels.
const (
	IsolationContainerUserns Isolation = "container+userns" // user namespace: root inside is not root outside
	IsolationContainer       Isolation = "container"        // namespaces only (e.g. privileged runc)
	IsolationProcess         Isolation = "process"          // runner on the host (sandbox only)
	IsolationVM              Isolation = "vm"               // own kernel (kata, microvm, kvm)
)

// Capabilities is what a runtime can do (gha-scaleset's runtime.Capabilities).
type Capabilities struct {
	Isolation        Isolation
	HostKernel       bool // job processes live in the host kernel
	NestedDocker     bool // dockerd inside the runner
	NestedNamespaces bool // bwrap-style user/mount/pid namespaces inside the job
	LiveVolumes      bool // per-job volumes attached after start
	StartVolumes     bool // shared/extra volumes at start
	NoexecVolumes    bool // noexec/nosuid/nodev honoured on volumes
	DiskCap          bool // runner.resources.max.diskMB
	ClonedVolumes    bool // volumes with source.clone (rfc GHA-032)
	Floors           bool // rfc GHA-011 cpu.weight / memory.low
	IOLimits         bool // bandwidth/IOPS limits
	Stats            bool // per-runner resource metrics
	Sticky           bool // runner.sticky (rfc GHA-026)
	DaemonRoot       bool // runner starts need root (mounts, units)
}

var (
	mu   sync.RWMutex
	caps = map[string]Capabilities{}
)

// Register adds a runtime. A duplicate name panics (a wiring bug).
func Register(name string, c Capabilities) {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := caps[name]; dup {
		panic(fmt.Sprintf("runtime: duplicate runtime %s", name))
	}
	caps[name] = c
}

// CapabilitiesOf returns a registered runtime's capabilities.
func CapabilitiesOf(name string) (Capabilities, bool) {
	mu.RLock()
	defer mu.RUnlock()
	c, ok := caps[name]
	return c, ok
}

// Names lists the registered runtimes, sorted.
func Names() []string {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]string, 0, len(caps))
	for n := range caps {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
