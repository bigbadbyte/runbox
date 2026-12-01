package hostrun

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeSys records mounts and units; MountOverlay creates target/etc (as
// the image's would be visible there).
type fakeSys struct {
	mu       sync.Mutex
	mounts   map[string]string // target -> lower
	units    map[string]Unit
	stopped  []string
	checkErr error
	mountErr error
	unmntErr error
	startErr error
	stopErr  error
}

func newFakeSys() *fakeSys { return &fakeSys{mounts: map[string]string{}, units: map[string]Unit{}} }

func (f *fakeSys) MountOverlay(lower, _, _, target string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mountErr != nil {
		return f.mountErr
	}
	f.mounts[target] = lower
	return os.MkdirAll(filepath.Join(target, "etc"), 0o755)
}

func (f *fakeSys) Unmount(target string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unmntErr != nil && !strings.HasSuffix(target, "idlower") {
		return f.unmntErr
	}
	delete(f.mounts, target)
	return nil
}

func (f *fakeSys) StartUnit(u Unit) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return f.startErr
	}
	f.units[u.Name] = u
	return nil
}

func (f *fakeSys) StopUnit(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopErr != nil {
		return f.stopErr
	}
	delete(f.units, name)
	f.stopped = append(f.stopped, name)
	return nil
}

func (f *fakeSys) UnitActive(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.units[name]
	return ok
}

func (f *fakeSys) Check() error { return f.checkErr }

func (f *fakeSys) unit(name string) (Unit, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.units[name]
	return u, ok
}

// end makes every unit inactive (the sandboxes' init exited).
func (f *fakeSys) end() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.units = map[string]Unit{}
}

// entry is one tar entry for imageTar.
type entry struct {
	name, body, link string
	typ              byte
	mode             int64
}

func imageTar(t *testing.T, es ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range es {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: e.mode, Linkname: e.link, Size: int64(len(e.body))}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// baseTar is a minimal image root.
func baseTar(t *testing.T) []byte {
	return imageTar(t,
		entry{name: "etc/", typ: tar.TypeDir, mode: 0o755},
		entry{name: "etc/os-release", typ: tar.TypeReg, body: "ID=test\n"},
		entry{name: "bin/", typ: tar.TypeDir, mode: 0o755},
		entry{name: "bin/sudo", typ: tar.TypeReg, body: "x", mode: 0o4755},
		entry{name: "bin/sh", typ: tar.TypeSymlink, link: "busybox"},
		entry{name: "bin/ln", typ: tar.TypeLink, link: "bin/sudo"},
		entry{name: "dev/null", typ: tar.TypeChar},
	)
}

const imgID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

var errBoom = errors.New("boom")
