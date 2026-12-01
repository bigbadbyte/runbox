package app

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/stage"
	"github.com/bigbadbyte/runbox/hub"
)

// volConfig parses a config with volumes over the test base.
func volConfig(t *testing.T, vols string) config.Profile {
	t.Helper()
	c, err := config.Parse([]byte("url: https://github.com/acme\nname: acme\ntoken: t\nmaxRunners: 2\nvolumes:\n" + vols))
	if err != nil {
		t.Fatal(err)
	}
	return config.Profile{ID: config.DefaultProfile, Config: c}
}

// gha-scaleset's mounts_test: shared is managed (nosuid,nodev, env), extra
// volumes take their mode (default rx) and flags; read-only alone needs no
// staging.
func TestStartMounts(t *testing.T) {
	sh, rx, r, sock := t.TempDir(), t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "docker.sock")
	p := volConfig(t, "  shared: {hostPath: "+sh+"}\n  rx: {hostPath: "+rx+", mountPath: /mnt/rx}\n"+
		"  r: {hostPath: "+r+", mountPath: /mnt/r, mode: r}\n"+
		"  sock: {hostPath: "+sock+", mountPath: /var/run/docker.sock, mode: rw, unsafe: true, flags: [noexec]}\n")
	st := &stage.Fake{}
	v, err := StartMounts(p, st)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]sandbox.Mount{}
	for _, m := range v.Mounts {
		by[m.Target] = m
	}
	if m := by["/mnt/shared"]; m.ReadOnly || st.Flags[m.Source] != (stage.Flags{NoSuid: true, NoDev: true}) {
		t.Errorf("shared: %+v flags=%+v", m, st.Flags[m.Source])
	}
	if m := by["/mnt/rx"]; !m.ReadOnly || m.Source != rx {
		t.Errorf("rx extra: %+v", m)
	}
	if m := by["/mnt/r"]; !m.ReadOnly || st.Flags[m.Source] != (stage.Flags{ReadOnly: true, NoExec: true}) {
		t.Errorf("r extra: %+v flags=%+v", m, st.Flags[m.Source])
	}
	if m := by["/var/run/docker.sock"]; m.ReadOnly || st.Flags[m.Source] != (stage.Flags{NoExec: true}) {
		t.Errorf("socket: %+v flags=%+v", m, st.Flags[m.Source])
	}
	if !slices.Equal(v.Env, []string{"RUNNER_SHARED_DIR=/mnt/shared"}) || !slices.Contains(st.Calls, "default-shared="+sh) {
		t.Errorf("env %v calls %v", v.Env, st.Calls)
	}
	st.Err = errors.New("no stage")
	if _, err := StartMounts(p, st); err == nil || !strings.Contains(err.Error(), "volumes.") {
		t.Fatal(err)
	}
	p.Volumes["r"] = config.Volume{HostPath: r, MountPath: "/mnt/r", Mode: "bad"}
	if _, err := StartMounts(p, &stage.Fake{}); err == nil || !strings.Contains(err.Error(), "volumes.r") {
		t.Fatal(err)
	}
}

// Predefined dirs must exist; extra paths must exist; unsafe ones warn.
func TestCheckVolumeDirs(t *testing.T) {
	var b strings.Builder
	log := slog.New(slog.NewTextHandler(&b, nil))
	dir := t.TempDir()
	if err := CheckVolumeDirs(volConfig(t, "  shared: {hostPath: "+dir+"}\n"), log); err != nil {
		t.Fatal(err)
	}
	if err := CheckVolumeDirs(volConfig(t, "  shared: {hostPath: "+dir+"/gone}\n"), log); err == nil || !strings.Contains(err.Error(), "1001:1001") {
		t.Fatal(err)
	}
	if err := CheckVolumeDirs(volConfig(t, "  x: {hostPath: "+dir+"/gone, mountPath: /mnt/x}\n"), log); err == nil {
		t.Fatal("missing extra path")
	}
	err := CheckVolumeDirs(volConfig(t, "  x: {hostPath: /proc, mountPath: /mnt/x, unsafe: true}\n"), log)
	if err != nil || !strings.Contains(b.String(), "UNSAFE") {
		t.Fatalf("%v %s", err, b.String())
	}
}

// The root phase stages every profile's start volumes under a 0711 dir;
// nothing configured, nothing made.
func TestStageVolumes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "stage")
	st := &stage.Fake{}
	if err := StageVolumes(oneProfile(config.Default()), st, dir); err != nil || len(st.Calls) != 0 {
		t.Fatalf("%v %v", st.Calls, err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("made the dir without volumes")
	}
	p := volConfig(t, "  shared: {hostPath: "+t.TempDir()+"}\n")
	res := &config.Resolved{Profiles: []config.Profile{p}}
	if err := StageVolumes(res, st, dir); err != nil || len(st.Calls) != 1 {
		t.Fatalf("%v %v", st.Calls, err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o711 {
		t.Fatalf("dir: %v %v", fi, err)
	}
	st.Err = errors.New("EPERM")
	if err := StageVolumes(res, st, dir); err == nil {
		t.Fatal("stage error hidden")
	}
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := StageVolumes(res, st, file+"/stage"); err == nil {
		t.Fatal("mkdir error hidden")
	}
}

// Start volumes reach every runner spec, with RUNNER_SHARED_DIR.
func TestHubConfigVolumes(t *testing.T) {
	c := testConfig(t)
	vol := StartVolumes{Mounts: []sandbox.Mount{{Source: "/stage/x", Target: "/mnt/shared"}}, Env: []string{"RUNNER_SHARED_DIR=/mnt/shared"}}
	p := HubConfig(c, nil, Runtimes[0], RunnerHost{Volumes: vol}).Profiles[Profile]
	if len(p.Mounts) != 1 || p.Mounts[0].Source != "/stage/x" {
		t.Fatalf("mounts %+v", p.Mounts)
	}
	var s sandbox.Spec
	if err := p.Prepare(bg, hub.Resolved{}, &s); err != nil || !slices.Contains(s.Env, "RUNNER_SHARED_DIR=/mnt/shared") {
		t.Fatalf("env %v %v", s.Env, err)
	}
}
