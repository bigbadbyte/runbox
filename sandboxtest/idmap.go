package sandboxtest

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

// SelfUIDMap is the uid map of the test process's own user namespace.
const SelfUIDMap = "/proc/self/uid_map"

// IDMap picks a sandbox id range of size ids that exists in the user
// namespace described by uidMapPath (normally SelfUIDMap). A fixed host range
// such as 100000+ exists only on a real host; inside a container (sysbox,
// rootless docker) runc fails with "chown exec.fifo: invalid argument". The
// range starts in the upper half of the widest mapped range, clear of the ids
// the container's own users take.
func IDMap(uidMapPath string, size uint32) ([]sandbox.IDMapping, error) {
	lo, n, err := widestRange(uidMapPath)
	if err != nil {
		return nil, err
	}
	if size == 0 || n < 2*uint64(size) {
		return nil, fmt.Errorf("%s: widest id range %d is too small for %d ids", uidMapPath, n, size)
	}
	start := lo + n/2
	if start+uint64(size) > lo+n {
		start = lo + n - uint64(size)
	}
	return []sandbox.IDMapping{{HostID: uint32(start), Size: size}}, nil
}

// widestRange returns the first id and length of the widest range in a
// uid_map file (columns: inside, outside, count; the inside ids are the
// ones usable from this namespace).
func widestRange(uidMapPath string) (lo, n uint64, err error) {
	f, err := os.Open(uidMapPath)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) != 3 {
			continue
		}
		first, err1 := strconv.ParseUint(fields[0], 10, 32)
		count, err2 := strconv.ParseUint(fields[2], 10, 32)
		if err1 == nil && err2 == nil && count > n {
			lo, n = first, count
		}
	}
	return lo, n, sc.Err()
}

// TraversableTempDir returns a t.TempDir() that a sandbox's remapped root can
// enter. Go's per-test temp dirs are 0700, which a mapped root can't
// traverse (runc fails with "remount-private … permission denied").
func TraversableTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, d := range []string{filepath.Dir(dir), dir} {
		if err := os.Chmod(d, 0o711); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
