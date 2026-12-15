package config

import (
	"strings"
	"testing"
)

// ResolveLocal needs no driver, url or credentials; every profile is
// active and the rest is checked as usual.
func TestResolveLocal(t *testing.T) {
	c := Default()
	doc := "driver: nope\naux:\n  big:\n    labels: [big]\n    runner: {resources: {max: {cpus: 2}}}\n"
	if err := LoadBytes(c, []byte(doc), "c"); err != nil {
		t.Fatal(err)
	}
	res, err := ResolveLocal(c, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(res.Names(), ","); got != "default,big" {
		t.Fatal(got)
	}
	bad := Default()
	if err := LoadBytes(bad, []byte("runner: {image: \"\"}\n"), "c"); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveLocal(bad, nil, nil); err == nil || !strings.Contains(err.Error(), "runner.image") {
		t.Fatal(err)
	}
	same := Default()
	if err := LoadBytes(same, []byte("aux:\n  a: {}\n  b: {}\n"), "c"); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveLocal(same, nil, nil); err != nil {
		t.Fatal("local profiles share the url and name:", err)
	}
}
