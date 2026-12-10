package config

import "testing"

func TestSetDefaults(t *testing.T) {
	saved := append([]option(nil), options...)
	t.Cleanup(func() { copy(options, saved) })
	if err := SetDefaults(map[string]string{"runner.network": "dev-ci", "nope": "x"}); err == nil {
		t.Fatal("unknown key accepted")
	}
	if err := SetDefaults(map[string]string{"runner.network": "dev-ci", "maxRunners": "many"}); err == nil {
		t.Fatal("bad value accepted")
	}
	if Default().Run.Network != "gha-ci" {
		t.Fatal("a refused call changed defaults")
	}
	if err := SetDefaults(map[string]string{"runner.network": "dev-ci"}); err != nil {
		t.Fatal(err)
	}
	if got := Default().Run.Network; got != "dev-ci" {
		t.Fatal(got)
	}
}
