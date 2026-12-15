package hostrun

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/hostrun/rootplan"
	"github.com/bigbadbyte/runbox/sandboxtest"
	"github.com/bigbadbyte/runbox/uidslots"
)

type rig struct {
	b   *Backend
	e   *sandboxtest.Engine
	l   *Local
	sys *fakeSys
}

func newRig(t *testing.T, mod func(*Config)) rig {
	t.Helper()
	l, sys := newLocal(t)
	e := &sandboxtest.Engine{RuntimeList: []string{"runc"}}
	e.PutImage("img:1", sandboxtest.Image{ID: "sha256:" + imgID, Env: []string{"PATH=/bin", "A=img"},
		Entrypoint: []string{"/entry"}, Cmd: []string{"run"}, Tar: baseTar(t)})
	cfg := Config{Engine: e, Root: l, Sys: sys, Image: "img:1", StateDir: t.TempDir(), RunMB: 16}
	if mod != nil {
		mod(&cfg)
	}
	b, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return rig{b: b, e: e, l: l, sys: sys}
}

func sbSpec(name string) sandbox.Spec {
	return sandbox.Spec{Owner: "own", Name: name, Network: "runners", Env: []string{"A=spec", "B=1"},
		DNS: []string{"10.0.0.53"}, Labels: map[string]string{"k": "v"},
		Mounts: []sandbox.Mount{{Source: "/srv/x", Target: "/x", ReadOnly: true, Receive: true}},
		Limits: sandbox.Limits{CPUMillis: 2000, MemoryBytes: 1 << 30, Pids: 100, CPUShares: 512, Parent: "r.slice"},
		FS:     sandbox.FS{TmpBytes: 3 << 20, TmpNoexec: true, ShmBytes: 1, ReadOnlyPaths: []string{"/etc/ro"}}}
}

func TestNewValidates(t *testing.T) {
	if _, err := New(Config{}); !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatal(err)
	}
	type plain struct{ engine.Engine }
	_, err := New(Config{Engine: plain{&sandboxtest.Engine{}}, Root: &Local{}, Image: "i", Userns: true,
		ImageAuth: engine.ImageAuth{Username: "u"}, StateDir: "rel"})
	for _, want := range []string{"export", "pid", "network", "image auth", "state dir"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q in %v", want, err)
		}
	}
	r := newRig(t, func(c *Config) { c.Userns = true; c.StateDir = "" })
	if !r.b.Properties().Has(sandbox.PropUserNS) || r.b.Name() != Name || !r.b.Features().Has(sandbox.FeatureKeep) {
		t.Fatal("properties/features")
	}
	if r.b.cfg.StateDir == "" || r.b.cfg.UnitPrefix != DefaultUnitPrefix || r.b.cfg.HolderRuntime != DefaultHolderRuntime {
		t.Fatalf("%+v", r.b.cfg)
	}
}

func TestPreflight(t *testing.T) {
	ctx := context.Background()
	old := geteuid
	t.Cleanup(func() { geteuid = old })
	geteuid = func() int { return 0 }
	r := newRig(t, nil)
	if err := r.b.Preflight(ctx); err != nil {
		t.Fatal(err)
	}
	if !r.l.HasImage(imgID) {
		t.Fatal("image not unpacked at preflight")
	}
	geteuid = func() int { return 1000 }
	if err := r.b.Preflight(ctx); err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatal(err)
	}
	geteuid = func() int { return 0 }
	r.sys.checkErr = errBoom
	if err := r.b.Preflight(ctx); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	r.sys.checkErr = nil
	r.b.cfg.Checks = []func(context.Context) error{func(context.Context) error { return errBoom }}
	if err := r.b.Preflight(ctx); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	r.b.cfg.Checks = nil
	r.e.RuntimeList = nil
	if err := r.b.Preflight(ctx); err == nil || !strings.Contains(err.Error(), "runc") {
		t.Fatal(err)
	}
	r.e.RuntimeList = []string{"runc"}
	r.e.Errs = map[string]error{"runtimes": errBoom}
	if err := r.b.Preflight(ctx); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	r.e.Errs = map[string]error{"image": errBoom}
	if err := r.b.Preflight(ctx); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	r.e.Errs = map[string]error{"imageconfig": errBoom}
	if err := r.b.Preflight(ctx); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	// with auth
	r = newRig(t, func(c *Config) { c.ImageAuth = engine.ImageAuth{Username: "u", Password: "p"} })
	if err := r.b.Preflight(ctx); err != nil || r.e.Auth.Username != "u" {
		t.Fatal(err, r.e.Auth)
	}
}

