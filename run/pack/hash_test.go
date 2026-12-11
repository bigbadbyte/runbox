package pack

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"
)

func TestHashFiles(t *testing.T) {
	d := t.TempDir()
	write(t, d+"/go.sum", "a")
	write(t, d+"/sub/go.sum", "b")
	write(t, d+"/sub/x.txt", "c")
	write(t, d+"/vendor/go.sum", "d")
	one := func(ss ...string) string {
		all := sha256.New()
		for _, s := range ss {
			h := sha256.Sum256([]byte(s))
			all.Write(h[:])
		}
		return hex.EncodeToString(all.Sum(nil))
	}
	for name, c := range map[string]struct {
		pats []string
		want string
	}{
		"top":      {[]string{"go.sum"}, one("a")},
		"dot":      {[]string{"./go.sum"}, one("a")},
		"any":      {[]string{"**/go.sum"}, one("a", "b", "d")},
		"exclude":  {[]string{"**/go.sum", "!vendor/**"}, one("a", "b")},
		"star":     {[]string{"sub/*"}, one("b", "c")},
		"question": {[]string{"sub/x.tx?"}, one("c")},
		"deep":     {[]string{"sub/**"}, one("b", "c")},
		"none":     {[]string{"nope"}, ""},
	} {
		got, err := HashFiles(d, c.pats)
		if err != nil || got != c.want {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
	if got, err := HashFiles(d+"/missing", []string{"**"}); got != "" || err != nil {
		t.Fatal(got, err)
	}
	if os.Getuid() != 0 {
		write(t, d+"/locked", "x")
		_ = os.Chmod(d+"/locked", 0)
		if _, err := HashFiles(d, []string{"locked"}); err == nil {
			t.Fatal("unreadable")
		}
		_ = os.Mkdir(d+"/closed", 0)
		defer os.Chmod(d+"/closed", 0o755)
		if _, err := HashFiles(d, []string{"x"}); err == nil {
			t.Fatal("unwalkable")
		}
	}
}
