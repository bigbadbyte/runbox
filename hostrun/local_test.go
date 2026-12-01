package hostrun

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/hostrun/rootplan"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/uidslots"
)

func newLocal(t *testing.T) (*Local, *fakeSys) {
	t.Helper()
	s := newFakeSys()
	return &Local{Sys: s, Dir: t.TempDir(), Helper: []string{"/self", "host-runner-sandbox"}}, s
}

func unpacked(t *testing.T, l *Local) {
	t.Helper()
	if err := l.UnpackImage(imgID, bytes.NewReader(baseTar(t))); err != nil {
		t.Fatal(err)
	}
}

func spec(l *Local, name string) rootplan.Spec {
	root, docker := SandboxDirs(l.Dir, name)
	return rootplan.Spec{Root: root, Hostname: name, Argv: []string{"/init"},
		Binds: []rootplan.Bind{{Source: docker, Target: DockerTarget}}}
}

func TestUnpackImage(t *testing.T) {
	l, _ := newLocal(t)
	if l.HasImage(imgID) || l.HasImage("bad") {
		t.Fatal("image before unpack")
	}
	if err := l.UnpackImage("bad", strings.NewReader("")); err == nil {
		t.Fatal("bad id unpacked")
	}
	unpacked(t, l)
	if !Unpacked(l.Dir, imgID) || Unpacked("", imgID) || !ValidImageID(imgID) || ValidImageID("x") {
		t.Fatal("Unpacked / ValidImageID")
	}
	root := l.layout().rootfs(imgID)
	if b, err := os.ReadFile(filepath.Join(root, "etc/os-release")); err != nil || string(b) != "ID=test\n" {
		t.Fatalf("%q %v", b, err)
	}
	if st, err := os.Stat(filepath.Join(root, "bin/sudo")); err != nil || st.Mode()&os.ModeSetuid == 0 {
		t.Fatalf("setuid lost: %v %v", st, err)
	}
	if dst, err := os.Readlink(filepath.Join(root, "bin/sh")); err != nil || dst != "busybox" {
		t.Fatalf("%q %v", dst, err)
	}
	if _, err := os.Stat(filepath.Join(root, "dev/null")); err == nil {
		t.Fatal("device extracted")
	}
	// again: the stream is drained, nothing changes
	r := strings.NewReader("not a tar")
	if err := l.UnpackImage(imgID, r); err != nil || r.Len() != 0 {
		t.Fatalf("%v %d", err, r.Len())
	}
	if err := l.UnpackImage(strings.Repeat("e", 64), strings.NewReader("not a tar")); err == nil {
		t.Fatal("broken tar unpacked")
	}
	if _, err := os.Stat(l.layout().rootfs(strings.Repeat("e", 64)) + ".tmp"); err == nil {
		t.Fatal("tmp left")
	}
	bad := &Local{Sys: newFakeSys(), Dir: filepath.Join(l.Dir, "rootfs", imgID, ".complete", "x")}
	if err := bad.UnpackImage(imgID, bytes.NewReader(baseTar(t))); err == nil {
		t.Fatal("unpack under a file")
	}
}

func TestUntarRefusesEscapes(t *testing.T) {
	for name, es := range map[string][]entry{
		"link out":     {{name: "a", typ: tar.TypeLink, link: "../../etc/passwd"}},
		"through link": {{name: "d", typ: tar.TypeSymlink, link: "/etc"}, {name: "d/passwd", typ: tar.TypeReg, body: "x"}},
	} {
		dst := t.TempDir()
		if err := untar(bytes.NewReader(imageTar(t, es...)), dst); err == nil {
			t.Errorf("%s: extracted", name)
		}
	}
	dst := t.TempDir()
	if err := untar(bytes.NewReader(imageTar(t, entry{name: "../x", typ: tar.TypeReg})), dst); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "x")); err != nil {
		t.Fatal("../x not confined to the root:", err) // cleaned against / first
	}
}

