package profile

import "testing"

func TestGitHub(t *testing.T) {
	if err := GitHub.Validate(); err != nil {
		t.Fatal(err)
	}
	if GitHub.Label("contract") != "io.bbb.gha-scaleset.contract" || GitHub.Env("JOB_MOUNTS") != "GHA_SCALESET_JOB_MOUNTS" {
		t.Fatal(GitHub.Label("contract"), GitHub.Env("JOB_MOUNTS"))
	}
}

func TestValidate(t *testing.T) {
	ok := Profile{Binary: "ci-test", MetricNS: "ci_test", EnvPrefix: "CITEST_", LabelPrefix: "io.example.ci.",
		PhasesFile: "/run/ci-phases", NamePrefix: "ci-", DefaultDriver: "fake"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := []func(*Profile){
		func(p *Profile) { p.Binary = "" },
		func(p *Profile) { p.MetricNS = "ci-test" },
		func(p *Profile) { p.EnvPrefix = "CITEST" },
		func(p *Profile) { p.LabelPrefix = "io.example" },
		func(p *Profile) { p.NamePrefix = "ci" },
		func(p *Profile) { p.DefaultDriver = "Fake" },
		func(p *Profile) { p.PhasesFile = "run/x" },
	}
	for i, f := range bad {
		p := ok
		f(&p)
		if err := p.Validate(); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
}
