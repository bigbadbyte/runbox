package app

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/hub"
)

func TestStickyKey(t *testing.T) {
	if k := StickyKey(config.DefaultProfile, "BBB-CI:x"); k != "default_bbb-ci_x" || !sandbox.ValidKeepName(k) {
		t.Fatalf("%q", k)
	}
}

func stickyConfig() *config.Config {
	c := config.Default()
	c.Name, c.Run.Sticky.Enabled = "acme", true
	return c
}

// A sticky runner keeps its root under gha-scaleset's key and its Docker
// data in the "docker" volume, unless the capped disk holds that.
func TestPrepareKeep(t *testing.T) {
	var s sandbox.Spec
	p := hubCfg(stickyConfig(), nil, Runtimes[0], RunnerHost{}).Profiles[Profile]
	if err := p.Prepare(bg, hub.Resolved{Name: "gha-0123abcd"}, &s); err != nil {
		t.Fatal(err)
	}
	want := []sandbox.KeepVolume{{Name: "docker", Target: "/var/lib/docker"}}
	if s.Keep.Key != "default_acme" || !slices.Equal(s.Keep.Volumes, want) {
		t.Fatalf("keep %+v", s.Keep)
	}
	if k := Keep(config.DefaultProfile, stickyConfig(), "/state/disks"); k.Key != "default_acme" || len(k.Volumes) != 0 {
		t.Fatalf("with disk cap %+v", k)
	}
	if k := Keep(config.DefaultProfile, config.Default(), ""); k.Key != "" {
		t.Fatalf("not sticky %+v", k)
	}
}

type fakeResetter struct {
	owner string
	k     sandbox.Keep
	err   error
}

func (f *fakeResetter) Reset(_ context.Context, owner string, k sandbox.Keep) error {
	f.owner, f.k = owner, k
	return f.err
}

func TestResetKept(t *testing.T) {
	if ResetKept(config.DefaultProfile, config.Default(), &fakeResetter{}) != nil {
		t.Fatal("reset for a non-sticky config")
	}
	r := &fakeResetter{err: errors.New("boom")}
	if err := ResetKept(config.DefaultProfile, stickyConfig(), r)(bg); err == nil || r.owner != Owner || r.k.Key != "default_acme" || len(r.k.Volumes) != 1 {
		t.Fatalf("%v %q %+v", err, r.owner, r.k)
	}
	if err := ResetKept("big", stickyConfig(), r)(bg); err == nil || r.owner != "gha-big" || r.k.Key != "big_acme" {
		t.Fatalf("aux %v %q %+v", err, r.owner, r.k)
	}
}

func TestRemoveTimeout(t *testing.T) {
	c := config.Default()
	c.Run.Timeouts.Stop.Duration = 30 * time.Second
	if d := RemoveTimeout(c); d != time.Minute {
		t.Fatalf("plain %v", d)
	}
	c.Run.Sticky.Enabled = true
	if d := RemoveTimeout(c); d != 30*time.Second+StickyRemoveTimeout {
		t.Fatalf("sticky %v", d)
	}
	if o := ScalerOptions(config.DefaultProfile, c, "github/v1", "", nil); o.RemoveTimeout != RemoveTimeout(c) {
		t.Fatalf("options %v", o.RemoveTimeout)
	}
}
