package config

// Isolation precedence (RFC 011): runner.runtime auto picks, per profile,
// the first runtime of the root runner.runtimePrecedence that the host can
// run and the root runner.allowedRuntimes allows. Config can't know what
// the host runs: Resolve keeps auto, the binary probes the runtimes once at
// boot and ApplyRuntimes swaps auto for the pick, failing the boot when a
// profile names (or auto finds) nothing runnable.

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// RuntimeAuto is runner.runtime's "pick the strongest runnable" value.
const RuntimeAuto = "auto"

// DefaultRuntimePrecedence is runner.runtimePrecedence's default:
// strongest isolation first.
var DefaultRuntimePrecedence = []string{"sysbox-runc", "runc", "host"}

// RuntimeStatus is one runtime's probe result: Err nil = the host runs it.
type RuntimeStatus struct {
	Name string
	Err  error
}

// RuntimeProbe is the boot probe, in probe order.
type RuntimeProbe []RuntimeStatus

// Report is one line per runtime: "name: available" or "name: <why not>".
func (p RuntimeProbe) Report() string {
	var b strings.Builder
	for _, s := range p {
		if s.Err == nil {
			fmt.Fprintf(&b, "  %s: available\n", s.Name)
		} else {
			fmt.Fprintf(&b, "  %s: %v\n", s.Name, s.Err)
		}
	}
	return b.String()
}

// Prober checks that the host can run a runtime (nil = it can).
type Prober func(name string) error

// MayUse: some profile names rt, or is on auto and could pick it
// (rt allowed and in the precedence list). Set up for it before the probe.
func (r *Resolved) MayUse(rt string) bool {
	for _, p := range r.Profiles {
		if p.Run.Runtime == rt || (p.Run.Runtime == RuntimeAuto && slices.Contains(r.precedence(), rt) && slices.Contains(r.allowed(), rt)) {
			return true
		}
	}
	return false
}

func (r *Resolved) precedence() []string {
	if r.rootCfg == nil || len(r.rootCfg.Run.RuntimePrecedence) == 0 {
		return DefaultRuntimePrecedence
	}
	return r.rootCfg.Run.RuntimePrecedence
}

func (r *Resolved) allowed() []string {
	if r.rootCfg == nil {
		return []string{DefaultRuntimePrecedence[0]}
	}
	return r.rootCfg.Run.AllowedRuntimes
}

// prober probes each runtime once, recording the results in order.
type prober struct {
	check Prober
	probe RuntimeProbe
}

func (p *prober) available(name string) bool {
	if i := slices.IndexFunc(p.probe, func(s RuntimeStatus) bool { return s.Name == name }); i >= 0 {
		return p.probe[i].Err == nil
	}
	err := p.check(name)
	p.probe = append(p.probe, RuntimeStatus{Name: name, Err: err})
	return err == nil
}

// pick is what auto resolves to: the first runtime in precedence that is
// allowed and available. Runtimes after it are not probed.
func (p *prober) pick(precedence, allowed []string) (string, error) {
	for _, n := range precedence {
		if slices.Contains(allowed, n) && p.available(n) {
			return n, nil
		}
	}
	return "", fmt.Errorf("runner.runtime auto: no runtime of runner.runtimePrecedence [%s] that runner.allowedRuntimes [%s] allows is available on this host",
		strings.Join(precedence, ","), strings.Join(allowed, ","))
}

// ProbeAll probes every runtime of the precedence list and every runtime a
// profile names (-check-runtimes): the full report, not only what boot needs.
func (r *Resolved) ProbeAll(check Prober) RuntimeProbe {
	p := &prober{check: check}
	for _, n := range r.precedence() {
		p.available(n)
	}
	for _, pr := range r.Profiles {
		if pr.Run.Runtime != RuntimeAuto {
			p.available(pr.Run.Runtime)
		}
	}
	return p.probe
}

