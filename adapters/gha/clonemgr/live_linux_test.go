//go:build linux

package clonemgr

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/diskimg"
	"github.com/bigbadbyte/runbox/adapters/gha/stage"
)

// TestLiveClones runs a cloned volume on a real managed btrfs image: the
// root phase makes and mounts it and enables quotas; a runner's clone is
// staged noexec; a promoted clone becomes the active base and the next
// runner's clone has its data; release removes clone and staging mount;
// rollback brings the previous base back. Root only, and only where
// WISP_DISPOSABLE_TEST_ENV=1 (a throwaway container): loop devices, mounts.
func TestLiveClones(t *testing.T) {
	if os.Getuid() != 0 || os.Getenv("WISP_DISPOSABLE_TEST_ENV") != "1" {
		t.Skip("needs root in a disposable container")
	}
	dir := t.TempDir()
	uri, stages := filepath.Join(dir, "pool"), filepath.Join(dir, "stage")
	c := cfgWith(t, uri, "nedata")
	cs := c.Volumes["nedata"].Source.Clone
	cs.Backend, cs.Image.Size = "btrfs", "256MiB"
	cs.Refresh.Interval.Duration = time.Nanosecond // every swap at once
	cs.Space = config.CloneSpace{Warn: "10%", Reserve: "5%", Slack: "1MiB"}
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	t.Cleanup(func() {
		_ = unix.Unmount(uri, unix.MNT_DETACH)
		if t.Failed() {
			t.Log(logs.String())
		}
	})
	ops := ImageOps{Ensure: func(im diskimg.Image) (string, error) { return diskimg.Ensure(diskimg.System, im) },
		DirectIO: diskimg.DirectIO, Mounted: stage.IsMountPoint}
	if err := SetupImages(c, ops, log); err != nil {
		t.Fatal(err)
	}
	o := Options{Stager: stage.Host{Dir: stages}, Log: log}
	if err := Check(c, o); err != nil {
		t.Fatal(err)
	}
	m, err := Open([]config.Profile{{ID: config.DefaultProfile, Config: c}}, o)
	if err != nil {
		t.Fatal(err)
	}
	v := m.Volumes()[0]
	liveRunner(t, m, v, stages, "gha-00000001", "", "base")
	if res, err := m.Promote("nedata", "gha-00000001"); err != nil || res.Result != "promoted" {
		t.Fatalf("promote %s %v", res, err)
	}
	m.pools[uri].swap()
	liveRelease(t, m, v, stages, "gha-00000001")
	liveRunner(t, m, v, stages, "gha-00000002", "base", "v2")
	if res, err := m.Promote("nedata", "gha-00000002"); err != nil || res.Result != "promoted" {
		t.Fatalf("promote %s %v", res, err)
	}
	m.pools[uri].swap()
	liveRelease(t, m, v, stages, "gha-00000002")
	var out bytes.Buffer
	if err := Rollback(c, "nedata", o, &out); err != nil {
		t.Fatal(err)
	}
	liveRunner(t, m, v, stages, "gha-00000003", "base", "")
	liveRelease(t, m, v, stages, "gha-00000003")
}

// liveRunner prepares runner's clone, checks its staging mount (noexec,
// nosuid, nodev), that it holds want (file "f"; "" = absent) and writes put.
func liveRunner(t *testing.T, m *Manager, v Volume, stages, runner, want, put string) {
	t.Helper()
	if _, err := m.Prepare("nedata", runner); err != nil {
		t.Fatal(err)
	}
	src := v.Source(stages, runner)
	var st unix.Statfs_t
	if err := unix.Statfs(src, &st); err != nil {
		t.Fatal(err)
	}
	const flags = unix.ST_NOEXEC | unix.ST_NOSUID | unix.ST_NODEV
	if st.Type != unix.BTRFS_SUPER_MAGIC || st.Flags&flags != flags {
		t.Fatalf("%s: fs %#x flags %#x", runner, st.Type, st.Flags)
	}
	b, err := os.ReadFile(filepath.Join(src, "f"))
	if got := strings.TrimSpace(string(b)); (want == "" && err == nil) || (want != "" && got != want) {
		t.Fatalf("%s: f = %q %v, want %q", runner, got, err, want)
	}
	if put != "" {
		if err := os.WriteFile(filepath.Join(src, "f"), []byte(put), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func liveRelease(t *testing.T, m *Manager, v Volume, stages, runner string) {
	t.Helper()
	if err := m.Release("nedata", runner); err != nil {
		t.Fatal(err)
	}
	if stage.IsMountPoint(v.Source(stages, runner)) {
		t.Fatalf("%s: staging mount left", runner)
	}
	if names, err := m.Runners("nedata"); err != nil || len(names) != 0 {
		t.Fatalf("%s: clones left %v %v", runner, names, err)
	}
}
