package runc

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
)

// liveMapSize is the number of ids the live tests map into the sandbox.
const liveMapSize = 15000

// liveIDMap picks a sandbox id map that exists in this process's own user
// namespace. A fixed host range (100000+) only exists on a real host; inside
// a container (sysbox, rootless docker) it fails with "chown exec.fifo:
// invalid argument". The map starts in the upper half of the widest range,
// clear of the ids the container's own users take.
func liveIDMap(uidMapPath string) ([]sandbox.IDMapping, error) {
	f, err := os.Open(uidMapPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var lo, size uint64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) != 3 {
			continue
		}
		first, err1 := strconv.ParseUint(fields[0], 10, 32)
		n, err2 := strconv.ParseUint(fields[2], 10, 32)
		if err1 == nil && err2 == nil && n > size {
			lo, size = first, n
		}
	}
	if size < 2*liveMapSize {
		return nil, fmt.Errorf("%s: widest id range %d is smaller than %d", uidMapPath, size, 2*liveMapSize)
	}
	start := lo + size/2
	if start+liveMapSize > lo+size {
		start = lo + size - liveMapSize
	}
	return []sandbox.IDMapping{{HostID: uint32(start), Size: liveMapSize}}, nil
}

// liveTempDir returns a test dir the sandbox's remapped root can traverse:
// Go's per-test temp dirs are 0700, which the mapped root can't enter
// (runc fails with "remount-private … permission denied").
func liveTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, d := range []string{filepath.Dir(dir), dir} {
		if err := os.Chmod(d, 0o711); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLiveIDMapPicksUpperHalfOfWidestRange(t *testing.T) {
	cases := map[string]struct {
		content string
		want    uint32
		wantErr bool
	}{
		"host":      {content: "0 0 4294967295\n", want: 2147483647},
		"container": {content: "0 165536 65536\n", want: 32768},
		"rootless":  {content: "0 1002 1\n1 231072 65536\n", want: 32769},
		"too small": {content: "0 1000 1000\n", wantErr: true},
		"garbage":   {content: "x y\n", wantErr: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "uid_map")
			if err := os.WriteFile(p, []byte(c.content), 0o600); err != nil {
				t.Fatal(err)
			}
			m, err := liveIDMap(p)
			if c.wantErr {
				if err == nil {
					t.Fatalf("want error, got %+v", m)
				}
				return
			}
			if err != nil || len(m) != 1 || m[0].HostID != c.want || m[0].Size != liveMapSize {
				t.Fatalf("got %+v %v, want HostID %d", m, err, c.want)
			}
		})
	}
	if _, err := liveIDMap(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing file must be an error")
	}
}

func TestLiveTempDirIsTraversable(t *testing.T) {
	dir := liveTempDir(t)
	for _, d := range []string{filepath.Dir(dir), dir} {
		st, err := os.Stat(d)
		if err != nil || st.Mode().Perm() != 0o711 {
			t.Fatalf("%s: %v %v", d, st.Mode(), err)
		}
	}
}
