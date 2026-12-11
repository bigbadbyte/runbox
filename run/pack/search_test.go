package pack

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

func searchTree(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	for _, f := range []string{"out/a.txt", "out/b.log", "out/sub/c.txt", "out/.hidden", "out/.git/x", "other/d.txt", "one.bin"} {
		write(t, d+"/"+f, f)
	}
	if err := os.Symlink(d+"/one.bin", d+"/out/link.txt"); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSearch(t *testing.T) {
	d := searchTree(t)
	for name, c := range map[string]struct {
		pats   []string
		hidden bool
		root   string
		files  string
	}{
		"dir":         {[]string{d + "/out"}, false, d + "/out", "a.txt,b.log,link.txt,sub/c.txt"},
		"hidden":      {[]string{d + "/out"}, true, d + "/out", ".git/x,.hidden,a.txt,b.log,link.txt,sub/c.txt"},
		"glob":        {[]string{d + "/out/**/*.txt"}, false, d + "/out", "a.txt,link.txt,sub/c.txt"},
		"exclude":     {[]string{d + "/out", "!" + d + "/out/sub"}, false, d + "/out", "a.txt,b.log,link.txt"},
		"single file": {[]string{d + "/one.bin"}, false, d, "one.bin"},
		"several":     {[]string{d + "/out/sub", d + "/other"}, false, d, "other/d.txt,out/sub/c.txt"},
		"nested":      {[]string{d + "/out", d + "/out/sub"}, false, d + "/out", "a.txt,b.log,link.txt,sub/c.txt"},
		"missing":     {[]string{d + "/none"}, false, d + "/none", ""},
		"none":        {nil, false, "/", ""},
	} {
		root, files, err := Search(c.pats, c.hidden)
		if err != nil || root != c.root || strings.Join(files, ",") != c.files {
			t.Errorf("%s: %q %q %v", name, root, files, err)
		}
	}
	if _, _, err := Search([]string{"rel"}, false); err == nil {
		t.Fatal("relative")
	}
}

func TestSearchUnreadable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	d := t.TempDir()
	write(t, d+"/closed/x", "x")
	_ = os.Chmod(d+"/closed", 0)
	defer os.Chmod(d+"/closed", 0o755)
	if _, _, err := Search([]string{d}, false); err == nil {
		t.Fatal("unreadable")
	}
}

func TestPackFiles(t *testing.T) {
	d := searchTree(t)
	root, files, _ := Search([]string{d + "/out"}, false)
	var buf bytes.Buffer
	if err := PackFiles(&buf, root, files); err != nil {
		t.Fatal(err)
	}
	dst := t.TempDir() + "/dl"
	if err := Unpack(&buf, []string{dst}); err != nil {
		t.Fatal(err)
	}
	if read(t, dst+"/sub/c.txt") != "out/sub/c.txt" || read(t, dst+"/link.txt") != "one.bin" {
		t.Fatal("content")
	}
	for name, c := range map[string]struct {
		root  string
		files []string
	}{
		"relative root": {"rel", []string{"x"}},
		"outside":       {d, []string{"../x"}},
		"absolute":      {d, []string{"/etc/passwd"}},
		"missing":       {d, []string{"none"}},
		"dir":           {d, []string{"out"}},
	} {
		if err := PackFiles(&buf, c.root, c.files); err == nil {
			t.Error(name)
		}
	}
	if err := PackFiles(&buf, d, nil); !errors.Is(err, ErrEmpty) {
		t.Fatal(err)
	}
	if err := PackFiles(errWriter{}, d, []string{"one.bin"}); err == nil {
		t.Fatal("write")
	}
}