func TestAdoptPreflightSkipsTheImage(t *testing.T) {
	ctx := context.Background()
	old := geteuid
	t.Cleanup(func() { geteuid = old })
	geteuid = func() int { return 0 }
	r := newRig(t, nil)
	r.e.Errs = map[string]error{"image": errBoom}
	if err := sandbox.AdoptPreflight(ctx, r.b); err != nil {
		t.Fatal(err)
	}
	if r.l.HasImage(imgID) || r.e.Exports() != 0 {
		t.Fatal("adopt preflight touched the image")
	}
	r.sys.checkErr = errBoom
	r.e.Errs = nil
	if err := sandbox.AdoptPreflight(ctx, r.b); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
}

func TestRootfsErrors(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	r.e.PutImage("badid", sandboxtest.Image{ID: "sha256:xyz"})
	if _, err := r.b.rootfs(ctx, "badid"); err == nil {
		t.Fatal("bad id")
	}
	r.e.Errs = map[string]error{"export": errBoom}
	if _, err := r.b.rootfs(ctx, "img:1"); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	r.e.Errs = nil
	if _, err := r.b.rootfs(ctx, "img:1"); err != nil || r.e.Exports() != 1 {
		t.Fatal(err, r.e.Exports())
	}
	if _, err := r.b.rootfs(ctx, "img:1"); err != nil || r.e.Exports() != 1 {
		t.Fatal("re-exported", err)
	}
}

func TestCreateLifecycle(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	name := "sandbox-own.r1"
	r.e.SetFile(name, "/etc/resolv.conf", nil) // no container yet: ignored
	sb, err := r.b.Create(ctx, sbSpec("r1"))
	if err != nil {
		t.Fatal(err)
	}
	if sb.ID() != name {
		t.Fatal(sb.ID())
	}
	runs := r.e.Runs()
	h := runs[0]
	if h.Runtime != "runc" || !slices.Equal(h.Init, HolderInit) || !h.ReadOnly || h.Limits.Pids != 8 ||
		h.Mounts[0].Target != DockerTarget || !h.Mounts[0].ReadOnly || h.Labels[engine.LabelBackend] != Name ||
		h.Labels[engine.LabelUserPrefix+"k"] != "v" || h.Network != "runners" || h.Security.CapDrop[0] != "ALL" {
		t.Fatalf("%+v", h)
	}
	st, _ := r.e.Inspect(ctx, name)
	u, ok := r.sys.unit(r.b.unit(st.ID))
	if !ok || u.Slice != "r.slice" || u.Limits.CPUMillis != 2000 || u.Limits.CPUShares != 512 || u.NetPid <= 0 {
		t.Fatalf("%+v %v", u, ok)
	}
	var sp rootplan.Spec
	d := r.l.layout().sandbox(name)
	readJSON(t, d.spec(), &sp)
	if !slices.Equal(sp.Argv, []string{"/entry", "run"}) || sp.TmpMB != 3 || !sp.TmpNoexec || sp.ShmMB != 1 || sp.RunMB != 16 ||
		!slices.Equal(sp.Env, []string{"PATH=/bin", "A=spec", "B=1", "HOSTNAME=r1"}) || len(sp.Binds) != 2 || !sp.Binds[1].Slave {
		t.Fatalf("%+v", sp)
	}
	if b, _ := os.ReadFile(filepath.Join(d.merged(), "etc/resolv.conf")); string(b) != "nameserver 10.0.0.53\n" {
		t.Fatalf("resolv %q", b)
	}
	checkRunning(t, r, sb, d, u.NetPid)
	waitEnds(t, r, sb)
	checkRemoved(t, r, sb, d.dir)
}

func checkRunning(t *testing.T, r rig, sb sandbox.Sandbox, d sandboxDirs, netPid int) {
	t.Helper()
	ctx := context.Background()
	infos, err := r.b.List(ctx, "own")
	if err != nil || len(infos) != 1 || !infos[0].Running || infos[0].Held || infos[0].Labels["k"] != "v" {
		t.Fatalf("%+v %v", infos, err)
	}
	if _, err := sb.Exec(ctx, sandbox.ProcessSpec{Args: []string{"x"}}); !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(d.merged(), "run"), 0o755)
	_ = os.WriteFile(filepath.Join(d.merged(), "run/p"), []byte("x"), 0o644)
	if b, err := sb.(sandbox.FileReader).ReadFile(ctx, "/run/p"); err != nil || string(b) != "x" {
		t.Fatalf("%q %v", b, err)
	}
	if pid, err := sb.(sandbox.Pider).InitPid(ctx); err != nil || pid != netPid {
		t.Fatal(pid, err)
	}
}

