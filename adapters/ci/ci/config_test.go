package ci

import (
	"slices"
	"testing"
)

func TestWatch(t *testing.T) {
	t.Cleanup(func() {
		mu.Lock()
		delete(drivers, "zz-w1")
		delete(drivers, "zz-w2")
		watchers = nil
		mu.Unlock()
	})
	Register(nopDriver{"zz-w1"})
	var seen []string
	Watch(func(d Driver) { seen = append(seen, d.Name()) })
	Register(nopDriver{"zz-w2"})
	if !slices.Contains(seen, "zz-w1") || seen[len(seen)-1] != "zz-w2" {
		t.Fatalf("seen %v", seen)
	}
}
