package docker

import (
	"archive/tar"
	"bytes"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

func tarOf(t *testing.T, name, body string) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write([]byte(body))
	_ = tw.Close()
	return b.Bytes()
}

// A file comes out of the archive endpoint, capped at MaxReadFile; a
// missing container is engine.ErrNotFound; an empty archive an error.
func TestReadFile(t *testing.T) {
	e, d := newFakeEngine(t)
	big := strings.Repeat("x", sandbox.MaxReadFile+10)
	serve := func(body []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/x-tar")
			w.Header().Set("X-Docker-Container-Path-Stat", "e30=") // base64 "{}"
			_, _ = w.Write(body)
		}
	}
	e.on("GET /containers/c1/archive", serve(tarOf(t, "gha-phases", "runner_start 1.5\n")))
	got, err := d.ReadFile(bg, "c1", "/run/gha-phases")
	if err != nil || string(got) != "runner_start 1.5\n" {
		t.Fatalf("%q %v", got, err)
	}
	if q, _ := e.called("GET /containers/c1/archive"); !strings.Contains(q, "path=%2Frun%2Fgha-phases") {
		t.Fatalf("query %q", q)
	}
	e.on("GET /containers/c2/archive", serve(tarOf(t, "big", big)))
	if got, err := d.ReadFile(bg, "c2", "/big"); err != nil || len(got) != sandbox.MaxReadFile {
		t.Fatalf("cap: %d %v", len(got), err)
	}
	e.on("GET /containers/c3/archive", serve(nil))
	if _, err := d.ReadFile(bg, "c3", "/x"); err == nil {
		t.Fatal("empty archive: want error")
	}
	if _, err := d.ReadFile(bg, "gone", "/x"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}
