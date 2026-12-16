package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/instance"
)

func TestParseSvcMode(t *testing.T) {
	for _, c := range []struct {
		args []string
		want svcMode
		rest []string
	}{
		{nil, svcMode{owner: defaultCacheOwner}, nil},
		{[]string{"-check"}, svcMode{owner: defaultCacheOwner}, []string{"-check"}},
		{[]string{"other"}, svcMode{owner: defaultCacheOwner}, []string{"other"}},
		{[]string{"dns", "-logLevel", "debug"}, svcMode{name: "dns", owner: defaultCacheOwner}, []string{"-logLevel", "debug"}},
		{[]string{"gateway"}, svcMode{name: "registry-cache", owner: defaultCacheOwner}, nil},
		{[]string{"gateway-config", "-key", "k"}, svcMode{name: "registry-cache-config", key: "k", owner: defaultCacheOwner}, nil},
		{[]string{"-instance", "dev", "dns-config", "-key", "k", "-x"},
			svcMode{name: "dns-config", key: "k", owner: defaultCacheOwner}, []string{"-instance", "dev", "-x"}},
		{[]string{"--instance=dev", "-config", "c.yaml", "registry-cache-storage", "-owner", "u"},
			svcMode{name: "registry-cache-storage", owner: "u"}, []string{"--instance=dev", "-config", "c.yaml"}},
		{[]string{"-instance", "dev", "-check", "dns"}, svcMode{owner: defaultCacheOwner}, []string{"-instance", "dev", "-check", "dns"}},
		{[]string{"-instance"}, svcMode{owner: defaultCacheOwner}, []string{"-instance"}},
	} {
		m, rest := parseSvcMode(c.args)
		if m != c.want || (len(rest) > 0 || len(c.rest) > 0) && !reflect.DeepEqual(rest, c.rest) {
			t.Errorf("%v: %+v %v, want %+v %v", c.args, m, rest, c.want, c.rest)
		}
	}
}

func TestTakeValue(t *testing.T) {
	v, rest := takeValue([]string{"a", "-key", "k", "b", "-key"}, "-key", "d")
	if v != "k" || !reflect.DeepEqual(rest, []string{"a", "b", "-key"}) {
		t.Fatalf("%q %v", v, rest)
	}
	if v, _ := takeValue(nil, "-key", "d"); v != "d" {
		t.Fatalf("default: %q", v)
	}
}

func TestPrintValue(t *testing.T) {
	get := func(_ *config.Resolved, k string) (string, error) {
		if k == "bad" {
			return "", errors.New("unknown")
		}
		return "v:" + k, nil
	}
	var out strings.Builder
	if err := printValue(&out, "k", get, nil); err != nil || out.String() != "v:k\n" {
		t.Fatalf("%q %v", out.String(), err)
	}
	if err := printValue(&out, "", get, nil); err == nil {
		t.Fatal("missing -key accepted")
	}
	if err := printValue(&out, "bad", get, nil); err == nil {
		t.Fatal("unknown key accepted")
	}
}

// fakeHandlers replaces every handler with one recording its mode and the
// resolved config; err is returned.
func fakeHandlers(t *testing.T, err error) *[]string {
	t.Helper()
	old := svcHandlers
	t.Cleanup(func() { svcHandlers = old })
	var got []string
	svcHandlers = map[string]func(context.Context, *config.Resolved, svcMode, io.Writer, *slog.Logger) error{}
	for name := range old {
		svcHandlers[name] = func(_ context.Context, res *config.Resolved, m svcMode, _ io.Writer, _ *slog.Logger) error {
			got = append(got, m.name+" "+res.DNS.Control)
			return err
		}
	}
	return &got
}

// The services need no CI url or credentials and honour -instance.
func TestRunServiceWithoutCredentials(t *testing.T) {
	t.Cleanup(func() { _ = applyInstance(instance.Default) })
	got := fakeHandlers(t, nil)
	for _, args := range [][]string{{"dns"}, {"-instance", "rbxdev", "gateway"}, {"registry-cache-storage"}} {
		d := testDeps(newEngine())
		if err := run(context.Background(), args, io.Discard, d); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	want := []string{"dns /run/gha-dns/control.sock", "registry-cache /run/rbxdev-dns/control.sock",
		"registry-cache-storage /run/gha-dns/control.sock"}
	if !reflect.DeepEqual(*got, want) {
		t.Fatalf("%v", *got)
	}
}

func TestRunServiceErrors(t *testing.T) {
	fakeHandlers(t, errors.New("boom"))
	bg := context.Background()
	if err := run(bg, []string{"dns"}, io.Discard, testDeps(newEngine())); err == nil || !strings.Contains(err.Error(), "dns: boom") {
		t.Fatalf("handler: %v", err)
	}
	if err := run(bg, []string{"dns", "-config", "/nonexistent"}, io.Discard, testDeps(newEngine())); err == nil ||
		!strings.Contains(err.Error(), "config:") {
		t.Fatalf("config: %v", err)
	}
	var out strings.Builder
	d := testDeps(newEngine())
	d.stdout = &out
	if err := run(bg, []string{"dns", "-version"}, io.Discard, d); err != nil || out.Len() == 0 {
		t.Fatalf("version: %q %v", out.String(), err)
	}
}

// The real handlers: config values print, storage refuses non-root.
func TestServiceHandlers(t *testing.T) {
	bg := context.Background()
	var out strings.Builder
	d := testDeps(newEngine())
	d.stdout = &out
	if err := run(bg, []string{"dns-config", "-key", "dns.control"}, io.Discard, d); err != nil {
		t.Fatal(err)
	}
	if err := run(bg, []string{"registry-cache-config", "-key", "registryCache.control"}, io.Discard, d); err != nil {
		t.Fatal(err)
	}
	if out.String() != "/run/gha-dns/control.sock\n/run/gha-registry-cache/control.sock\n" {
		t.Fatalf("%q", out.String())
	}
	if err := run(bg, []string{"registry-cache-storage"}, io.Discard, testDeps(newEngine())); err == nil {
		t.Skip("running as root")
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	for _, mode := range []string{"dns", "registry-cache"} {
		if err := run(ctx, []string{mode}, io.Discard, testDeps(newEngine())); err == nil {
			t.Errorf("%s: disabled service started", mode)
		}
	}
}
