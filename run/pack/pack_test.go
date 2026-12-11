package pack

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o640); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRoundTrip(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	write(t, src+"/a/x.txt", "x")
	write(t, src+"/a/deep/y.txt", "y")
	write(t, src+"/f", "file")
	if err := os.Symlink("x.txt", src+"/a/link"); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Pack(&buf, []string{src + "/a", src + "/missing", src + "/f"}); err != nil {
		t.Fatal(err)
	}
	if err := Unpack(bytes.NewReader(buf.Bytes()), []string{dst + "/b", dst + "/m", dst + "/new/g"}); err != nil {
		t.Fatal(err)
	}
	checkUnpacked(t, dst)
	// again over existing files and a link in the way
	write(t, dst+"/b/x.txt", "old")
	_ = os.Remove(dst + "/new/g")
	_ = os.Symlink("/etc/passwd", dst+"/new/g")
	if err := Unpack(bytes.NewReader(buf.Bytes()), []string{dst + "/b", dst + "/m", dst + "/new/g"}); err != nil {
		t.Fatal(err)
	}
	if read(t, dst+"/b/x.txt") != "x" || read(t, dst+"/new/g") != "file" {
		t.Fatal("overwrite")
	}
}

func TestPackErrors(t *testing.T) {
	var buf bytes.Buffer
	if err := Pack(&buf, []string{"rel"}); err == nil || !strings.Contains(err.Error(), "not absolute") {
		t.Fatal(err)
	}
	if err := Pack(&buf, []string{t.TempDir() + "/none"}); !errors.Is(err, ErrEmpty) {
		t.Fatal(err)
	}
	d := t.TempDir()
	write(t, d+"/f", "x")
	if err := Pack(&buf, []string{d + "/f/under"}); err == nil {
		t.Fatal("under a file")
	}
	if os.Getuid() != 0 {
		write(t, d+"/locked/x", "x")
		_ = os.Chmod(d+"/locked/x", 0)
		defer os.Chmod(d+"/locked/x", 0o644)
		if err := Pack(&buf, []string{d + "/locked"}); err == nil {
			t.Fatal("unreadable")
		}
	}
	if err := Pack(errWriter{}, []string{d + "/f"}); err == nil {
		t.Fatal("write")
	}
}

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, errors.New("boom") }

func TestPackSkipsSpecial(t *testing.T) {
	d := t.TempDir()
	write(t, d+"/x", "x")
	if err := mkfifo(d + "/pipe"); err != nil {
		t.Skip(err)
	}
	var buf bytes.Buffer
	if err := Pack(&buf, []string{d}); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir() + "/o"
	if err := Unpack(&buf, []string{out}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(out + "/pipe"); err == nil || read(t, out+"/x") != "x" {
		t.Fatal("pipe packed")
	}
}

func TestUnpackErrors(t *testing.T) {
	if err := Unpack(strings.NewReader("not gzip"), nil); err == nil {
		t.Fatal("gzip")
	}
	d := t.TempDir()
	write(t, d+"/f", "x")
	var buf bytes.Buffer
	if err := Pack(&buf, []string{d + "/f"}); err != nil {
		t.Fatal(err)
	}
	for name, paths := range map[string][]string{
		"no path":    {},
		"relative":   {"rel"},
		"under file": {d + "/f/x"},
	} {
		if err := Unpack(bytes.NewReader(buf.Bytes()), paths); err == nil {
			t.Fatal(name)
		}
	}
	trunc := buf.Bytes()[:len(buf.Bytes())/2]
	if err := Unpack(bytes.NewReader(trunc), []string{t.TempDir() + "/x"}); err == nil {
		t.Fatal("truncated")
	}
}

// TestUnpackConfined: entries can't leave their path, by name or link.
func TestUnpackConfined(t *testing.T) {
	outside := t.TempDir()
	for name, entries := range map[string][]tarEntry{
		"dotdot":     {{name: "0/../../escape", body: "x"}},
		"link out":   {{name: "0/l", link: outside}, {name: "0/l/escape", body: "x"}},
		"index":      {{name: "7/x", body: "x"}},
		"not number": {{name: "a/x", body: "x"}},
	} {
		dst := t.TempDir() + "/d"
		if err := Unpack(bytes.NewReader(tarOf(t, entries)), []string{dst}); err == nil {
			t.Fatal(name, "unpacked")
		}
		if _, err := os.Stat(outside + "/escape"); err == nil {
			t.Fatal(name, "escaped")
		}
	}
}

func checkUnpacked(t *testing.T, dst string) {
	t.Helper()
	if read(t, dst+"/b/x.txt") != "x" || read(t, dst+"/b/deep/y.txt") != "y" || read(t, dst+"/new/g") != "file" {
		t.Fatal("content")
	}
	if l, _ := os.Readlink(dst + "/b/link"); l != "x.txt" {
		t.Fatal("link", l)
	}
	if st, _ := os.Stat(dst + "/b/x.txt"); st.Mode().Perm() != 0o640 {
		t.Fatal(st.Mode())
	}
	if _, err := os.Stat(dst + "/m"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing path made")
	}
}