func checkRemoved(t *testing.T, r rig, sb sandbox.Sandbox, dir string) {
	t.Helper()
	ctx := context.Background()
	if err := sb.Stop(ctx, time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.(sandbox.Pider).InitPid(ctx); !errors.Is(err, sandbox.ErrStopped) {
		t.Fatal(err)
	}
	if err := sb.Remove(ctx); err != nil || sb.Remove(ctx) != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("root left")
	}
	if _, err := r.e.Inspect(ctx, sb.ID()); !errors.Is(err, engine.ErrNotFound) {
		t.Fatal("holder left")
	}
	if err := sb.Stop(ctx, 0); !errors.Is(err, sandbox.ErrRemoved) {
		t.Fatal(err)
	}
	if _, err := sb.(sandbox.FileReader).ReadFile(ctx, "/x"); !errors.Is(err, sandbox.ErrRemoved) {
		t.Fatal(err)
	}
	if st, err := sb.Wait(ctx); err != nil || st.Code != -1 {
		t.Fatal(st, err)
	}
}

func waitEnds(t *testing.T, r rig, sb sandbox.Sandbox) {
	t.Helper()
	old := waitPoll
	t.Cleanup(func() { waitPoll = old })
	waitPoll = time.Millisecond
	cctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := sb.Wait(cctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("wait returned while running:", err)
	}
	r.sys.end()
	if st, err := sb.Wait(context.Background()); err != nil || st.Code != -1 {
		t.Fatal(st, err)
	}
}

func TestCreateDefaultsAndDNS(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, func(c *Config) {
		c.HostDNS = func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("1.1.1.1")} }
	})
	s := sandbox.Spec{Owner: "own", Name: "d", Init: []string{"/my"}, Image: "other:2"}
	r.e.PutImage("other:2", sandboxtest.Image{ID: "sha256:" + strings.Repeat("b", 64), Tar: baseTar(t)})
	sb, err := r.b.Create(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	d := r.l.layout().sandbox(sb.ID())
	var sp rootplan.Spec
	readJSON(t, d.spec(), &sp)
	if !slices.Equal(sp.Argv, []string{"/my"}) || sp.TmpMB != 0 {
		t.Fatalf("%+v", sp)
	}
	if b, _ := os.ReadFile(filepath.Join(d.merged(), "etc/resolv.conf")); string(b) != "nameserver 1.1.1.1\n" {
		t.Fatalf("resolv %q", b)
	}
	// the holder's resolv.conf wins without userns
	r2 := newRig(t, nil)
	r2.e.Errs = nil
	orig := r2.b.cfg.Engine
	r2.b.cfg.Engine = &holderResolv{Engine: r2.e}
	sb, err = r2.b.Create(ctx, sandbox.Spec{Owner: "own", Name: "h"})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(r2.l.layout().sandbox(sb.ID()).merged(), "etc/resolv.conf")); string(b) != "nameserver 127.0.0.11\n" {
		t.Fatalf("resolv %q", b)
	}
	r2.b.cfg.Engine = orig
	// no DNS at all
	if _, err := r2.b.Create(ctx, sandbox.Spec{Owner: "own", Name: "n"}); err == nil || !strings.Contains(err.Error(), "DNS") {
		t.Fatal(err)
	}
}

// holderResolv: an engine whose holders have a resolv.conf.
type holderResolv struct{ *sandboxtest.Engine }

func (h *holderResolv) ReadFile(context.Context, string, string) ([]byte, error) {
	return []byte("nameserver 127.0.0.11\n"), nil
}

func TestCreateRejects(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, func(c *Config) { c.Userns = true })
	bad := []sandbox.Spec{
		{Owner: "own", Name: "a", Limits: sandbox.Limits{Parent: "/sys/fs/cgroup/x"}},
		{Owner: "own", Name: "b", Network: "n", Keep: sandbox.Keep{Key: "k", Volumes: []sandbox.KeepVolume{{Name: "v", Target: "/v"}}}},
		{Owner: "own", Name: "c"},
		{Owner: "own", Name: "d", Network: "n", UIDMap: []sandbox.IDMapping{{Size: 1}}},
		{Owner: "own", Name: "e", Network: sandbox.NetworkHost},
	}
	for _, s := range bad {
		if _, err := r.b.Create(ctx, s); err == nil {
			t.Errorf("%s accepted", s.Name)
		}
	}
}

