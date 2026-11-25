package runc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/testenv"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/uidslots"
)

// Two tenants under uid slots in real runc containers: A's /data belongs to
// A's range (0700); B, root in its own range, can neither read it through a
// read-only mount nor get it as a writable one (RFC 056).
func TestUIDSlotsLive(t *testing.T) {
	if os.Getenv("WISP_TEST_OCI") == "" {
		t.Skip("set WISP_TEST_OCI=1 to run live OCI runtime tests (needs runc + root)")
	}
	testenv.RequireDisposableRoot(t)
	b := liveSlotsBackend(t)
	data := sandboxtest.TraversableTempDir(t)
	a := liveCreate(t, b, sandbox.Spec{Owner: "tenant-a", Name: "slot-a", Mounts: []sandbox.Mount{{Source: data, Target: "/data"}}})
	if out, err := liveSh(a, "echo secret > /data/s && cat /data/s && id -u"); err != nil || !strings.HasPrefix(out, "secret\n0\n") {
		t.Fatalf("tenant a: %q %v", out, err)
	}
	ra, _ := b.cfg.UIDSlots.Lookup("tenant-a")
	if fi, err := os.Stat(data); err != nil || fi.Sys().(*syscall.Stat_t).Uid != ra.Base || fi.Mode().Perm() != 0o700 {
		t.Fatalf("data on the host: %v %v", fi, err)
	}
	bs := liveCreate(t, b, sandbox.Spec{Owner: "tenant-b", Name: "slot-b", Mounts: []sandbox.Mount{{Source: data, Target: "/peek", ReadOnly: true}}})
	out, err := liveSh(bs, "cat /peek/s; ls /peek")
	t.Logf("tenant b reading a's data: %q %v", out, err)
	if err == nil || strings.Contains(out, "secret") {
		t.Fatal("tenant b read tenant a's data")
	}
	_, err = b.Create(context.Background(), sandbox.Spec{Owner: "tenant-b", Name: "slot-b2", Mounts: []sandbox.Mount{{Source: data, Target: "/data"}}})
	if !errors.Is(err, sandbox.ErrForeign) {
		t.Fatalf("tenant b got a's data writable: %v", err)
	}
}

// liveSlotsBackend: a block inside this container's id range.
func liveSlotsBackend(t *testing.T) *Backend {
	t.Helper()
	m, err := sandboxtest.IDMap(sandboxtest.SelfUIDMap, 8000)
	if err != nil {
		t.Fatal(err)
	}
	blk := uidslots.Block{Owner: "wisp-sandbox", Base: m[0].HostID, Size: 2000, Slots: 4}
	a, err := uidslots.New(blk, filepath.Join(t.TempDir(), "slots"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(Config{TempDir: sandboxtest.TraversableTempDir(t), UIDSlots: a})
	if err != nil {
		t.Fatal(err)
	}
	// Not Preflight: it refuses blocks below 65536, and this container's
	// ids end there. The reservation check has its own unit tests.
	if _, err := lookPath(b.cfg.Runtime); err != nil {
		t.Skip(err)
	}
	return b
}

func liveCreate(t *testing.T, b *Backend, s sandbox.Spec) sandbox.Sandbox {
	t.Helper()
	s.RootFS.ReadOnly = true
	sb, err := b.Create(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Remove(context.Background()) })
	return sb
}

// liveSh runs script; err is non-nil when it exits non-zero.
func liveSh(sb sandbox.Sandbox, script string) (string, error) {
	var out bytes.Buffer
	p, err := sb.Exec(context.Background(), sandbox.ProcessSpec{Args: []string{"/bin/sh", "-c", script}, Env: []string{"PATH=/usr/bin:/bin"},
		Stdout: &out, Stderr: &out})
	if err != nil {
		return "", err
	}
	st, err := p.Wait(context.Background())
	if err == nil && st.Code != 0 {
		err = fmt.Errorf("exit %d", st.Code)
	}
	return out.String(), err
}
