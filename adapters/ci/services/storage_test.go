package services

import (
	"errors"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/diskimg"
)

// fakeRoot makes PrepareCacheStorage's root-only steps fakes: euid 0, the
// image "mounted" when mount is true (mountinfo lists the dir), direct I/O
// as dio. It returns the images ensureImage was asked for.
func fakeRoot(t *testing.T, mount bool, ensureErr error, dio bool) *[]diskimg.Image {
	t.Helper()
	oldEuid, oldEnsure, oldDIO, oldInfo := geteuid, ensureImage, directIO, mountinfoPath
	t.Cleanup(func() { geteuid, ensureImage, directIO, mountinfoPath = oldEuid, oldEnsure, oldDIO, oldInfo })
	info := filepath.Join(t.TempDir(), "mountinfo")
	_ = os.WriteFile(info, nil, 0o600)
	mountinfoPath = info
	var got []diskimg.Image
	geteuid = func() int { return 0 }
	ensureImage = func(im diskimg.Image) (string, error) {
		got = append(got, im)
		if ensureErr != nil {
			return "", ensureErr
		}
		if mount {
			line := "36 35 98:0 / " + filepath.Clean(im.Mount) + " rw - ext4 /dev/loop0 rw\n"
			_ = os.WriteFile(info, []byte(line), 0o600)
			_ = os.MkdirAll(filepath.Join(im.Mount, "lost+found"), 0o700)
		}
		return "created", nil
	}
	directIO = func(string) (bool, error) {
		if dio {
			return true, nil
		}
		return false, errors.New("EINVAL")
	}
	return &got
}

func me(t *testing.T) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	return u.Username
}

// hardCache: cacheRes with cap: hard and an image next to the dir, and a
// legacy plain cache in the dir.
func hardCache(t *testing.T) *config.Resolved {
	t.Helper()
	res := cacheRes(t)
	res.RegistryCache.Storage.Cap, res.RegistryCache.Storage.Image = "hard", ""
	_ = os.MkdirAll(res.RegistryCache.Dir, 0o750)
	_ = os.WriteFile(filepath.Join(res.RegistryCache.Dir, "blob"), []byte("x"), 0o640)
	return res
}

func TestPrepareCacheStoragePlainDir(t *testing.T) {
	fakeRoot(t, true, nil, true)
	res := cacheRes(t)
	if err := PrepareCacheStorage(res, discard(), me(t)); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(res.RegistryCache.Dir); err != nil || !st.IsDir() {
		t.Fatalf("dir: %v", err)
	}
	if err := PrepareCacheStorage(res, discard(), "no-such-user-rbx"); err == nil {
		t.Fatal("unknown owner must fail")
	}
}

func TestPrepareCacheStorageImage(t *testing.T) {
	for _, dio := range []bool{true, false} {
		got := fakeRoot(t, true, nil, dio)
		res := hardCache(t)
		buf := &syncBuf{}
		if err := PrepareCacheStorage(res, slog.New(slog.NewTextHandler(buf, nil)), me(t)); err != nil {
			t.Fatal(err)
		}
		g := res.RegistryCache
		if len(*got) != 1 || (*got)[0].File != g.Dir+".img" || (*got)[0].SizeMB != 1024 || !(*got)[0].NoExec {
			t.Fatalf("ensure: %+v", *got)
		}
		if b, _ := os.ReadFile(filepath.Join(g.Dir, "blob")); string(b) != "x" {
			t.Fatal("legacy cache not copied into the image")
		}
		if _, err := os.Stat(filepath.Join(g.Dir, "lost+found")); !os.IsNotExist(err) {
			t.Fatal("lost+found must go")
		}
		if strings.Contains(buf.String(), "without direct I/O") == dio {
			t.Fatalf("direct I/O %v, log:\n%s", dio, buf)
		}
	}
}

func TestPrepareCacheStorageImageFailures(t *testing.T) {
	cases := map[string]struct {
		mount     bool
		ensureErr error
		want      string
	}{
		"ensure fails": {true, errors.New("mkfs: boom"), "boom"},
		"not mounted":  {false, nil, "is not mounted"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fakeRoot(t, c.mount, c.ensureErr, true)
			res := hardCache(t)
			err := PrepareCacheStorage(res, discard(), me(t))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%v, want %q", err, c.want)
			}
			if b, _ := os.ReadFile(filepath.Join(res.RegistryCache.Dir, "blob")); string(b) != "x" {
				t.Fatal("legacy cache must be put back")
			}
		})
	}
	fakeRoot(t, true, nil, true)
	res := hardCache(t)
	res.RegistryCache.Storage.Limit = ""
	if err := PrepareCacheStorage(res, discard(), me(t)); err == nil || !strings.Contains(err.Error(), "explicit") {
		t.Fatalf("hard cap without limit: %v", err)
	}
}
