package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/configuration"
)

// stubRemote is a source type "stub" serving documents by url:path (the
// real git client is tested in configuration/git).
type stubRemote struct {
	mu   sync.Mutex
	docs map[string]string
	down bool
}

var stubMu sync.Mutex

func (s *stubRemote) register(t *testing.T) {
	t.Helper()
	stubMu.Lock()
	defer stubMu.Unlock()
	configuration.RegisterSource("stub", func(m map[string]any) (configuration.Source, error) {
		u, _ := m["url"].(string)
		p, _ := m["path"].(string)
		return &stubSrc{r: s, key: u + ":" + p}, nil
	})
}

type stubSrc struct {
	r   *stubRemote
	key string
}

func (s *stubSrc) Name() string { return "stub:" + s.key }
func (s *stubSrc) Fetch(context.Context) ([]byte, string, error) {
	s.r.mu.Lock()
	defer s.r.mu.Unlock()
	if s.r.down {
		return nil, "", os.ErrDeadlineExceeded
	}
	d, ok := s.r.docs[s.key]
	if !ok {
		return nil, "", os.ErrNotExist
	}
	return []byte(d), "v1", nil
}

func (s *stubRemote) setDown(v bool) {
	s.mu.Lock()
	s.down = v
	s.mu.Unlock()
}

func stubCS(url string) config.ConfigSource {
	return config.ConfigSource{Src: config.SrcConfig{Type: "stub", URL: url, Path: "gha.yaml"}}
}

func TestFetchAtStart(t *testing.T) {
	r := &stubRemote{docs: map[string]string{"https://github.com/o/cfg:gha.yaml": "maxRunners: 7\n"}}
	r.register(t)
	path := filepath.Join(t.TempDir(), "etc", "config.yaml")
	cs := stubCS("https://github.com/o/cfg")
	if err := fetchAtStart(context.Background(), cs, path, discard()); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if st, err := os.Stat(path); err != nil || string(b) != "maxRunners: 7\n" || st.Mode().Perm() != 0o600 {
		t.Fatalf("mirror: %q %v", b, err)
	}
	r.setDown(true)
	if err := fetchAtStart(context.Background(), cs, path, discard()); err != nil {
		t.Fatalf("fallback: %v", err)
	}
	none := filepath.Join(t.TempDir(), "none.yaml")
	if err := fetchAtStart(context.Background(), cs, none, discard()); err == nil || !strings.Contains(err.Error(), "no earlier copy") {
		t.Fatalf("no copy: %v", err)
	}
	if err := fetchAtStart(context.Background(), config.ConfigSource{}, path, discard()); err != nil {
		t.Fatal(err)
	}
	if err := fetchAtStart(context.Background(), stubCS("https://github.com/o/cfg"), "", discard()); err == nil {
		t.Fatal("no -config accepted")
	}
}