// ApplyRuntimes probes what the profiles need (each runtime once) and
// resolves every profile's runner.runtime: auto becomes the pick, then
// checked like an explicit runtime; an explicit runtime must be available.
// All failures come back at once, with the probe report. r.Probe keeps the
// results.
func (r *Resolved) ApplyRuntimes(check Prober) error {
	p := &prober{check: check}
	var errs []error
	for _, pr := range r.Profiles {
		if n := pr.Run.Runtime; n != RuntimeAuto && !p.available(n) {
			errs = append(errs, fmt.Errorf("%s: %s is not available on this host", profileKey(pr.ID, "runner.runtime"), n))
		}
	}
	if r.usesAuto() {
		pick, err := p.pick(r.precedence(), r.allowed())
		for _, pr := range r.Profiles {
			if pr.Run.Runtime != RuntimeAuto {
				continue
			}
			if err != nil {
				errs = append(errs, prefixErr(profilePath(pr.ID), err))
				continue
			}
			pr.Run.Runtime = pick
			errs = append(errs, r.caps.checkBackend(pr.ID, pr.Config, pick)...)
		}
	}
	r.Probe = p.probe
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("%w\nruntime probe:\n%s", errors.Join(errs...), strings.TrimRight(p.probe.Report(), "\n"))
}

func (r *Resolved) usesAuto() bool {
	return slices.ContainsFunc(r.Profiles, func(p Profile) bool { return p.Run.Runtime == RuntimeAuto })
}

// Prober answers from the recorded probe: a runtime the boot didn't probe
// is reported as such (a reload can't start probing; restart instead).
func (p RuntimeProbe) Prober() Prober {
	return func(name string) error {
		i := slices.IndexFunc(p, func(s RuntimeStatus) bool { return s.Name == name })
		if i < 0 {
			return fmt.Errorf("%s was not probed at start (restart to use it)", name)
		}
		return p[i].Err
	}
}

// profileKey is key as named in profile id ("aux.<id>.key" for aux).
func profileKey(id, key string) string {
	if id == DefaultProfile {
		return key
	}
	return "aux." + id + "." + key
}

// expectedRuntime is rt, or for auto what it picks on a host that runs
// everything: the runtime the config checks hold auto to before the boot
// probe ("" = none, reported by checkAutoPossible).
func expectedRuntime(root *Config, rt string) string {
	if rt != RuntimeAuto {
		return rt
	}
	for _, n := range root.Run.RuntimePrecedence {
		if slices.Contains(root.Run.AllowedRuntimes, n) {
			return n
		}
	}
	return ""
}

// checkAutoPossible: a profile on auto needs a runtime that is both in
// runner.runtimePrecedence and in runner.allowedRuntimes.
func checkAutoPossible(root *Config, profile string, c *Config) error {
	if c.Run.Runtime != RuntimeAuto || expectedRuntime(root, RuntimeAuto) != "" {
		return nil
	}
	return fmt.Errorf("%s: auto, but runner.runtimePrecedence [%s] and runner.allowedRuntimes [%s] share no runtime",
		profileKey(profile, "runner.runtime"), strings.Join(root.Run.RuntimePrecedence, ","), strings.Join(root.Run.AllowedRuntimes, ","))
}

// checkPrecedence: root runner.runtimePrecedence names registered runtimes
// (or a standard one this build lacks: the probe reports it unavailable),
// each once, and is not empty.
func checkPrecedence(prec []string) []error {
	if len(prec) == 0 {
		return []error{errors.New("runner.runtimePrecedence: needs at least one runtime")}
	}
	var errs []error
	for i, n := range prec {
		if _, ok := capabilitiesOf(n); !ok && !slices.Contains(DefaultRuntimePrecedence, n) {
			errs = append(errs, fmt.Errorf("runner.runtimePrecedence: %q is not one of %s", n, registeredNames()))
		} else if slices.Index(prec, n) < i {
			errs = append(errs, fmt.Errorf("runner.runtimePrecedence: %q listed twice", n))
		}
	}
	return errs
}
