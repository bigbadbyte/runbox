package inputs

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/spec"
)

const src = `on:
  workflow_dispatch:
    inputs:
      n: {type: number, default: 2}
      flag: {type: boolean}
      color: {type: choice, options: [red, blue]}
      who: {required: true, default: me}
      must: {required: false}
  workflow_call:
    inputs:
      called: {type: string, required: true}
jobs:
  a: {runs-on: x, steps: [{run: "true"}]}
`

func parse(t *testing.T) *spec.Workflow {
	t.Helper()
	w, ds := spec.Parse("w.yml", []byte(src))
	if ds.HasErrors() {
		t.Fatalf("%s", ds)
	}
	return w
}

func TestResolve(t *testing.T) {
	w := parse(t)
	got, err := Resolve(w, map[string]string{"flag": "true", "color": "blue", "called": "c", "n": "3.5"})
	if err != nil || got["n"] != 3.5 || got["flag"] != true || got["color"] != "blue" || got["who"] != "me" || got["called"] != "c" {
		t.Fatal(got, err)
	}
	if _, set := got["must"]; set {
		t.Fatal("must: no default, not given")
	}
	got, _ = Resolve(w, map[string]string{"called": "c"})
	if fmt.Sprint(got["n"]) != "2" {
		t.Fatalf("%#v", got["n"])
	}
}

func TestResolveErrors(t *testing.T) {
	w := parse(t)
	for given, want := range map[string]string{
		"x=1":     "input x: the workflow declares no such input",
		"n=x":     "not a number",
		"flag=x":  "true or false",
		"color=x": "not one of the options",
		"":        "input called: required",
	} {
		m := map[string]string{"called": "c"}
		if k, v, ok := strings.Cut(given, "="); ok {
			m[k] = v
		} else {
			delete(m, "called")
		}
		if _, err := Resolve(w, m); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", given, err)
		}
	}
}