func TestCreateFailuresCleanUp(t *testing.T) {
	ctx := context.Background()
	for op, want := range map[string]string{"image": "image", "imageconfig": "image", "run": "holder", "pid": "pid"} {
		r := newRig(t, nil)
		r.e.Errs = map[string]error{op: errBoom}
		s := sbSpec("f")
		if op == "image" {
			s.Image = "missing:1"
		}
		if _, err := r.b.Create(ctx, s); !errors.Is(err, errBoom) {
			t.Errorf("%s: %v (%s)", op, err, want)
		}
		r.e.Errs = nil
		if _, err := os.Stat(r.l.layout().sandbox("sandbox-own.f").dir); !os.IsNotExist(err) {
			t.Errorf("%s: root left", op)
		}
		if _, err := r.e.Inspect(ctx, "sandbox-own.f"); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("%s: holder left", op)
		}
	}
	r := newRig(t, nil)
	r.sys.startErr = errBoom
	if _, err := r.b.Create(ctx, sbSpec("f")); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	r.sys.startErr = nil
	if err := r.l.MakeDirs("x"); err != nil {
		t.Fatal(err)
	}
	r.l.Dir = "/proc/nonexistent/forbidden"
	if _, err := r.b.Create(ctx, sbSpec("g")); err == nil {
		t.Fatal("made dirs under /proc")
	}
}

func TestCreateUserns(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, func(c *Config) { c.Userns = true })
	a, _ := uidslots.New(uidslots.Block{Owner: "o", Base: 0x70000000, Size: 65536, Slots: 2}, filepath.Join(r.l.Dir, "userns"), "")
	r.l.Slots = a
	r.e.SetNetwork("runners", netip.MustParseAddr("10.1.0.1"), 24)
	sb, err := r.b.Create(ctx, sbSpec("u"))
	if err != nil {
		t.Fatal(err)
	}
	d := r.l.layout().sandbox(sb.ID())
	var sp rootplan.Spec
	readJSON(t, d.spec(), &sp)
	if sp.Net == nil || sp.Net.IP != "10.1.0.2" || sp.Net.GW != "10.1.0.1" || sp.Net.PrefixLen != 24 || sp.ResolvConf != "nameserver 10.0.0.53\n" {
		t.Fatalf("%+v", sp)
	}
	_ = os.WriteFile(d.netpid(), []byte("4321\n"), 0o600)
	if pid, err := sb.(sandbox.Pider).InitPid(ctx); err != nil || pid != 4321 {
		t.Fatal(pid, err)
	}
	for _, op := range []string{"netconfig", "ip"} {
		r.e.Errs = map[string]error{op: errBoom}
		if _, err := r.b.Create(ctx, sbSpec("u"+op)); !errors.Is(err, errBoom) {
			t.Errorf("%s: %v", op, err)
		}
	}
}

func TestInventory(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	sb, err := r.b.Create(ctx, sbSpec("i"))
	if err != nil {
		t.Fatal(err)
	}
	r.e.Put("sandbox-own.fake", map[string]string{engine.LabelManaged: "true", engine.LabelOwner: "own",
		engine.LabelBackend: Name, engine.LabelName: "other"}, true) // name mismatch: not ours
	infos, err := r.b.List(ctx, "own")
	if err != nil || len(infos) != 1 {
		t.Fatalf("%+v %v", infos, err)
	}
	if _, err := r.b.Adopt(ctx, sb.ID(), "else"); !errors.Is(err, sandbox.ErrForeign) {
		t.Fatal(err)
	}
	for _, id := range []string{"../x", "gone"} {
		if _, err := r.b.Adopt(ctx, id, "own"); !errors.Is(err, sandbox.ErrNotFound) {
			t.Fatal(id, err)
		}
	}
	got, err := r.b.Adopt(ctx, sb.ID(), "own")
	if err != nil || got.ID() != sb.ID() {
		t.Fatal(err)
	}
	if infos, _ := r.b.List(ctx, "own"); infos[0].Held {
		t.Fatal("held by self")
	}
	if err := got.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.b.claimPath(sb.ID())); !os.IsNotExist(err) {
		t.Fatal("claim left")
	}
	r.e.Errs = map[string]error{"inspect": errBoom, "list": errBoom}
	if _, err := r.b.Adopt(ctx, "x", "own"); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	if _, err := r.b.List(ctx, "own"); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	r.e.Errs = nil
	r.b.cfg.StateDir = "/proc/forbidden"
	sb2, _ := r.b.Create(ctx, sbSpec("j"))
	if _, err := r.b.Adopt(ctx, sb2.ID(), "own"); err == nil {
		t.Fatal("claim under /proc")
	}
	if p := parseHolder("1/x/ns"); p.PID != 0 {
		t.Fatal(p)
	}
	if p := parseHolder("bad"); p.PID != 0 {
		t.Fatal(p)
	}
}