func TestOwnedDocSourceChecks(t *testing.T) {
	(&stubRemote{}).register(t)
	u := "https://github.com/o/cfg"
	file := filepath.Join(t.TempDir(), "file")
	writeFile(t, file, "")
	cases := map[string]config.ConfigSource{
		"no -config":         stubCS(u),
		"outside origins":    {Src: config.SrcConfig{Type: "stub", URL: u, Path: "a", Origins: []string{`https://gitlab\.com/.*`}}},
		"missing secretFile": {Src: config.SrcConfig{Type: "stub", URL: u, Path: "a", SecretFile: "/nonexistent/tok"}},
		"invalid":            {Src: config.SrcConfig{Type: "stub", URL: u}},
		"mirror dir":         stubCS(u),
	}
	for name, cs := range cases {
		path := filepath.Join(t.TempDir(), "c.yaml")
		switch name {
		case "no -config":
			path = ""
		case "mirror dir":
			path = filepath.Join(file, "c.yaml")
		}
		if _, _, err := ownedDocSource(cs, path, discard()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if s, ms, err := ownedDocSource(config.ConfigSource{}, "/x.yaml", discard()); err != nil || ms != nil || !strings.Contains(s.Name(), "/x.yaml") {
		t.Fatal("no source: the -config file", err)
	}
	if _, ms, err := ownedDocSource(stubCS(u), filepath.Join(t.TempDir(), "c.yaml"), discard()); err != nil || ms == nil || ms.Key != srcKey {
		t.Fatal("managed", err)
	}
	tok := filepath.Join(t.TempDir(), "tok")
	writeFile(t, tok, "s3cr3t\n")
	if sec, err := srcSecret(config.SrcConfig{SecretFile: tok}); err != nil || sec != "s3cr3t\n" {
		t.Fatal(sec, err)
	}
	if sec, _ := srcSecret(config.SrcConfig{Secret: "env"}); sec != "env" {
		t.Fatal(sec)
	}
	if sec, _ := srcSecret(config.SrcConfig{}); sec != nil {
		t.Fatal("public repo: no secret")
	}
	if timeoutOr(config.ConfigSource{}) <= 0 || timeoutOr(config.ConfigSource{Timeout: config.Duration{Duration: 7}}) != 7 {
		t.Fatal("timeoutOr")
	}
}

// bootstrapFetch: config.src from env fetches into -config before it is
// read; the dropped child never fetches.
func TestBootstrapFetch(t *testing.T) {
	r := &stubRemote{docs: map[string]string{"https://github.com/o/cfg:gha.yaml": reloadBase}}
	r.register(t)
	path := filepath.Join(t.TempDir(), "config.yaml")
	d := d0()
	d.env = fakeEnv("GHA_SCALESET_CONFIG_SRC_TYPE=stub", "GHA_SCALESET_CONFIG_SRC_URL=https://github.com/o/cfg", "GHA_SCALESET_CONFIG_SRC_PATH=gha.yaml")
	if err := bootstrapFetch(context.Background(), []string{"-config", path}, d); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != reloadBase {
		t.Fatalf("fetched %q", b)
	}
	none := filepath.Join(t.TempDir(), "none.yaml")
	r.setDown(true)
	if err := bootstrapFetch(context.Background(), []string{"-config", none}, d); err == nil {
		t.Fatal("down without a copy")
	}
	if err := bootstrapFetch(context.Background(), []string{"-version"}, d); err != nil {
		t.Fatal(err)
	}
	if err := bootstrapFetch(context.Background(), []string{"-config", none}, d0()); err != nil {
		t.Fatal(err)
	}
}

// The parent watcher: a live change is written for the child and SIGHUPs
// it; a restart-class change SIGTERMs it and asks for a restart.
func TestParentWatch(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	writeFile(t, cfg, reloadBase)
	resolve := docResolver(nil, fakeEnv())
	first, err := resolve([]byte(reloadBase))
	if err != nil {
		t.Fatal(err)
	}
	var chowned int
	ws := watchSpec{cfgPath: cfg, docFile: filepath.Join(dir, "run", "document.yaml"), gid: os.Getgid(), resolve: resolve,
		chown: func(*os.File, int, int) error { chowned++; return nil }}
	w, err := newParentWatch(ws, first, discard())
	if err != nil || chowned != 1 {
		t.Fatal(err, chowned)
	}
	w.changed() // no child yet: written only
	var sigs []os.Signal
	w.signal = func(s os.Signal) error { sigs = append(sigs, s); return nil }
	writeFile(t, cfg, reloadBase+"minRunners: 1\n")
	_ = w.doc.Load(context.Background())
	doc, _ := os.ReadFile(w.docFile)
	if len(sigs) != 1 || sigs[0] != syscall.SIGHUP || !strings.Contains(string(doc), "minRunners: 1") || w.restarting() {
		t.Fatalf("live change: sigs=%v doc=%q", sigs, doc)
	}
	writeFile(t, cfg, reloadBase+"minRunners: 1\nlogFormat: json\n")
	_ = w.doc.Load(context.Background())
	if len(sigs) != 2 || sigs[1] != syscall.SIGTERM || !w.restarting() {
		t.Fatalf("restart change: sigs=%v", sigs)
	}
	if st, _ := os.Stat(w.docFile); st.Mode().Perm() != 0o640 {
		t.Fatalf("doc mode %v", st.Mode().Perm())
	}
	writeFile(t, cfg, reloadBase+"minRunners: 9\n")
	_ = w.doc.Load(context.Background())
	if len(sigs) != 2 {
		t.Fatal("invalid change signalled")
	}
	if (*parentWatch)(nil).restarting() {
		t.Fatal("nil watcher restarting")
	}
}

// writeDoc never follows a link planted at its temporary file: it is
// replaced, the target untouched.
func TestParentWatchWriteDoc(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	writeFile(t, cfg, reloadBase)
	first, _ := docResolver(nil, fakeEnv())([]byte(reloadBase))
	victim := filepath.Join(dir, "victim")
	writeFile(t, victim, "keep")
	docFile := filepath.Join(dir, "state", "document.yaml")
	if err := os.MkdirAll(filepath.Dir(docFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, docFile+".tmp"); err != nil {
		t.Fatal(err)
	}
	w, err := newParentWatch(watchSpec{cfgPath: cfg, docFile: docFile, resolve: docResolver(nil, fakeEnv())}, first, discard())
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatalf("followed the link: %q", b)
	}
	if b, _ := os.ReadFile(w.docFile); !strings.Contains(string(b), "maxRunners") {
		t.Fatalf("doc %q", b)
	}
	// a state dir that can't be written: refused
	w.docFile = filepath.Join(victim, "x", "document.yaml")
	if err := w.writeDoc(); err == nil {
		t.Fatal("write under a file")
	}
	w.changed() // logged, not fatal
	if _, err := newParentWatch(watchSpec{src: stubCS("https://github.com/o/cfg"), resolve: w.resolve}, first, discard()); err == nil {
		t.Fatal("bad source accepted")
	}
	if _, err := newParentWatch(watchSpec{cfgPath: cfg, docFile: w.docFile, resolve: w.resolve}, first, discard()); err == nil {
		t.Fatal("unwritable doc accepted")
	}
}

func TestDocFileFor(t *testing.T) {
	if docFileFor("/s") != "/s/config-document.yaml" || !strings.HasPrefix(docFileFor(""), "/run/") {
		t.Fatal(docFileFor(""))
	}
}
