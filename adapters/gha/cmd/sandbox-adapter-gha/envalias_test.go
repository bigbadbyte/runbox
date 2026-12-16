package main

import (
	"slices"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/instance"
)

func mapEnv(m map[string]string) envSource {
	return envSource{
		lookup: func(k string) (string, bool) { v, ok := m[k]; return v, ok },
		environ: func() []string {
			var out []string
			for k, v := range m {
				out = append(out, k+"="+v)
			}
			slices.Sort(out)
			return out
		},
	}
}

// runbox 1.0's RUNBOX_<KEY> wins over GHA_SCALESET_<KEY>; others pass.
func TestEnvAlias(t *testing.T) {
	e := mapEnv(map[string]string{"RUNBOX_TOKEN": "new", "GHA_SCALESET_TOKEN": "old", "GHA_SCALESET_NAME": "n",
		"RUNBOX_AUX_BIG_MAXRUNNERS": "2", "PATH": "/bin"}).aliased("RUNBOX_", "GHA_SCALESET_")
	for k, want := range map[string]string{"GHA_SCALESET_TOKEN": "new", "GHA_SCALESET_NAME": "n", "PATH": "/bin"} {
		if v, _ := e.lookup(k); v != want {
			t.Errorf("%s = %q, want %q", k, v, want)
		}
	}
	if _, ok := e.lookup("GHA_SCALESET_URL"); ok {
		t.Error("unset key found")
	}
	got := e.environ()
	want := []string{"GHA_SCALESET_AUX_BIG_MAXRUNNERS=2", "GHA_SCALESET_NAME=n", "PATH=/bin", "GHA_SCALESET_TOKEN=new"}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("environ %v, want %v", got, want)
	}
}

func TestRunbox1ReadsRunboxEnv(t *testing.T) {
	t.Cleanup(func() { _ = applyInstance(instance.Default) })
	d := deps{env: mapEnv(map[string]string{"RUNBOX_TOKEN": "t"})}
	if err := selectInstance([]string{"-instance", "runbox1"}, &d); err != nil {
		t.Fatal(err)
	}
	if v, _ := d.env.lookup("GHA_SCALESET_TOKEN"); v != "t" {
		t.Fatalf("GHA_SCALESET_TOKEN = %q", v)
	}
	d = deps{env: mapEnv(map[string]string{"RUNBOX_TOKEN": "t"})}
	if err := selectInstance(nil, &d); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.env.lookup("GHA_SCALESET_TOKEN"); ok {
		t.Fatal("default instance reads RUNBOX_*")
	}
}
