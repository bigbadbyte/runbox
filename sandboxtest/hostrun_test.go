package sandboxtest_test

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

func TestEngineImageExporter(t *testing.T) {
	ctx := context.Background()
	e := &sandboxtest.Engine{}
	e.PutImage("img", sandboxtest.Image{ID: "sha256:x", Entrypoint: []string{"/init"}, Cmd: []string{"go"}, Env: []string{"A=1"},
		Labels: map[string]string{"l": "v"}, Tar: []byte("TAR")})
	ic, err := e.ImageConfig(ctx, "img")
	if err != nil || ic.ID != "sha256:x" || !slices.Equal(ic.Entrypoint, []string{"/init"}) || !slices.Equal(ic.Cmd, []string{"go"}) ||
		!slices.Equal(ic.Env, []string{"A=1"}) || ic.Labels["l"] != "v" {
		t.Fatalf("%+v %v", ic, err)
	}
	var buf bytes.Buffer
	if err := e.ExportImage(ctx, "img", &buf); err != nil || buf.String() != "TAR" || e.Exports() != 1 {
		t.Fatalf("%q %v %d", buf.String(), err, e.Exports())
	}
	if _, err := e.ImageConfig(ctx, "gone"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatal(err)
	}
	if err := e.ExportImage(ctx, "gone", &buf); !errors.Is(err, engine.ErrNotFound) {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	e.Errs = map[string]error{"imageconfig": boom, "export": boom}
	if _, err := e.ImageConfig(ctx, "img"); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if err := e.ExportImage(ctx, "img", &buf); !errors.Is(err, boom) {
		t.Fatal(err)
	}
}

func TestEngineNetworker(t *testing.T) {
	ctx := context.Background()
	e := &sandboxtest.Engine{}
	gw := netip.MustParseAddr("10.9.0.1")
	e.SetNetwork("runners", gw, 24)
	for _, n := range []string{"a", "b"} {
		if _, err := e.Run(ctx, engine.Container{Name: n, Network: "runners"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.Run(ctx, engine.Container{Name: "c", Network: "other"}); err != nil {
		t.Fatal(err)
	}
	if ip, err := e.ContainerIP(ctx, "b", "runners"); err != nil || ip.String() != "10.9.0.3" {
		t.Fatalf("%v %v", ip, err)
	}
	if _, err := e.ContainerIP(ctx, "c", "other"); err == nil {
		t.Fatal("address on an undefined network")
	}
	if _, err := e.ContainerIP(ctx, "gone", "runners"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatal(err)
	}
	if g, n, err := e.NetworkConfig(ctx, "runners"); err != nil || g != gw || n != 24 {
		t.Fatalf("%v %d %v", g, n, err)
	}
	if _, _, err := e.NetworkConfig(ctx, "other"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	e.Errs = map[string]error{"ip": boom, "netconfig": boom}
	if _, err := e.ContainerIP(ctx, "a", "runners"); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if _, _, err := e.NetworkConfig(ctx, "runners"); !errors.Is(err, boom) {
		t.Fatal(err)
	}
}
