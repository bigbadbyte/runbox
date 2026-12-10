package main

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	goslices "slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/bigbadbyte/runbox/adapters/ci/testutil"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/jobvol"
	"github.com/bigbadbyte/runbox/adapters/gha/netsetup"
	"github.com/bigbadbyte/runbox/adapters/gha/privhelper"
	"github.com/bigbadbyte/runbox/adapters/gha/rundisk"
	"github.com/bigbadbyte/runbox/engine"
)

// stateTmp is a per-test state directory (created once per test).
func stateTmp(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir())
}

func me(t *testing.T) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return u.Username
}

// dropCall is what the fake privdrop.ExecServe got.
type dropCall struct {
	user  string
	serve bool
	env   []string
}

// rootDeps runs as root (faked), with a recording exec that exits code.
func rootDeps(t *testing.T, code int, calls *[]dropCall, chowned *[]string) deps {
	t.Helper()
	d := testDeps(newEngine())
	d.newEngine = func() (engine.Engine, error) { return nil, errors.New("the root parent must not start a hub") }
	d.newNets = func() (netsetup.Networks, error) { return fakeNets{}, nil }
	d.host = fakeHost()
	d.iptables = func(args ...string) (string, error) {
		if args[0] == "-D" || args[0] == "-S" {
			return "", errors.New("absent")
		}
		return "", nil
	}
	d.env = fakeEnv("STATE_DIRECTORY=" + stateTmp(t))
	d.geteuid = func() int { return 0 }
	d.mounter = &testutil.FakeMounter{}
	d.chown = func(p string, _, _ int) error { *chowned = append(*chowned, filepath.Base(p)); return nil }
	d.exec = func(u string, serve func(*os.File) error, _ func(func(os.Signal) error), env []string) (int, error) {
		*calls = append(*calls, dropCall{u, serve != nil, env})
		return code, nil
	}
	return d
}

