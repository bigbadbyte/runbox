package sandbox

import (
	"fmt"
	"strings"
)

// Property is an isolation guarantee a backend provides (RFC 056 §Properties).
// There is no ranking between backends: policy states the properties it
// requires and selection compares sets.
type Property string

// PropertySet is a set of isolation properties.
type PropertySet = Set[Property]

const (
	// PropUserNS: root inside the sandbox is an unprivileged uid on the host.
	PropUserNS Property = "userns"
	// PropTenantUIDIsolation: each owner/tenant maps to its own host uid range.
	PropTenantUIDIsolation Property = "tenant_uid_isolation"
	// PropSyscallFilter: a seccomp filter narrower than "allow all" is applied.
	PropSyscallFilter Property = "syscall_filter"
	// PropHostKernelShielded: workload syscalls do not reach the host kernel
	// directly (user-space kernel or guest kernel).
	PropHostKernelShielded Property = "host_kernel_shielded"
	// PropHardwareBoundary: the workload runs in a VM.
	PropHardwareBoundary Property = "hardware_boundary"
	// PropNestedDocker: an inner dockerd works without privilege.
	PropNestedDocker Property = "nested_docker"
	// PropNestedNamespaces: unshare/bwrap-style namespaces work inside.
	PropNestedNamespaces Property = "nested_namespaces"
	// PropHostNetwork: network "host" is possible.
	PropHostNetwork Property = "host_network"
)

// knownProperties is the vocabulary accepted in configuration. A new
// property is one constant plus one entry here.
var knownProperties = NewSet(
	PropUserNS, PropTenantUIDIsolation, PropSyscallFilter, PropHostKernelShielded,
	PropHardwareBoundary, PropNestedDocker, PropNestedNamespaces, PropHostNetwork,
)

// KnownProperties returns every property name the module understands.
func KnownProperties() PropertySet { return knownProperties }

// hardened is the reference default (RFC 056, decided 2026-11-23).
var hardened = NewSet(PropUserNS, PropTenantUIDIsolation, PropSyscallFilter)

// presets are named property sets so configuration stays short. Adding a
// backend never changes a preset.
var presets = map[string]PropertySet{
	"trusted":   NewSet[Property](),
	"hardened":  hardened,
	"untrusted": hardened.Union(NewSet(PropHostKernelShielded)),
	"ci-build":  NewSet(PropUserNS, PropNestedDocker),
}

// Preset returns the property set of a named preset.
func Preset(name string) (PropertySet, bool) {
	p, ok := presets[strings.TrimSpace(name)]
	return p, ok
}

// PresetNames lists the preset names, sorted.
func PresetNames() []string {
	names := make([]string, 0, len(presets))
	for n := range presets {
		names = append(names, n)
	}
	return NewSet(names...).Items()
}

// ParseRequirement turns a configured requirement — preset names and/or
// property names — into a property set. Unknown names are an error, so a
// typo never silently weakens the requirement.
func ParseRequirement(items ...string) (PropertySet, error) {
	out := NewSet[Property]()
	var unknown []string
	for _, raw := range items {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if p, ok := presets[name]; ok {
			out = out.Union(p)
			continue
		}
		if knownProperties.Has(Property(name)) {
			out = out.Union(NewSet(Property(name)))
			continue
		}
		unknown = append(unknown, name)
	}
	if len(unknown) > 0 {
		return PropertySet{}, fmt.Errorf("%w: unknown isolation requirement %q (presets %v, properties %v)",
			ErrInvalidSpec, unknown, PresetNames(), knownProperties)
	}
	return out, nil
}

// Require combines requirement levels (deployment, tenant, workflow…). Each
// level can only add properties: the result is the union.
func Require(levels ...PropertySet) PropertySet {
	return NewSet[Property]().Union(levels...)
}
