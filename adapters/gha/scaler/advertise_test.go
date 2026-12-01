package scaler

import (
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/hub"
)

var _ ci.CapacityAdvertiser = (*Scaler)(nil)

// What the scale set advertises: what it holds plus what fits, within maxRunners.
func TestAdvertised(t *testing.T) {
	for _, c := range []struct {
		name                  string
		committed, fits, maxR int
		want                  int
	}{
		{"room for more", 3, 4, 20, 7},
		{"full host holds what it has", 5, 0, 20, 5},
		{"capped by maxRunners", 18, 10, 20, 20},
		{"no admission: maxRunners", 2, -1, 20, 20},
		{"holds more than max (shrunk config)", 25, 0, 20, 25},
	} {
		if got := advertised(c.committed, c.fits, c.maxR); got != c.want {
			t.Errorf("%s: advertised(%d, %d, %d) = %d, want %d", c.name, c.committed, c.fits, c.maxR, got, c.want)
		}
	}
}

// Without Fits the scaler advertises maxRunners and reports nothing.
func TestCapacityOff(t *testing.T) {
	f := newFixture(t, nil)
	if c := f.sc.Capacity(); c != 3 {
		t.Fatalf("off: maxRunners (3), got %d", c)
	}
	if st := f.sc.Stats(); st.Advertised != 0 {
		t.Fatalf("off: no advertised gauge, got %d", st.Advertised)
	}
}

// The advertised capacity follows what fits: runners held plus free slots,
// never below the jobs it was given.
func TestCapacityFollowsTheHost(t *testing.T) {
	free := 2
	f := newFixture(t, func(o *Options, _ *hub.Config) {
		o.MaxRunners = 10
		o.Fits = func() int { return free }
	})
	f.sc.SetOnline(true)
	if c := f.sc.Capacity(); c != 2 {
		t.Fatalf("empty host, 2 fit: 2, got %d", c)
	}
	f.event(ci.Event{Demand: 1})
	free = 1
	if c := f.sc.Capacity(); c != 2 {
		t.Fatalf("1 runner + 1 fits: 2, got %d", c)
	}
	free = 0
	f.event(ci.Event{Demand: 3}) // 1 runner, 3 jobs given
	if c := f.sc.Capacity(); c != 3 {
		t.Fatalf("full host: never below the 3 jobs given, got %d", c)
	}
	if st := f.sc.Stats(); st.Advertised != 3 {
		t.Fatalf("stats %+v", st)
	}
}