func TestUntarErrors(t *testing.T) {
	dst := t.TempDir()
	if err := os.WriteFile(filepath.Join(dst, "f"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, es := range [][]entry{
		{{name: "f/x", typ: tar.TypeReg}},
		{{name: "f/", typ: tar.TypeDir}},
	} {
		if err := untar(bytes.NewReader(imageTar(t, es...)), dst); err == nil {
			t.Error("extracted under a file")
		}
	}
	if err := os.Mkdir(filepath.Join(dst, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := untar(bytes.NewReader(imageTar(t, entry{name: "d", typ: tar.TypeReg})), dst); err == nil {
		t.Error("file over a directory")
	}
	old := chownFunc
	t.Cleanup(func() { chownFunc = old })
	chownFunc = func(string, int, int) error { return errBoom }
	if err := untar(bytes.NewReader(imageTar(t, entry{name: "g", typ: tar.TypeReg})), dst); !errors.Is(err, errBoom) {
		t.Error(err)
	}
	if setBits(0o7000) != os.ModeSetuid|os.ModeSetgid|os.ModeSticky {
		t.Error("set bits")
	}
}

func TestPruneRootfs(t *testing.T) {
	l, _ := newLocal(t)
	ids := []string{strings.Repeat("1", 64), strings.Repeat("2", 64), strings.Repeat("3", 64), strings.Repeat("4", 64)}
	// a sandbox uses the oldest
	d := l.layout().sandbox("r")
	_ = os.MkdirAll(d.dir, 0o700)
	_ = os.WriteFile(d.lower(), []byte(l.layout().rootfs(ids[0])+"\n"), 0o600)
	for i, id := range ids {
		if err := l.UnpackImage(id, bytes.NewReader(baseTar(t))); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(time.Duration(i-10) * time.Minute)
		_ = os.Chtimes(filepath.Join(l.layout().rootfs(id), completeMarker), mt, mt)
	}
	pruneRootfs(l.layout(), l.layout().rootfs(ids[3]), 2)
	for i, want := range []bool{true, false, true, true} {
		if got := l.HasImage(ids[i]); got != want {
			t.Errorf("image %d kept=%v, want %v", i, got, want)
		}
	}
	pruneRootfs(layout{filepath.Join(l.Dir, "none")}, filepath.Join(l.Dir, "none", "rootfs", "x"), 1)
}

func TestMakeDirsAndNames(t *testing.T) {
	l, _ := newLocal(t)
	for _, n := range []string{"", ".", "..", "a/b", "a\nb", strings.Repeat("x", 129)} {
		if err := l.MakeDirs(n); err == nil {
			t.Errorf("name %q accepted", n)
		}
	}
	if err := l.MakeDirs("r"); err != nil {
		t.Fatal(err)
	}
	d := l.layout().sandbox("r")
	for dir, mode := range map[string]os.FileMode{d.dir: 0o711, d.upper(): 0o755, d.work(): 0o700, d.docker(): 0o710} {
		if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != mode {
			t.Errorf("%s: %v %v", dir, st, err)
		}
	}
	var dflt Local
	if dflt.layout().dir != DefaultDir {
		t.Error("default dir")
	}
}

func TestPrepareRoot(t *testing.T) {
	l, sys := newLocal(t)
	p := Prepare{Sandbox: "r", ImageID: imgID, Holder: "hid", ResolvConf: "nameserver 1.1.1.1\n", Hostname: "r", Spec: spec(l, "r")}
	if err := l.PrepareRoot(p); err == nil {
		t.Fatal("prepared without the image")
	}
	unpacked(t, l)
	if err := l.PrepareRoot(Prepare{Sandbox: "a/b"}); err == nil {
		t.Fatal("bad name")
	}
	bad := p
	bad.Spec.Root = "/elsewhere"
	if err := l.PrepareRoot(bad); err == nil {
		t.Fatal("foreign root")
	}
	l.Allowed = func(p string) bool { return p == "/ok" }
	bad = p
	bad.Spec.Binds = append(bad.Spec.Binds, rootplan.Bind{Source: "/etc", Target: "/x"})
	if err := l.PrepareRoot(bad); err == nil {
		t.Fatal("disallowed bind")
	}
	p.Spec.Binds = append(p.Spec.Binds, rootplan.Bind{Source: "/ok", Target: "/x"})
	p.Spec.Userns = &rootplan.UsernsSpec{UIDBase: 1} // the request's choice is ignored
	if err := l.PrepareRoot(p); err != nil {
		t.Fatal(err)
	}
	d := l.layout().sandbox("r")
	if sys.mounts[d.merged()] != l.layout().rootfs(imgID) {
		t.Fatalf("mounts %v", sys.mounts)
	}
	var got rootplan.Spec
	b, _ := os.ReadFile(d.spec())
	if err := json.Unmarshal(b, &got); err != nil || got.Userns != nil || got.Root != d.merged() {
		t.Fatalf("%+v %v", got, err)
	}
	for f, want := range map[string]string{
		filepath.Join(d.merged(), "etc/resolv.conf"): "nameserver 1.1.1.1\n", filepath.Join(d.merged(), "etc/hostname"): "r\n",
		filepath.Join(d.dir, "holder"): "hid\n", d.lower(): l.layout().rootfs(imgID) + "\n",
	} {
		if b, err := os.ReadFile(f); err != nil || string(b) != want {
			t.Errorf("%s: %q %v", f, b, err)
		}
	}
	if st, _ := os.Stat(d.spec()); st.Mode().Perm() != 0o600 {
		t.Error("spec mode")
	}
	sys.mountErr = errBoom
	if err := l.PrepareRoot(p); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
}

func TestPrepareRootUserns(t *testing.T) {
	l, sys := newLocal(t)
	a, err := uidslots.New(uidslots.Block{Owner: "o", Base: 0x70000000, Size: 65536, Slots: 2}, filepath.Join(l.Dir, "userns"), "")
	if err != nil {
		t.Fatal(err)
	}
	l.Slots = a
	unpacked(t, l)
	p := Prepare{Sandbox: "r", ImageID: imgID, ResolvConf: "nameserver 9.9.9.9\n", Spec: spec(l, "r")}
	if err := l.PrepareRoot(p); err == nil {
		t.Fatal("userns without net")
	}
	p.Spec.Net = &rootplan.NetSpec{If: "eth0", IP: "10.0.0.2", PrefixLen: 24, GW: "10.0.0.1"}
	if err := l.PrepareRoot(p); err != nil {
		t.Fatal(err)
	}
	if len(sys.mounts) != 0 {
		t.Fatal("overlay mounted on the root side")
	}
	var got rootplan.Spec
	b, _ := os.ReadFile(l.layout().sandbox("r").spec())
	if err := json.Unmarshal(b, &got); err != nil || got.Userns == nil || got.Userns.UIDBase != 0x70000000 ||
		got.ResolvConf != "nameserver 9.9.9.9\n" {
		t.Fatalf("%+v %v", got, err)
	}
	// a stale slot (sandbox dir gone) is taken over
	if _, err := a.Claim("gone"); err != nil {
		t.Fatal(err)
	}
	p2 := p
	p2.Sandbox, p2.Spec = "s", spec(l, "s")
	p2.Spec.Net = p.Spec.Net
	if err := l.PrepareRoot(p2); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Lookup("gone"); ok {
		t.Fatal("stale slot kept")
	}
	if err := l.CleanupRoot("r"); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Lookup("r"); ok {
		t.Fatal("slot not released")
	}
	old := chownFunc
	t.Cleanup(func() { chownFunc = old })
	chownFunc = func(string, int, int) error { return errBoom }
	p.Sandbox, p.Spec.Root, p.Spec.Binds = "t", spec(l, "t").Root, spec(l, "t").Binds
	if err := l.PrepareRoot(p); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
}

func TestCleanupRoot(t *testing.T) {
	l, sys := newLocal(t)
	if err := l.CleanupRoot("a/b"); err == nil {
		t.Fatal("bad name")
	}
	if err := l.MakeDirs("r"); err != nil {
		t.Fatal(err)
	}
	sys.unmntErr = errBoom
	if err := l.CleanupRoot("r"); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	sys.unmntErr = nil
	if err := l.CleanupRoot("r"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(l.layout().sandbox("r").dir); !os.IsNotExist(err) {
		t.Fatal("dir left")
	}
}

func TestNetPidStartUnitReadFile(t *testing.T) {
	l, sys := newLocal(t)
	if _, err := l.NetPid("a/b"); err == nil {
		t.Fatal("bad name")
	}
	if err := l.MakeDirs("r"); err != nil {
		t.Fatal(err)
	}
	d := l.layout().sandbox("r")
	if _, err := l.NetPid("r"); err == nil {
		t.Fatal("no netpid file")
	}
	for content, ok := range map[string]bool{"1\n": false, "x": false, "4242\n": true} {
		_ = os.WriteFile(d.netpid(), []byte(content), 0o600)
		if pid, err := l.NetPid("r"); (err == nil) != ok || ok && pid != 4242 {
			t.Errorf("%q: %d %v", content, pid, err)
		}
	}
	if err := l.StartUnit(UnitRequest{Sandbox: "a/b"}); err == nil {
		t.Fatal("bad name")
	}
	u := UnitRequest{Sandbox: "r", Unit: "u1", Slice: "s.slice", NetPid: 7, Limits: UnitLimits{Pids: 5}}
	if err := l.StartUnit(u); err != nil {
		t.Fatal(err)
	}
	got, _ := sys.unit("u1")
	if strings.Join(got.Argv, " ") != "/self host-runner-sandbox "+d.spec() || got.NetPid != 7 || got.Slice != "s.slice" || got.Limits.Pids != 5 {
		t.Fatalf("%+v", got)
	}
	if !l.UnitActive("u1") || l.StopUnit("u1") != nil || l.UnitActive("u1") {
		t.Fatal("unit lifecycle")
	}
	l.Helper = nil
	if err := l.StartUnit(u); err == nil {
		t.Fatal("no helper")
	}
	// ReadFile: inside only, also through a planted symlink
	_ = os.MkdirAll(filepath.Join(d.merged(), "run"), 0o755)
	_ = os.WriteFile(filepath.Join(d.merged(), "run/phase"), []byte("ok"), 0o644)
	_ = os.Symlink("/etc/hostname", filepath.Join(d.merged(), "run/evil"))
	if b, err := l.ReadFile("r", "../../run/phase"); err != nil || string(b) != "ok" {
		t.Fatalf("%q %v", b, err)
	}
	if _, err := l.ReadFile("r", "/run/evil"); err == nil {
		t.Fatal("symlink escaped")
	}
	if _, err := l.ReadFile("r", "/none"); err == nil {
		t.Fatal("missing file")
	}
	if _, err := l.ReadFile("a/b", "/x"); err == nil {
		t.Fatal("bad name")
	}
	if _, err := l.ReadFile("nosuch", "/x"); err == nil {
		t.Fatal("no root")
	}
}

func TestSticky(t *testing.T) {
	l, _ := newLocal(t)
	unpacked(t, l)
	if StickyKey("Own/er", "Key") != "own_er.key" {
		t.Fatal(StickyKey("Own/er", "Key"))
	}
	p := Prepare{Sandbox: "r", ImageID: imgID, Sticky: "o.k", Hostname: "r", ResolvConf: "x", Spec: spec(l, "r")}
	bad := p
	bad.Sticky = "../x"
	if err := l.PrepareRoot(bad); err == nil {
		t.Fatal("bad key")
	}
	if err := l.PrepareRoot(p); err != nil {
		t.Fatal(err)
	}
	d := l.layout().sandbox("r")
	_ = os.WriteFile(filepath.Join(d.upper(), "state"), []byte("1"), 0o644)
	_ = os.WriteFile(filepath.Join(d.docker(), "img"), []byte("2"), 0o644)
	if err := l.CleanupRoot("r"); err != nil {
		t.Fatal(err)
	}
	sd := l.layout().sticky("o.k")
	if b, _ := os.ReadFile(filepath.Join(sd, "base")); string(b) != imgID+"\n" {
		t.Fatalf("base %q", b)
	}
	// next sandbox with the key starts from the state
	p.Sandbox, p.Spec = "r2", spec(l, "r2")
	if err := l.PrepareRoot(p); err != nil {
		t.Fatal(err)
	}
	d2 := l.layout().sandbox("r2")
	if b, err := os.ReadFile(filepath.Join(d2.upper(), "state")); err != nil || string(b) != "1" {
		t.Fatalf("%q %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(d2.docker(), "img")); err != nil || string(b) != "2" {
		t.Fatalf("%q %v", b, err)
	}
	if err := l.CleanupRoot("r2"); err != nil {
		t.Fatal(err)
	}
	stickyOtherImage(t, l, p)
}

// stickyOtherImage: kept state of another image is not used; reset and a
// broken record.
func stickyOtherImage(t *testing.T, l *Local, p Prepare) {
	t.Helper()
	// another image: start over
	other := strings.Repeat("a", 64)
	if err := l.UnpackImage(other, bytes.NewReader(baseTar(t))); err != nil {
		t.Fatal(err)
	}
	p.Sandbox, p.Spec, p.ImageID = "r3", spec(l, "r3"), other
	if err := l.PrepareRoot(p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(l.layout().sandbox("r3").upper(), "state")); err == nil {
		t.Fatal("state of another image used")
	}
	if err := l.StickyReset("../x"); err == nil {
		t.Fatal("bad key reset")
	}
	if err := l.StickyReset("o.k"); err != nil {
		t.Fatal(err)
	}
	// a broken sticky record is ignored
	_ = os.WriteFile(l.layout().sandbox("r3").stickyF(), []byte("junk"), 0o600)
	if err := l.CleanupRoot("r3"); err != nil {
		t.Fatal(err)
	}
}
