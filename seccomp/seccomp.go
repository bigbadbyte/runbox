// Package seccomp turns a Docker-format seccomp profile into the OCI
// runtime spec's linux.seccomp section (RFC 056). A seccomp filter is a
// kernel list of the system calls a process may make; a call not allowed
// fails (EPERM by default) instead of reaching the kernel code behind it.
//
// Docker's profile format adds conditions per rule (CPU architecture, held
// capabilities, minimum kernel), which Docker resolves before it hands the
// filter to runc. Resolve does the same for a given Env, so a backend that
// writes its own OCI spec gets the filter Docker would have applied.
//
// The built-in default (default.json) is moby's default profile, copied from
// github.com/moby/profiles (seccomp/default.json, commit a0fa708,
// 2026-11-20): default action SCMP_ACT_ERRNO (EPERM), allow-list. Without
// capabilities it refuses, among others, unshare, setns, mount, keyctl,
// add_key, bpf, kexec_load and the kernel-module calls.
package seccomp

import (
	_ "embed" // the default profile
	"encoding/json"
	"errors"
	"fmt"
)

// DefaultJSON is the built-in default profile (moby default).
//
//go:embed default.json
var DefaultJSON []byte

// Actions used by the profiles.
const (
	ActAllow = "SCMP_ACT_ALLOW"
	ActErrno = "SCMP_ACT_ERRNO"
)

// Profile is a seccomp profile in Docker's JSON format.
type Profile struct {
	DefaultAction   string    `json:"defaultAction"`
	DefaultErrnoRet *uint     `json:"defaultErrnoRet,omitempty"`
	Architectures   []string  `json:"architectures,omitempty"`
	ArchMap         []ArchMap `json:"archMap,omitempty"`
	Syscalls        []Rule    `json:"syscalls"`
}

// ArchMap is a native architecture and the sub-architectures it also runs.
type ArchMap struct {
	Arch    string   `json:"architecture"`
	SubArch []string `json:"subArchitectures"`
}

// Rule is one syscall rule with Docker's conditions.
type Rule struct {
	Names    []string `json:"names"`
	Action   string   `json:"action"`
	ErrnoRet *uint    `json:"errnoRet,omitempty"`
	Args     []Arg    `json:"args,omitempty"`
	Includes Filter   `json:"includes"`
	Excludes Filter   `json:"excludes"`
}

// Filter is a rule condition. In Includes every set field must match; in
// Excludes any match drops the rule.
type Filter struct {
	Arches    []string `json:"arches,omitempty"`
	Caps      []string `json:"caps,omitempty"`
	MinKernel string   `json:"minKernel,omitempty"`
}

// Arg is a condition on one syscall argument.
type Arg struct {
	Index    uint   `json:"index"`
	Value    uint64 `json:"value"`
	ValueTwo uint64 `json:"valueTwo,omitempty"`
	Op       string `json:"op"`
}

// Linux is the OCI runtime spec's linux.seccomp section.
type Linux struct {
	DefaultAction   string    `json:"defaultAction"`
	DefaultErrnoRet *uint     `json:"defaultErrnoRet,omitempty"`
	Architectures   []string  `json:"architectures,omitempty"`
	Syscalls        []Syscall `json:"syscalls,omitempty"`
}

// Syscall is one resolved OCI syscall rule.
type Syscall struct {
	Names    []string `json:"names"`
	Action   string   `json:"action"`
	ErrnoRet *uint    `json:"errnoRet,omitempty"`
	Args     []Arg    `json:"args,omitempty"`
}

// Parse reads a Docker-format profile. It needs a default action; a profile
// in plain OCI form (architectures, no conditions) is accepted as well.
func Parse(data []byte) (Profile, error) {
	var p Profile
	if err := json.Unmarshal(data, &p); err != nil {
		return Profile{}, fmt.Errorf("seccomp profile: %w", err)
	}
	if p.DefaultAction == "" {
		return Profile{}, errors.New("seccomp profile: no defaultAction")
	}
	for i, r := range p.Syscalls {
		if len(r.Names) == 0 || r.Action == "" {
			return Profile{}, fmt.Errorf("seccomp profile: rule %d needs names and an action", i)
		}
	}
	return p, nil
}

// Default is the parsed built-in profile.
func Default() Profile {
	p, err := Parse(DefaultJSON)
	if err != nil {
		panic(err) // embedded and tested
	}
	return p
}

// Restrictive reports whether p blocks anything: it is narrower than "allow
// all" (property syscall_filter).
func (p Profile) Restrictive() bool {
	if p.DefaultAction != ActAllow {
		return true
	}
	for _, r := range p.Syscalls {
		if r.Action != ActAllow {
			return true
		}
	}
	return false
}
