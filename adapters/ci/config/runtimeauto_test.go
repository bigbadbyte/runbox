package config

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// hostWith is a prober for a host that runs only the named runtimes; it
// records what was probed.
func hostWith(have ...string) (Prober, *[]string) {
	var probed []string
	return func(n string) error {
		probed = append(probed, n)
		if slices.Contains(have, n) {
			return nil
		}
		return errors.New("missing " + n)
	}, &probed
}

func resolveYAML(t *testing.T, body string) *Resolved {
	t.Helper()
	c := Default()
	if err := LoadFile(c, write(t, volBase+body)); err != nil {
		t.Fatal(err)
	}
	r, err := ResolveFor(CapabilitiesFor("linux"), c, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

const auxTrusted = "aux:\n  trusted:\n    url: https://github.com/bigbadbyte\n    name: trusted\n    labels: [trusted]\n" +
	"    volumes: {repo: {hostPath: \"\"}, workflow: {hostPath: \"\"}}\n"

// auto picks the first allowed runtime the host runs; sysbox hosts keep
// today's default; later candidates are not probed.
func TestApplyRuntimesAuto(t *testing.T) {
	r := resolveYAML(t, "")
	if r.Profiles[0].Run.Runtime != RuntimeAuto {
		t.Fatalf("resolved %q", r.Profiles[0].Run.Runtime)
	}
	check, probed := hostWith("sysbox-runc", "runc", "host")
	if err := r.ApplyRuntimes(check); err != nil {
		t.Fatal(err)
	}
	if r.Profiles[0].Run.Runtime != "sysbox-runc" || strings.Join(*probed, ",") != "sysbox-runc" {
		t.Fatalf("runtime %q probed %v", r.Profiles[0].Run.Runtime, *probed)
	}
	r = resolveYAML(t, "runner: {allowedRuntimes: [sysbox-runc, runc]}\n")
	check, probed = hostWith("runc", "host")
	if err := r.ApplyRuntimes(check); err != nil {
		t.Fatal(err)
	}
	if r.Profiles[0].Run.Runtime != "runc" || strings.Join(*probed, ",") != "sysbox-runc,runc" {
		t.Fatalf("fallback %q probed %v", r.Profiles[0].Run.Runtime, *probed)
	}
	if r.Probe.Report() != "  sysbox-runc: missing sysbox-runc\n  runc: available\n" {
		t.Fatalf("report %q", r.Probe.Report())
	}
}

// Without an allowed runtime on the host, auto fails the boot (default
// allowedRuntimes: no silent weakening) with the probe report.
func TestApplyRuntimesAutoNone(t *testing.T) {
	r := resolveYAML(t, "")
	check, probed := hostWith("runc", "host")
	err := r.ApplyRuntimes(check)
	if err == nil || !strings.Contains(err.Error(), "default: runner.runtime auto: no runtime of runner.runtimePrecedence [sysbox-runc,runc,host] "+
		"that runner.allowedRuntimes [sysbox-runc] allows") || !strings.Contains(err.Error(), "runtime probe:\n  sysbox-runc: missing sysbox-runc") {
		t.Fatalf("err %v", err)
	}
	if strings.Join(*probed, ",") != "sysbox-runc" {
		t.Fatalf("probed %v", *probed)
	}
}

// Every profile naming a runtime the host lacks is reported at once; each
// runtime is probed once.
func TestApplyRuntimesExplicitMissing(t *testing.T) {
	r := resolveYAML(t, "runner: {runtime: runc, allowedRuntimes: [sysbox-runc, runc]}\n"+auxTrusted)
	check, probed := hostWith("sysbox-runc")
	err := r.ApplyRuntimes(check)
	if err == nil || !strings.Contains(err.Error(), "runner.runtime: runc is not available on this host") ||
		!strings.Contains(err.Error(), "aux.trusted.runner.runtime: runc is not available") || !strings.Contains(err.Error(), "runc: missing runc") {
		t.Fatalf("err %v", err)
	}
	if strings.Join(*probed, ",") != "runc" {
		t.Fatalf("probed %v", *probed)
	}
}

// A profile's features are checked against what auto picked.
func TestApplyRuntimesChecksPick(t *testing.T) {
	r := resolveYAML(t, "runner: {allowedRuntimes: [sysbox-runc, runc], sticky: {enabled: true}}\nmaxRunners: 1\n"+
		"aux:\n  big:\n    url: https://github.com/bigbadbyte\n    name: big\n    labels: [big]\n    maxRunners: 1\n"+
		"    volumes: {repo: {hostPath: /srv/repo}, workflow: {hostPath: \"\"}}\n")
	check, _ := hostWith("runc")
	err := r.ApplyRuntimes(check)
	if err == nil || !strings.Contains(err.Error(), "aux.big.volumes.repo: per-job volumes are not supported by runtime runc") {
		t.Fatalf("err %v", err)
	}
}

// -check-runtimes: every candidate and every named runtime, each once.
func TestProbeAll(t *testing.T) {
	r := resolveYAML(t, "runner: {runtimePrecedence: [runc, sysbox-runc], allowedRuntimes: [sysbox-runc, runc, host]}\n"+
		strings.Replace(auxTrusted, "labels: [trusted]", "labels: [trusted]\n    runner: {runtime: host}", 1))
	check, probed := hostWith("sysbox-runc")
	p := r.ProbeAll(check)
	if strings.Join(*probed, ",") != "runc,sysbox-runc,host" || len(p) != 3 {
		t.Fatalf("probed %v", *probed)
	}
	if err := r.ApplyRuntimes(p.Prober()); err == nil || !strings.Contains(err.Error(), "aux.trusted.runner.runtime: host is not available") {
		t.Fatalf("err %v", err)
	}
	if r.Profiles[0].Run.Runtime != "sysbox-runc" {
		t.Fatalf("root %q", r.Profiles[0].Run.Runtime)
	}
}

// A reload resolves from the boot probe; an unprobed runtime needs a restart.
func TestProbeProber(t *testing.T) {
	p := RuntimeProbe{{Name: "sysbox-runc"}}
	if err := p.Prober()("sysbox-runc"); err != nil {
		t.Fatal(err)
	}
	if err := p.Prober()("runc"); err == nil || !strings.Contains(err.Error(), "runc was not probed at start (restart to use it)") {
		t.Fatalf("err %v", err)
	}
}

func TestMayUse(t *testing.T) {
	r := resolveYAML(t, "")
	if !r.MayUse("sysbox-runc") || r.MayUse("host") || r.MayUse("runc") {
		t.Fatal("default config")
	}
	r = resolveYAML(t, "runner: {allowedRuntimes: [sysbox-runc, host]}\n")
	if !r.MayUse("host") || r.MayUse("runc") {
		t.Fatal("auto with host allowed")
	}
	r = resolveYAML(t, "runner: {runtime: runc, allowedRuntimes: [sysbox-runc, runc]}\n")
	if !r.MayUse("runc") || r.MayUse("sysbox-runc") {
		t.Fatal("explicit runc")
	}
	if (&Resolved{}).MayUse("sysbox-runc") {
		t.Fatal("no profiles")
	}
	empty := &Resolved{Profiles: []Profile{{ID: DefaultProfile, Config: &Config{Run: RunnerConfig{Runtime: RuntimeAuto}}}}}
	if !empty.MayUse("sysbox-runc") || empty.MayUse("runc") {
		t.Fatal("no root config: the defaults")
	}
}

func TestRuntimePrecedenceValidation(t *testing.T) {
	for body, want := range map[string]string{
		"runner: {runtimePrecedence: []}\n":                                     "runner.runtimePrecedence: needs at least one runtime",
		"runner: {runtimePrecedence: [kata]}\n":                                 `runner.runtimePrecedence: "kata" is not one of host|runc|sysbox-runc`,
		"runner: {runtimePrecedence: [runc, runc]}\n":                           `runner.runtimePrecedence: "runc" listed twice`,
		"runner: {runtimePrecedence: [runc], allowedRuntimes: [sysbox-runc]}\n": "runner.runtime: auto, but runner.runtimePrecedence [runc] and runner.allowedRuntimes [sysbox-runc] share no runtime",
		"runner: {runtime: bogus}\n":                                            `runner.runtime: "bogus" is not one of host|runc|sysbox-runc`,
	} {
		if err := resolveBody(t, CapabilitiesFor("linux"), body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want %q, got %v", body, want, err)
		}
	}
	if err := resolveBody(t, CapabilitiesFor("linux"), "runner: {runtimePrecedence: [runc], allowedRuntimes: [runc], runtime: sysbox-runc}\n"); err == nil {
		t.Error("explicit sysbox-runc not allowed: want an error")
	}
}

// Profile-level overrides work, and the root profile's key is root-only.
func TestRuntimePrecedenceRootOnly(t *testing.T) {
	err := resolveBody(t, CapabilitiesFor("linux"), strings.Replace(auxTrusted, "labels: [trusted]", "labels: [trusted]\n    runner: {runtimePrecedence: [runc]}", 1))
	if err == nil || !strings.Contains(err.Error(), "runtimePrecedence") {
		t.Fatalf("aux runtimePrecedence: %v", err)
	}
}