func TestSandboxErrors(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	sb, err := r.b.Create(ctx, sbSpec("e"))
	if err != nil {
		t.Fatal(err)
	}
	r.e.Errs = map[string]error{"inspect": errBoom}
	for name, f := range map[string]func() error{
		"wait":   func() error { _, err := sb.Wait(ctx); return err },
		"stop":   func() error { return sb.Stop(ctx, 0) },
		"remove": func() error { return sb.Remove(ctx) },
		"read":   func() error { _, err := sb.(sandbox.FileReader).ReadFile(ctx, "/x"); return err },
		"pid":    func() error { _, err := sb.(sandbox.Pider).InitPid(ctx); return err },
	} {
		if err := f(); !errors.Is(err, errBoom) {
			t.Errorf("%s: %v", name, err)
		}
	}
	r.e.Errs = nil
	r.sys.stopErr = errBoom
	if err := sb.Stop(ctx, 0); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	if err := sb.Remove(ctx); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	r.sys.stopErr = nil
	r.e.Errs = map[string]error{"stop": errBoom}
	if err := sb.Stop(ctx, 0); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	r.e.Errs = map[string]error{"remove": errBoom}
	if err := sb.Remove(ctx); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	r.e.Errs = nil
	r.sys.unmntErr = errBoom
	if err := sb.Remove(ctx); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	r.sys.unmntErr = nil
	// holder gone: stop is a no-op, remove still cleans the root
	_ = r.e.Remove(ctx, sb.ID())
	if err := sb.Stop(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err := sb.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	// a foreign container under the name
	r.e.Put("sandbox-own.z", map[string]string{"x": "y"}, true)
	h := r.b.handle("sandbox-own.z")
	if err := h.Remove(ctx); !errors.Is(err, sandbox.ErrForeign) {
		t.Fatal(err)
	}
}

func TestReset(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil)
	if err := r.b.Reset(ctx, "Bad Owner", sandbox.Keep{Key: "k"}); err == nil {
		t.Fatal("bad owner")
	}
	sd := r.l.layout().sticky("own.k")
	_ = os.MkdirAll(sd, 0o700)
	if err := r.b.Reset(ctx, "own", sandbox.Keep{Key: "k"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sd); !os.IsNotExist(err) {
		t.Fatal("state kept")
	}
	// a kept sandbox round trip through the backend
	s := sbSpec("k1")
	s.Keep = sandbox.Keep{Key: "k", Volumes: []sandbox.KeepVolume{{Name: "docker", Target: DockerTarget}}}
	sb, err := r.b.Create(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(sd, "base")); err != nil {
		t.Fatal("not kept:", err)
	}
}

func TestDirAndUnit(t *testing.T) {
	r := newRig(t, nil)
	if r.b.dir() != r.l.Dir {
		t.Fatal(r.b.dir())
	}
	r.b.cfg.Root = struct{ Root }{r.l}
	if r.b.dir() != DefaultDir {
		t.Fatal(r.b.dir())
	}
	r.b.cfg.Dir = "/d"
	if r.b.dir() != "/d" {
		t.Fatal(r.b.dir())
	}
	if r.b.unit("0123456789abcdef") != DefaultUnitPrefix+"0123456789ab" || r.b.unit("c1") != DefaultUnitPrefix+"c1" {
		t.Fatal("unit")
	}
	if r.b.holderName("a/b", "n") != "sandbox-a_b.n" {
		t.Fatal(r.b.holderName("a/b", "n"))
	}
	if mib(0) != 0 || mib(1) != 1 || mib(1<<20) != 1 || mib(1<<20+1) != 2 {
		t.Fatal("mib")
	}
}
