package actions

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var bg = context.Background()

func TestParseRef(t *testing.T) {
	for uses, want := range map[string]Ref{
		"actions/checkout@v4":          {Owner: "actions", Repo: "checkout", Version: "v4"},
		"github/codeql-action/init@v3": {Owner: "github", Repo: "codeql-action", Path: "init", Version: "v3"},
		"o/r/a/b/@main":                {Owner: "o", Repo: "r", Path: "a/b", Version: "main"},
	} {
		r, err := ParseRef(uses)
		if err != nil || r != want {
			t.Errorf("%s: %+v %v", uses, r, err)
		}
	}
	if r, _ := ParseRef("o/r/p@v1"); r.String() != "o/r/p@v1" || r.Repository() != "o/r" {
		t.Fatal(r)
	}
	if r, _ := ParseRef("o/r@v1"); r.String() != "o/r@v1" {
		t.Fatal(r)
	}
	for _, bad := range []string{"checkout@v4", "o/r", "./x", "o/r/../x@v1", "o/r/a//b@v1", "docker://x"} {
		if _, err := ParseRef(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

const nodeAction = "runs: {using: node20, main: index.js}\n"

func TestDirAndLoad(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "o", "r@v1", "sub", "action.yaml"), nodeAction+"bogus: 1\n")
	write(t, filepath.Join(root, "o", "bad@v1", "action.yml"), "runs: {using: java}\n")
	d := Dir{Root: root}
	f, err := d.Fetch(bg, Ref{Owner: "o", Repo: "r", Path: "sub", Version: "v1"})
	if err != nil || f.Dir != filepath.Join(root, "o", "r@v1", "sub") {
		t.Fatal(f, err)
	}
	a, ds, err := Load(os.ReadFile, f.Dir)
	if err != nil || a.Runs.Main != "index.js" || len(ds) != 1 {
		t.Fatal(a, ds, err)
	}
	if _, err := d.Fetch(bg, Ref{Owner: "o", Repo: "r", Version: "v2"}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, _, err := Load(os.ReadFile, filepath.Join(root, "o", "r@v1")); err == nil || !strings.Contains(err.Error(), "no action.yml or action.yaml") {
		t.Fatal(err)
	}
	if _, ds, err := Load(os.ReadFile, filepath.Join(root, "o", "bad@v1")); err == nil || !ds.HasErrors() {
		t.Fatal(ds, err)
	}
}

type counting struct {
	Source
	n int
}

func (c *counting) Fetch(ctx context.Context, r Ref) (Fetched, error) {
	c.n++
	return c.Source.Fetch(ctx, r)
}

func TestMemo(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "o", "r@v1", "action.yml"), nodeAction)
	c := &counting{Source: Dir{Root: root}}
	m := &Memo{Source: c}
	r := Ref{Owner: "o", Repo: "r", Version: "v1"}
	for range 2 {
		if _, err := m.Fetch(bg, r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Fetch(bg, Ref{Owner: "o", Repo: "x", Version: "v1"}); err == nil || c.n != 2 {
		t.Fatal(err, c.n)
	}
}

// forge is a local "forge": <dir>/o/r is a git repository with tag v1
// (annotated), branch main and an action under sub/.
func forge(t *testing.T) (base, v1 string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	base = t.TempDir()
	repo := filepath.Join(base, "o", "r")
	write(t, filepath.Join(repo, "sub", "action.yml"), nodeAction)
	write(t, filepath.Join(repo, "index.js"), "1")
	g := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	g("init", "-q")
	g("add", ".")
	g("commit", "-q", "-m", "one")
	v1 = g("rev-parse", "HEAD")
	g("tag", "-a", "-m", "v1", "v1")
	return "file://" + base, v1
}

func TestGit(t *testing.T) {
	base, v1 := forge(t)
	g := Git{Base: base, Cache: t.TempDir(), Token: "s3cret"}
	for _, version := range []string{"v1", "main", v1} {
		f, err := g.Fetch(bg, Ref{Owner: "o", Repo: "r", Path: "sub", Version: version})
		if err != nil || f.Commit != v1 || f.Dir != filepath.Join(g.Cache, "o", "r", v1, "sub") {
			t.Fatal(version, f, err)
		}
	}
	if _, _, err := Load(os.ReadFile, filepath.Join(g.Cache, "o", "r", v1, "sub")); err != nil {
		t.Fatal(err)
	}
	checkCache(t, filepath.Join(g.Cache, "o", "r", v1))
	if _, err := g.Fetch(bg, Ref{Owner: "o", Repo: "r", Version: "v9"}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := g.Fetch(bg, Ref{Owner: "o", Repo: "none", Version: "v1"}); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	bad := "0123456789012345678901234567890123456789"
	if _, err := g.Fetch(bg, Ref{Owner: "o", Repo: "r", Version: bad}); err == nil || !strings.Contains(err.Error(), "git fetch") {
		t.Fatal(err)
	}
}

// checkCache: no .git; readable by the box's other users.
func checkCache(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		t.Fatal("the cache keeps .git")
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatal(fi.Mode(), err)
	}
}

func TestGitEnv(t *testing.T) {
	g := Git{Token: "tok", Env: []string{"A=b"}}
	env := strings.Join(g.env(), "\n")
	if !strings.Contains(env, "A=b") || !strings.Contains(env, "GIT_TERMINAL_PROMPT=0") || !strings.Contains(env, "http.extraHeader") ||
		strings.Contains(env, "tok\n") {
		t.Fatal(env)
	}
	if g.mask("x tok y") != "x *** y" || (Git{}).mask("tok") != "tok" || (Git{}).base() != "https://github.com" {
		t.Fatal("mask/base")
	}
	if len((Git{}).env()) < 2 {
		t.Fatal("os env")
	}
	// The cache can't be made.
	file := filepath.Join(t.TempDir(), "f")
	write(t, file, "")
	if err := (Git{Cache: file}).clone(bg, "x", "y", filepath.Join(file, "o", "r", "c")); err == nil {
		t.Fatal("clone into a file")
	}
}

func TestFromEnv(t *testing.T) {
	src, rest := FromEnv(map[string]string{EnvToken: "t", EnvURL: "u", EnvCache: "/c", "A": "b"})
	if g := src.(Git); g.Token != "t" || g.Base != "u" || g.Cache != "/c" || rest["A"] != "b" || len(rest) != 3 {
		t.Fatal(src, rest)
	}
	for env, want := range map[string]string{
		"XDG_CACHE_HOME": "/x/runbox/actions", "HOME": "/x/.cache/runbox/actions", "": filepath.Join(os.TempDir(), "runbox-actions"),
	} {
		if got := cacheDir(map[string]string{env: "/x"}); env != "" && got != want || env == "" && cacheDir(nil) != want {
			t.Errorf("%s: %s", env, got)
		}
	}
}
