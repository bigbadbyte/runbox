package hostrun

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/hostrun/rootplan"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/testenv"
)

// liveHelperArg makes the test binary the sandbox helper (TestMain).
const liveHelperArg = "hostrun-live-helper"

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == liveHelperArg {
		os.Exit(Helper(os.Args[2:]))
	}
	if err := testenv.Gate("hostrun"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(m.Run())
}

// liveSys is HostSys with the unit started directly in its own cgroup (a
// test container has no systemd); mounts, overlay and helper are real.
type liveSys struct {
	HostSys
	t   *testing.T
	cmd *exec.Cmd
}

func (s *liveSys) StartUnit(u Unit) error {
	cg := filepath.Join(cgroupRoot, u.Name+".service")
	if err := os.MkdirAll(cg, 0o755); err != nil {
		return err
	}
	f, err := os.Open(cg)
	if err != nil {
		return err
	}
	defer f.Close()
	var out bytes.Buffer
	s.cmd = exec.Command(u.Argv[0], u.Argv[1:]...)
	s.cmd.Env = append(os.Environ(), EnvNetPid+"="+strconv.Itoa(u.NetPid))
	s.cmd.Stdout, s.cmd.Stderr = &out, &out
	s.cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(f.Fd())}
	s.t.Cleanup(func() { s.t.Logf("helper output:\n%s", out.String()) })
	return s.cmd.Start()
}

func (s *liveSys) StopUnit(string) error  { return nil }
func (s *liveSys) UnitActive(string) bool { return s.cmd != nil && s.cmd.ProcessState == nil }

// liveImage is an image export of this container's busybox and libc.
func liveImage(t *testing.T) (string, []byte) {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, d := range []string{"bin", "lib", "proc", "sys", "dev", "run", "tmp", "etc"} {
		_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d + "/", Mode: 0o755})
	}
	files, _ := filepath.Glob("/lib/*.so*")
	for _, p := range append(files, "/bin/busybox") {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Skip("no busybox image here:", err)
		}
		_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: strings.TrimPrefix(p, "/"), Mode: 0o755, Size: int64(len(data))})
		_, _ = tw.Write(data)
	}
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: "bin/sh", Linkname: "busybox"})
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: "lib64", Linkname: "lib"})
	_ = tw.Close()
	sum := sha256.Sum256(b.Bytes())
	return hex.EncodeToString(sum[:]), b.Bytes()
}

// A real host sandbox: unpacked image, overlay root, the two-stage helper
// (holder's network, new mount/pid/uts/ipc/cgroup namespaces, pivot, caps
// dropped), then cleanup. Root in a disposable container only.
func TestLiveSandbox(t *testing.T) {
	testenv.RequireDisposableRoot(t)
	dir := t.TempDir()
	if err := syscall.Mount("tmpfs", dir, "tmpfs", 0, "mode=755"); err != nil { // overlay upper can't be on overlayfs
		t.Fatal(err)
	}
	defer func() { _ = syscall.Unmount(dir, syscall.MNT_DETACH) }()
	if err := syscall.Mount("", "/sys/fs/cgroup", "", syscall.MS_REMOUNT, ""); err != nil {
		t.Fatal("cgroup rw:", err)
	}
	sys := &liveSys{t: t}
	self, _ := os.Executable()
	l := &Local{Sys: sys, Dir: dir, Helper: []string{self, liveHelperArg}}
	id, img := liveImage(t)
	if err := l.UnpackImage(id, bytes.NewReader(img)); err != nil || !l.HasImage(id) {
		t.Fatal(err)
	}
	const name = "sandbox-live.r1"
	root, _ := SandboxDirs(dir, name)
	if err := l.MakeDirs(name); err != nil {
		t.Fatal(err)
	}
	script := `b=/bin/busybox; echo "$$ $($b hostname) $($b cat /proc/1/comm)" > /result; $b ls /dev/null /sys/fs/cgroup/cgroup.procs >> /result; ` +
		`$b grep CapBnd /proc/self/status >> /result; exit 7`
	sp := rootplan.Spec{Root: root, Hostname: "r1", Env: []string{"PATH=/bin"}, Argv: []string{"/bin/sh", "-c", script}}
	if err := l.PrepareRoot(Prepare{Sandbox: name, ImageID: id, Holder: "h", Spec: sp}); err != nil {
		t.Fatal(err)
	}
	if err := l.StartUnit(UnitRequest{Sandbox: name, Unit: "live-r1", NetPid: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	err := sys.cmd.Wait()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 7 {
		t.Fatalf("exit: %v", err)
	}
	got, err := l.ReadFile(name, "/result")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(got)), "\n")
	t.Logf("%q", lines)
	if len(lines) != 4 || lines[0] != "1 r1 sh" || lines[1] != "/dev/null" {
		t.Fatalf("sandbox saw %q", lines)
	}
	if bnd, _ := strconv.ParseUint(strings.TrimSpace(strings.TrimPrefix(lines[3], "CapBnd:")), 16, 64); bnd&(1<<16|1<<22) != 0 {
		t.Fatalf("caps not dropped: %s", lines[3])
	}
	if err := l.CleanupRoot(name); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("sandbox dir left:", err)
	}
}
