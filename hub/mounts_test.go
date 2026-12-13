package hub

import (
	"slices"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox"
)

func withVolumes(c *Config) {
	p := c.Profiles["exec"]
	p.Mounts = []sandbox.Mount{{Source: "/opt/agent", Target: "/runbox/agent", ReadOnly: true}}
	p.Volumes = map[string]HostVolume{"data": {Path: "/srv/data"}, "ref": {Path: "/srv/ref", ReadOnly: true}}
	c.Profiles["exec"] = p
}

// A job bind-mounts the profile's host volumes by name, after the
// profile's own mounts; a read-only volume stays read-only.
func TestCreateVolumeMounts(t *testing.T) {
	var got *[]sandbox.Spec
	f := newFixture(t, func(c *Config) { withVolumes(c); got = specs(c) })
	j := execJob("a")
	j.Start.Mounts = []VolumeMount{{Volume: "data", Path: "/data"}, {Volume: "ref", Path: "/ref"}, {Volume: "data", Path: "/ro", ReadOnly: true}}
	_, res, err := f.hub.Create(bg, "wisp", j)
	if err != nil {
		t.Fatal(err)
	}
	want := []sandbox.Mount{{Source: "/opt/agent", Target: "/runbox/agent", ReadOnly: true},
		{Source: "/srv/data", Target: "/data"}, {Source: "/srv/ref", Target: "/ref", ReadOnly: true},
		{Source: "/srv/data", Target: "/ro", ReadOnly: true}}
	if s := (*got)[0]; !slices.Equal(s.Mounts, want) || len(res.Mounts) != 3 {
		t.Fatalf("mounts %+v resolved %+v", s.Mounts, res.Mounts)
	}
}

func TestVolumeMountErrors(t *testing.T) {
	f := newFixture(t, withVolumes)
	j := execJob("a")
	j.Start.Mounts = []VolumeMount{{Volume: "nope", Path: "/x"}, {Volume: "data", Path: "/runbox"},
		{Volume: "data", Path: "/d"}, {Volume: "ref", Path: "/d/sub"}}
	_, err := Resolve("exec", f.cfg.Profiles["exec"], j)
	wantViolations(t, err, `start.mounts[0].volume: "nope"`, `start.mounts[1].path: "/runbox" overlaps`,
		`start.mounts[3].path: "/d/sub" overlaps the mount at "/d"`)
	if strings.Contains(err.Error(), "start.mounts[2]") {
		t.Fatalf("valid mount refused: %v", err)
	}
	j.Start.Mounts = []VolumeMount{{Volume: "bad name", Path: "/x"}, {Volume: "data", Path: "rel"}, {Volume: "data", Path: "/"}}
	wantViolations(t, j.Validate(), "start.mounts[0]", "start.mounts[1]", "start.mounts[2]")
}

func TestProfileVolumesChecked(t *testing.T) {
	f := newFixture(t, nil)
	cfg := f.cfg
	p := cfg.Profiles["exec"]
	p.Volumes = map[string]HostVolume{"ok": {Path: "/srv/ok"}, "x y": {Path: "/srv/a"}, "rel": {Path: "srv"}, "root": {Path: "/"}}
	cfg.Profiles = map[string]Profile{"exec": p}
	cfg.Clients = nil
	_, err := New(cfg)
	for _, w := range []string{`volume "x y"`, `volume "rel"`, `volume "root"`} {
		if err == nil || !strings.Contains(err.Error(), w) {
			t.Errorf("want %s in %v", w, err)
		}
	}
	if err != nil && strings.Contains(err.Error(), `volume "ok"`) {
		t.Fatal(err)
	}
}
