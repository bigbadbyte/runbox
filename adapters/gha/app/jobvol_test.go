package app

import (
	"slices"
	"testing"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/jobvol"
	"github.com/bigbadbyte/runbox/hub"
)

// Each runner gets its own receiving slot per per-job volume, and the env
// the image's job-started hook reads.
func TestPrepareJobVolumes(t *testing.T) {
	rh := RunnerHost{JobVolumes: []jobvol.Volume{{Kind: jobvol.KindRepo, Base: "/srv/repo", Mount: "/mnt/repo"}}}
	var s sandbox.Spec
	p := HubConfig(config.Default(), nil, Runtimes[0], rh).Profiles[Profile]
	if err := p.Prepare(bg, hub.Resolved{Name: "gha-0123abcd"}, &s); err != nil {
		t.Fatal(err)
	}
	want := sandbox.Mount{Source: "/srv/repo/.slots/gha-0123abcd", Target: "/mnt/repo", Receive: true}
	if !slices.Contains(s.Mounts, want) {
		t.Fatalf("mounts %+v", s.Mounts)
	}
	if !slices.Contains(s.Env, jobvol.EnvMounts+"=/mnt/repo") || !slices.Contains(s.Env, "RUNNER_REPO_DIR=/mnt/repo") {
		t.Fatalf("env %q", s.Env)
	}
}

// With a disk cap each runner binds its own disk's directories.
func TestPrepareDisk(t *testing.T) {
	var s sandbox.Spec
	p := HubConfig(config.Default(), nil, Runtimes[0], RunnerHost{DiskRoot: "/state/disks"}).Profiles[Profile]
	if err := p.Prepare(bg, hub.Resolved{Name: "gha-0123abcd"}, &s); err != nil {
		t.Fatal(err)
	}
	want := []sandbox.Mount{
		{Source: "/state/disks/gha-0123abcd/docker", Target: "/var/lib/docker"},
		{Source: "/state/disks/gha-0123abcd/work", Target: "/home/runner/_work"},
	}
	if !slices.Equal(s.Mounts, want) {
		t.Fatalf("mounts %+v", s.Mounts)
	}
}
