package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/configuration"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/metrics"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/scaler"
)

// rfc GHA-029: the in-process reload wiring end to end, without docker: the
// -config file changes, SIGHUP triggers a reload, the effective tree
// changes, the log level follows, and a restart-class key asks for a
// restart.

func TestStartReloadEndToEnd(t *testing.T) {
	key := writeTestKey(t)
	base := "url: https://github.com/x\nname: ci\napp: {clientID: Iv1, installationID: 1, privateKeyFile: " + key + "}\nmaxRunners: 2\n"
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	_ = os.WriteFile(cfg, []byte(base), 0o600)
	args := []string{"-config", cfg}
	res, err := docResolver(args)([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	var restarts atomic.Int32
	lvl := new(slog.LevelVar)
	d := &daemon{res: res, log: discard(), rec: metrics.New("t")}
	d.budget = scaler.NewBudget(5)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.wireReload(ctx, cfg, args, lvl, func() { restarts.Add(1) })
	sup := newSupervisor(ctx, d)
	d.onSupervisor(sup)

	write := func(b string) {
		_ = os.WriteFile(cfg, []byte(b), 0o600)
		_ = syscall.Kill(os.Getpid(), syscall.SIGHUP)
	}
	write(base + "logLevel: debug\n")
	waitUntil(t, func() bool { return lvl.Level() == slog.LevelDebug })
	if restarts.Load() != 0 {
		t.Fatal("a live key must not restart")
	}
	write(base + "logLevel: debug\nlogFormat: json\n")
	waitUntil(t, func() bool { return restarts.Load() == 1 })
}

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met")
}

func TestDocSourceForChild(t *testing.T) {
	t.Setenv(envDocFile, "/run/gha-scaleset/config/document.yaml")
	src, err := docSourceFor(config.ConfigSource{}, "/etc/x.yaml", discard())
	if err != nil || src.Name() != "file:/etc/x.yaml" {
		t.Fatalf("not a child: the owned source: %v %v", src, err)
	}
	t.Setenv("GHA_SCALESET_DROPPED", "1")
	if src, _ := docSourceFor(config.ConfigSource{}, "/etc/x.yaml", discard()); !strings.HasSuffix(src.Name(), "document.yaml") {
		t.Fatalf("child reads the parent's copy: %s", src.Name())
	}
}

func TestSourceArgs(t *testing.T) {
	t.Setenv("GHA_SCALESET_CONFIG_SRC_SECRET", "tok")
	fs, f := newFlagSet()
	cs, path, skip := sourceArgs(fs, f, []string{"-config", "/etc/c.yaml", "--config.src.type", "git",
		"--config.src.url", "https://github.com/o/cfg", "--aux.x.maxRunners", "1", "--volumes.shared.hostPath", "/s"})
	if skip || path != "/etc/c.yaml" || cs.Src.Type != "git" || cs.Src.Secret != "tok" || cs.Src.URL != "https://github.com/o/cfg" {
		t.Fatalf("%+v %s %v", cs, path, skip)
	}
	fs, f = newFlagSet()
	if _, _, skip := sourceArgs(fs, f, []string{"-version"}); !skip {
		t.Fatal("-version skips the fetch")
	}
}

func TestRestartKeys(t *testing.T) {
	a := &config.Resolved{LogFormat: "text"}
	resolve := func(y string) *config.Resolved {
		key := writeTestKey(t)
		r, err := docResolver(nil)([]byte("url: https://github.com/x\napp: {clientID: Iv1, installationID: 1, privateKeyFile: " + key + "}\n" + y))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	_ = a
	if k := restartKeys(resolve(""), resolve("minRunners: 1\nmaxRunners: 2\n")); len(k) != 0 {
		t.Fatalf("live keys: %v", k)
	}
	if k := restartKeys(resolve(""), resolve("logFormat: json\n")); len(k) != 1 || k[0] != "logFormat" {
		t.Fatalf("restart key: %v", k)
	}
}

// Removing (or adding) a profile is topology, never a restart, even though
// its restart-class keys appear in the diff (found live, 2026-11-17).
func TestRestartKeysIgnoreAddedRemovedProfiles(t *testing.T) {
	key := writeTestKey(t)
	base := "url: https://github.com/x\nname: a\napp: {clientID: Iv1, installationID: 1, privateKeyFile: " + key + "}\n"
	withB := base + "aux:\n  b:\n    url: https://github.com/x\n    name: b\n    maxRunners: 1\n"
	a, err := docResolver(nil)([]byte(withB))
	if err != nil {
		t.Fatal(err)
	}
	b, err := docResolver(nil)([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	if k := restartKeys(a, b); len(k) != 0 {
		t.Fatalf("removing aux b: %v", k)
	}
	if k := restartKeys(b, a); len(k) != 0 {
		t.Fatalf("adding aux b: %v", k)
	}
	if k := restartOnly([]string{"profiles.a.limits.cpus", "user"}, map[string]bool{"a": true}, map[string]bool{"a": true}); len(k) != 2 {
		t.Fatalf("existing profile's restart key still counts: %v", k)
	}
	if got := treeProfiles(configuration.NewStatic(a.Tree())); !got["b"] || !got["default"] {
		t.Fatalf("treeProfiles: %v", got)
	}
}

func TestLoadFuncAdapter(t *testing.T) {
	var n int
	l := loadFunc(func(context.Context) error { n++; return nil })
	if l.Load(context.Background()) != nil || n != 1 || l.Get("x") != "" || l.Has("x") || l.Keys("*") != nil {
		t.Fatal("adapter")
	}
	if _, err := l.Set("a", 1); err == nil {
		t.Fatal("read-only")
	}
	if _, err := l.Remove("a"); err == nil {
		t.Fatal("read-only")
	}
	if l.Sub("a") != nil || l.Snapshot() != nil {
		t.Fatal("no views")
	}
	l.OnChange(nil, nil)()
	if _, ok := l.Value("x"); ok {
		t.Fatal("no values")
	}
	_ = configuration.AnyKey
}

func TestScrubSourceSecret(t *testing.T) {
	t.Setenv("GHA_SCALESET_CONFIG_SRC_SECRET", "tok")
	scrubSourceSecret()
	if _, ok := os.LookupEnv("GHA_SCALESET_CONFIG_SRC_SECRET"); ok {
		t.Fatal("secret still in the environment the child inherits")
	}
}
