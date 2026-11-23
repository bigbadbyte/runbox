package runc

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/seams"
)

func TestRuntimeErrorsAreLogged(t *testing.T) {
	e := newEnv(t)
	var logs bytes.Buffer
	e.b.cfg.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.b.cfg.Runtime = "/bin/false"
	e.b.kill(context.Background(), "/s", "id", syscall.SIGTERM)
	e.b.delete(context.Background(), "/s", "id")
	if e.b.running(context.Background(), "/s", "id") {
		t.Fatal("failing state must mean not running")
	}
	for _, w := range []string{"runc: kill", "runc: delete"} {
		if !strings.Contains(logs.String(), w) {
			t.Errorf("log lacks %q: %s", w, logs.String())
		}
	}
	e.b.cfg.Runtime = "/bin/echo"
	if e.b.running(context.Background(), "/s", "id") {
		t.Fatal("non-JSON state must mean not running")
	}
}

func TestCreateRejectsBadMounts(t *testing.T) {
	e := newEnv(t)
	for name, m := range map[string]sandbox.Mount{
		"root source": {Source: "/", Target: "/x"},
		"over proc":   {Source: "/srv", Target: "/proc"},
		"under sys":   {Source: "/srv", Target: "/sys/x"},
		"host bind":   {Source: "/srv", Target: "/usr/local"},
	} {
		s := spec("bad")
		s.Mounts = []sandbox.Mount{m}
		if _, err := e.b.Create(context.Background(), s); !errors.Is(err, sandbox.ErrInvalidSpec) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
	s := spec("img")
	s.RootFS.Dir = t.TempDir()
	s.Mounts = []sandbox.Mount{{Source: t.TempDir(), Target: "/usr/local/cache"}}
	if err := e.b.checkMounts(s); err != nil {
		t.Fatalf("with an image root /usr is the image's: %v", err)
	}
	labelled := sandbox.Spec{Owner: "o", Name: "l", Labels: map[string]string{"a": "b"}}
	if _, err := e.b.Create(context.Background(), labelled); !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatalf("labels: %v", err)
	}
}

// The fault seam sees the recorded mounts; dropping them still ends in a
// removed bundle because the real mount table is re-checked.
func TestTeardownFaultSeam(t *testing.T) {
	e := newEnv(t)
	var seen []string
	seams.TeardownFault = func(stage, dir string, mounts []string) []string {
		if stage != FaultStage {
			t.Errorf("stage %q", stage)
		}
		seen = mounts
		return nil
	}
	t.Cleanup(func() { seams.TeardownFault = nil })
	c, err := e.b.Provision(spec("f"))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 {
		t.Fatalf("fault saw %v", seen)
	}
}

// Teardown refuses to remove a bundle the mount table still shows mounted.
func TestTeardownLeavesBundleWhenMountsStay(t *testing.T) {
	e := newEnv(t)
	c, err := e.b.Provision(spec("stay"))
	if err != nil {
		t.Fatal(err)
	}
	dir := c.Dir()
	f := filepath.Join(t.TempDir(), "mountinfo")
	if err := os.WriteFile(f, []byte("36 1 0:30 / "+filepath.Join(dir, "rootfs")+" rw - overlay overlay rw\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := seams.MountInfoPath
	seams.MountInfoPath = f
	t.Cleanup(func() { seams.MountInfoPath = old })
	if err := c.Remove(context.Background()); err == nil || !strings.Contains(err.Error(), "left in place") {
		t.Fatalf("want refusal, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); err != nil {
		t.Fatalf("nothing may be removed: %v", err)
	}
	if err := c.Remove(context.Background()); err != nil {
		t.Fatalf("second remove: %v", err)
	}
}

func TestCommandUsesRuntime(t *testing.T) {
	b := &Backend{cfg: Config{Runtime: "/opt/runsc"}}
	if cmd := b.command(context.Background(), "a"); cmd.Path != "/opt/runsc" || strings.Join(cmd.Args[1:], " ") != "a" {
		t.Fatalf("command %s %v", cmd.Path, cmd.Args)
	}
}

// Writing config.json into a bundle that is not a directory fails.
func TestWriteConfigError(t *testing.T) {
	if err := writeConfig(filepath.Join(t.TempDir(), "missing"), OCISpec{}); err == nil {
		t.Fatal("write into a missing bundle must fail")
	}
}

// An overlay whose upper dir cannot be made fails before mounting.
func TestOverlayDirError(t *testing.T) {
	e := newEnv(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "upper"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := &Container{b: e.b, dir: dir}
	if err := c.mountOverlay(t.TempDir(), filepath.Join(dir, "rootfs")); err == nil {
		t.Fatal("upper as a file must fail")
	}
}
