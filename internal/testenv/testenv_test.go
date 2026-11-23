package testenv

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInContainer(t *testing.T) {
	dir := t.TempDir()
	oldD, oldC := dockerEnvPath, cgroupPath
	t.Cleanup(func() { dockerEnvPath, cgroupPath = oldD, oldC })

	dockerEnvPath, cgroupPath = filepath.Join(dir, "none"), filepath.Join(dir, "none")
	if InContainer() {
		t.Fatal("no markers = not in a container")
	}
	cg := filepath.Join(dir, "cgroup")
	if err := os.WriteFile(cg, []byte("0::/system.slice/containerd.service\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cgroupPath = cg
	if !InContainer() {
		t.Fatal("containerd cgroup = container")
	}
	de := filepath.Join(dir, "dockerenv")
	if err := os.WriteFile(de, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dockerEnvPath, cgroupPath = de, filepath.Join(dir, "none")
	if !InContainer() {
		t.Fatal("/.dockerenv = container")
	}
}

func TestDisposableAndGate(t *testing.T) {
	dir := t.TempDir()
	oldD, oldC := dockerEnvPath, cgroupPath
	t.Cleanup(func() { dockerEnvPath, cgroupPath = oldD, oldC })
	dockerEnvPath, cgroupPath = filepath.Join(dir, "none"), filepath.Join(dir, "none")

	t.Setenv(DisposableEnv, "1")
	if Disposable() {
		t.Fatal("env alone (outside a container) is not disposable")
	}
	if os.Geteuid() != 0 {
		if err := Gate("x"); err != nil {
			t.Fatalf("unprivileged runs pass the gate: %v", err)
		}
	} else if err := Gate("x"); err == nil {
		t.Fatal("root outside a container must be refused")
	}
}

func TestRequireDisposableRootSkips(t *testing.T) {
	ran := false
	t.Run("inner", func(t *testing.T) {
		if os.Geteuid() == 0 && Disposable() {
			t.Skip("in a disposable container the guard passes; nothing to assert")
		}
		RequireDisposableRoot(t)
		ran = true
	})
	if ran {
		t.Fatal("guard must skip outside a disposable root container")
	}
}

func TestGuardsAsRoot(t *testing.T) {
	dir := t.TempDir()
	oldD, oldC, oldU := dockerEnvPath, cgroupPath, geteuid
	t.Cleanup(func() { dockerEnvPath, cgroupPath, geteuid = oldD, oldC, oldU })
	geteuid = func() int { return 0 }
	dockerEnvPath, cgroupPath = filepath.Join(dir, "none"), filepath.Join(dir, "none")
	if err := Gate("pkg"); err == nil {
		t.Fatal("root outside a container must be refused")
	}
	skipped := true
	t.Run("host", func(t *testing.T) {
		RequireDisposableRoot(t)
		skipped = false
	})
	if !skipped {
		t.Fatal("root on a host must skip")
	}
	de := filepath.Join(dir, "dockerenv")
	if err := os.WriteFile(de, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dockerEnvPath = de
	t.Setenv(DisposableEnv, "1")
	if err := Gate("pkg"); err != nil {
		t.Fatalf("root in a disposable container passes: %v", err)
	}
	ran := false
	t.Run("container", func(t *testing.T) {
		RequireDisposableRoot(t)
		ran = true
	})
	if !ran {
		t.Fatal("root in a disposable container must run")
	}
}
