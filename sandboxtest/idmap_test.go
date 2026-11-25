package sandboxtest

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIDMapPicksUpperHalfOfWidestRange(t *testing.T) {
	cases := map[string]struct {
		content string
		size    uint32
		want    uint32
		wantErr bool
	}{
		"host":      {content: "0 0 4294967295\n", size: 15000, want: 2147483647},
		"container": {content: "0 165536 65536\n", size: 15000, want: 32768},
		"rootless":  {content: "0 1002 1\n1 231072 65536\n", size: 15000, want: 32769},
		"tail fit":  {content: "0 165536 65536\n", size: 32768, want: 32768},
		"too small": {content: "0 1000 1000\n", size: 15000, wantErr: true},
		"zero size": {content: "0 165536 65536\n", size: 0, wantErr: true},
		"garbage":   {content: "x y\n0 1 z\n", size: 1, wantErr: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "uid_map")
			if err := os.WriteFile(p, []byte(c.content), 0o600); err != nil {
				t.Fatal(err)
			}
			m, err := IDMap(p, c.size)
			if c.wantErr {
				if err == nil {
					t.Fatalf("want error, got %+v", m)
				}
				return
			}
			if err != nil || len(m) != 1 || m[0].HostID != c.want || m[0].Size != c.size || m[0].ContainerID != 0 {
				t.Fatalf("got %+v %v, want HostID %d", m, err, c.want)
			}
		})
	}
	if _, err := IDMap(filepath.Join(t.TempDir(), "missing"), 1); err == nil {
		t.Fatal("missing file must be an error")
	}
}

func TestIDMapReadsSelf(t *testing.T) {
	if _, err := os.Stat(SelfUIDMap); err != nil {
		t.Skip("no /proc/self/uid_map")
	}
	if m, err := IDMap(SelfUIDMap, 1000); err != nil || len(m) != 1 {
		t.Fatalf("%+v %v", m, err)
	}
}

func TestTraversableTempDir(t *testing.T) {
	dir := TraversableTempDir(t)
	for _, d := range []string{filepath.Dir(dir), dir} {
		st, err := os.Stat(d)
		if err != nil || st.Mode().Perm() != 0o711 {
			t.Fatalf("%s: %v %v", d, st.Mode(), err)
		}
	}
}