// As root with user: the root phase runs, then the child; the parent
// starts no hub and its exit is the child's.
func TestRunDropsPrivileges(t *testing.T) {
	bg := context.Background()
	var calls []dropCall
	var chowned []string
	d := rootDeps(t, 0, &calls, &chowned)
	dir := stateDir(d.env, d.mkdir)
	if err := os.WriteFile(filepath.Join(dir, "jobs.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := writeConfigExtra(t, "", "user: "+me(t)+"\n")
	if err := run(bg, []string{"-config", cfg}, &strings.Builder{}, d); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].user != me(t) || calls[0].serve || len(calls[0].env) != 2 ||
		!strings.Contains(calls[0].env[0], cfg+"|") || calls[0].env[1] != envDocFile+"="+docFileFor(dir) {
		t.Fatalf("drop %+v", calls)
	}
	if !goslices.Equal(chowned, []string{filepath.Base(dir), "jobs.json"}) {
		t.Fatalf("chowned %q", chowned)
	}

	repo := t.TempDir()
	cfg = writeConfigExtra(t, "", "user: "+me(t)+"\nvolumes: {repo: {hostPath: "+repo+"}}\n")
	d = rootDeps(t, 3, &calls, &chowned)
	var code exitCode
	if err := run(bg, []string{"-config", cfg}, &strings.Builder{}, d); !errors.As(err, &code) || code != 3 || !calls[1].serve {
		t.Fatalf("child exit: %v %+v", err, calls)
	}
	if code.Error() != "unprivileged process exited with 3" {
		t.Fatal(code.Error())
	}

	// -check runs the root phase's checks and never drops.
	if err := run(bg, []string{"-config", cfg, "-check"}, &strings.Builder{}, d); err == nil || len(calls) != 2 {
		t.Fatalf("check: %v %d", err, len(calls))
	}
}

func TestDropPrivilegesErrors(t *testing.T) {
	var calls []dropCall
	var chowned []string
	d := rootDeps(t, 0, &calls, &chowned)
	c := config.Default()
	res := oneProfile(c)
	if done, err := dropPrivileges(context.Background(), res, reloadSpec{}, d); done || err != nil {
		t.Fatal("dropped without user:")
	}
	res.User = me(t)
	d.isChild = func() bool { return true }
	if done, _ := dropPrivileges(context.Background(), res, reloadSpec{}, d); done {
		t.Fatal("child dropped again")
	}
	d.isChild = func() bool { return false }
	if done, err := dropPrivileges(context.Background(), res, reloadSpec{cfgPath: "/nonexistent/config.yaml"}, d); !done || err == nil {
		t.Fatalf("unreadable handoff: %v", err)
	}
	d.exec = func(string, func(*os.File) error, func(func(os.Signal) error), []string) (int, error) {
		return 0, errors.New("eperm")
	}
	if done, err := dropPrivileges(context.Background(), res, reloadSpec{}, d); !done || err == nil || !strings.Contains(err.Error(), "eperm") {
		t.Fatalf("exec: %v", err)
	}
	d.chown = func(string, int, int) error { return errors.New("ro") }
	if done, err := dropPrivileges(context.Background(), res, reloadSpec{}, d); !done || err == nil || !strings.Contains(err.Error(), "state directory") {
		t.Fatalf("chown: %v", err)
	}
	res.User = "no-such-user-sandbox-adapter"
	if err := setupDirs(res.User, t.TempDir(), d.privs); err == nil {
		t.Fatal("unknown user")
	}
	if err := setupDirs(res.User, "", d.privs); err != nil {
		t.Fatal("no state dir is fine")
	}
}

func TestHandoffFiles(t *testing.T) {
	c := config.Default()
	_ = c.SetDriverValue("app.privateKeyFile", "/k")
	c.Run.ImageAuth.PasswordFile = "/k"
	if got := handoffFiles("/c", oneProfile(c)); !goslices.Equal(got, []string{"/c", "/k"}) {
		t.Fatalf("%q", got)
	}
	if got := handoffFiles("", oneProfile(config.Default())); len(got) != 0 {
		t.Fatalf("%q", got)
	}
	aux := config.Default()
	_ = aux.SetDriverValue("app.privateKeyFile", "/aux")
	r := oneProfile(c)
	r.Profiles = append(r.Profiles, config.Profile{ID: "big", Config: aux})
	if got := handoffFiles("/c", r); !goslices.Equal(got, []string{"/c", "/k", "/aux"}) {
		t.Fatalf("aux %q", got)
	}
}

func TestJobVolumesManager(t *testing.T) {
	d := testDeps(newEngine())
	c := config.Default()
	if v, err := jobVolumes(c, d); err != nil || v.M != nil {
		t.Fatalf("none: %+v %v", v, err)
	}
	res, err := load(t, fakeEnv(), "-config", writeConfigExtra(t, "", "volumes: {repo: {hostPath: "+t.TempDir()+"}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	c = res.Profiles[0].Config
	if _, err := jobVolumes(c, d); err == nil || !strings.Contains(err.Error(), "need root") {
		t.Fatalf("non-root: %v", err)
	}
	d.geteuid = func() int { return 0 }
	if v, err := jobVolumes(c, d); err != nil || !goslices.Equal(v.Kinds, []string{jobvol.KindRepo}) {
		t.Fatalf("root: %+v %v", v, err)
	} else if _, ok := v.M.(jobvol.Set); !ok {
		t.Fatalf("root uses %T", v.M)
	}
	d.isChild = func() bool { return true }
	d.helper = func() (privhelper.Caller, bool) { return &privhelper.Conn{}, true }
	if v, err := jobVolumes(c, d); err != nil {
		t.Fatal(err)
	} else if _, ok := v.M.(privhelper.Client); !ok {
		t.Fatalf("child uses %T", v.M)
	}
	d.helper = nil // the test binary has no socket on fd 3
	if _, err := jobVolumes(c, d); err == nil || !strings.Contains(err.Error(), "fd 3") {
		t.Fatalf("missing helper: %v", err)
	}
}

func TestRunnerDiskManager(t *testing.T) {
	d := testDeps(newEngine())
	if m, err := runnerDisk(config.Default(), "/s", d); err != nil || m != nil {
		t.Fatalf("no cap: %v %v", m, err)
	}
	c := config.Default()
	c.Run.Resources.Max.DiskMB = 2048
	if _, err := runnerDisk(c, "", d); err == nil || !strings.Contains(err.Error(), "state directory") {
		t.Fatalf("no state dir: %v", err)
	}
	if _, err := runnerDisk(c, "/s", d); err == nil || !strings.Contains(err.Error(), "needs root") {
		t.Fatalf("non-root: %v", err)
	}
	d.geteuid = func() int { return 0 }
	if m, err := runnerDisk(c, "/s", d); err != nil {
		t.Fatal(err)
	} else if im, ok := m.(rundisk.Images); !ok || im.Root != "/s/disks" || im.SizeMB != 2048 {
		t.Fatalf("root: %#v", m)
	}
	d.isChild = func() bool { return true }
	d.helper = func() (privhelper.Caller, bool) { return &privhelper.Conn{}, true }
	if m, err := runnerDisk(c, "/s", d); err != nil {
		t.Fatal(err)
	} else if _, ok := m.(privhelper.DiskClient); !ok {
		t.Fatalf("child uses %T", m)
	}
	d.helper = func() (privhelper.Caller, bool) { return nil, false }
	if _, err := runnerDisk(c, "/s", d); err == nil || !strings.Contains(err.Error(), "fd 3") {
		t.Fatalf("missing helper: %v", err)
	}
}

// The root parent serves only what the config uses.
func TestHelperServe(t *testing.T) {
	if serve, err := helperServe(oneProfile(config.Default()), "/s", deps{}, nil); serve != nil || err != nil {
		t.Fatal("nothing configured: no helper")
	}
	c := config.Default()
	c.Run.Resources.Max.DiskMB = 2048
	serve, _ := helperServe(oneProfile(c), "/s", deps{}, nil)
	if serve == nil {
		t.Fatal("disk cap: helper")
	}
	p, ch, err := privhelper.Pair()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- serve(p) }()
	conn := privhelper.NewConn(ch)
	if _, err := (privhelper.Client{C: conn}).Slots(); err == nil || !strings.Contains(err.Error(), "no per-job volumes") {
		t.Fatalf("jobvol op without volumes: %v", err)
	}
	if names, err := (privhelper.DiskClient{C: conn}).Disks(); err != nil || len(names) != 0 {
		t.Fatalf("disks: %q %v", names, err)
	}
	_ = conn.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestOpenHelperFD(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "x")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, ok := openHelperFD(int(f.Fd())); ok {
		t.Fatal("a regular file is no helper")
	}
	p, c, err := privhelper.Pair()
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	fd, err := unix.Dup(int(c.Fd())) // as fd 3: owned by nothing else
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	c3, ok := openHelperFD(fd)
	if !ok {
		t.Fatal("socket refused")
	}
	m := privhelper.Client{C: c3}
	srv := privhelper.NewConn(p)
	go func() {
		_ = privhelper.Serve(srv, privhelper.Policy{NamePrefix: []string{"gha-"}, Kinds: []string{jobvol.KindRepo}}, privhelper.Doers{Vols: jobvol.Set{}})
	}()
	if names, err := m.Slots(); err != nil || len(names) != 0 {
		t.Fatalf("%q %v", names, err)
	}
}

func TestPrivsDefaults(t *testing.T) {
	var p privs
	if p.root() != (os.Geteuid() == 0) || p.child() {
		t.Fatal("defaults")
	}
	if _, ok := p.hostMounter().(jobvol.HostMounter); !ok {
		t.Fatal("host mounter")
	}
}

func TestUnreachableFor(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("as root")
	}
	d := t.TempDir()
	_ = os.Chmod(filepath.Dir(d), 0o755)
	_ = os.Chmod(d, 0o755)
	bin := d + "/sub/gha"
	_ = os.MkdirAll(d+"/sub", 0o755)
	_ = os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755)
	if got := unreachableFor(bin, "nobody"); got != "" {
		t.Fatalf("reachable binary reported blocked at %s", got)
	}
	if got := unreachableFor(bin, me(t)); got != "" {
		t.Fatalf("owner blocked at %s", got)
	}
	if got := unreachableFor(bin, "no-such-user-sandbox-adapter"); got != "" {
		t.Fatalf("unknown user blocked at %s", got)
	}
	_ = os.Chmod(d+"/sub", 0o750)
	if got := unreachableFor(bin, "nobody"); got != d+"/sub" {
		t.Fatalf("want blocked at %s, got %q", d+"/sub", got)
	}
	if got := unreachableFor(d+"/gone", "nobody"); got != d+"/gone" {
		t.Fatalf("missing binary: %q", got)
	}
	p := privs{self: func() (string, error) { return bin, nil }}
	if err := p.reachable("nobody"); err == nil || !strings.Contains(err.Error(), "blocked at") {
		t.Fatalf("reachable: %v", err)
	}
	p.self = func() (string, error) { return "", errors.New("no /proc") }
	if err := p.reachable("nobody"); err != nil {
		t.Fatal(err)
	}
	var calls []dropCall
	var chowned []string
	dd := rootDeps(t, 0, &calls, &chowned)
	dd.self = func() (string, error) { return bin, nil }
	res := oneProfile(config.Default())
	res.User = "nobody"
	if done, err := dropPrivileges(context.Background(), res, reloadSpec{}, dd); !done || err == nil || len(calls) != 0 {
		t.Fatalf("dropped to an unreachable binary: %v", err)
	}
}
