package docker

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

func imageWithLabels(id string, labels map[string]string) image.InspectResponse {
	return image.InspectResponse{ID: id, Config: &dockerspec.DockerOCIImageConfig{ImageConfig: ocispec.ImageConfig{Labels: labels}}}
}

func TestImageInfo(t *testing.T) {
	e, d := newFakeEngine(t)
	e.onJSON("GET /images/k:latest/json", imageWithLabels("sha256:k", map[string]string{"a": "b"}))
	e.onJSON("GET /images/bare/json", image.InspectResponse{ID: "sha256:b"})
	id, l, err := d.ImageInfo(bg, "k:latest")
	if err != nil || id != "sha256:k" || l["a"] != "b" {
		t.Fatalf("%q %v %v", id, l, err)
	}
	if id, l, err := d.ImageInfo(bg, "bare"); err != nil || id != "sha256:b" || l != nil {
		t.Fatalf("%q %v %v", id, l, err)
	}
	if _, _, err := d.ImageInfo(bg, "gone"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatal(err)
	}
}

// Commit pauses, sets the given labels and blanks the container's own
// labels; labels the base image has stay as they are.
func TestCommit(t *testing.T) {
	e, d := newFakeEngine(t)
	e.onJSON("GET /containers/c/json", container.InspectResponse{
		ContainerJSONBase: &container.ContainerJSONBase{ID: "c", Image: "sha256:base"},
		Config:            &container.Config{Labels: map[string]string{"own": "x", "img": "same", "img2": "changed"}},
	})
	e.onJSON("GET /images/sha256:base/json", imageWithLabels("sha256:base", map[string]string{"img": "same", "img2": "orig"}))
	e.onJSON("POST /commit", container.CommitResponse{ID: "sha256:new"})
	if err := d.Commit(bg, "c", "keep/o.k:latest", map[string]string{"base": "sha256:base"}); err != nil {
		t.Fatal(err)
	}
	q, _ := e.called("POST /commit")
	// pausing is the daemon's default; the client only sends pause=0
	if strings.Contains(q, "pause=0") || !strings.Contains(q, "repo=docker.io%2Fkeep%2Fo.k") || !strings.Contains(q, "tag=latest") {
		t.Fatalf("query %q", q)
	}
	var cfg container.Config
	if err := json.Unmarshal([]byte(e.body("POST /commit")), &cfg); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"own": "", "img2": "", "base": "sha256:base"}
	if len(cfg.Labels) != len(want) {
		t.Fatalf("labels %v", cfg.Labels)
	}
	for k, v := range want {
		if got, ok := cfg.Labels[k]; !ok || got != v {
			t.Fatalf("labels %v", cfg.Labels)
		}
	}
}

func TestCommitErrors(t *testing.T) {
	e, d := newFakeEngine(t)
	if err := d.Commit(bg, "gone", "r:latest", nil); !errors.Is(err, engine.ErrNotFound) {
		t.Fatal(err)
	}
	e.onJSON("GET /containers/c/json", container.InspectResponse{ContainerJSONBase: &container.ContainerJSONBase{ID: "c", Image: "sha256:b"}})
	if err := d.Commit(bg, "c", "r:latest", nil); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("base image missing: %v", err)
	}
	e.onJSON("GET /images/sha256:b/json", image.InspectResponse{ID: "sha256:b"})
	e.onStatus("POST /commit", http.StatusInternalServerError)
	if err := d.Commit(bg, "c", "r:latest", nil); err == nil || !strings.Contains(err.Error(), "commit c as r:latest") {
		t.Fatal(err)
	}
}

func TestRemoveImageAndVolume(t *testing.T) {
	e, d := newFakeEngine(t)
	e.onJSON("DELETE /images/k:latest", []image.DeleteResponse{{Deleted: "sha256:k"}})
	e.on("DELETE /volumes/v", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	if err := d.RemoveImage(bg, "k:latest"); err != nil {
		t.Fatal(err)
	}
	if q, _ := e.called("DELETE /images/k:latest"); !strings.Contains(q, "force=1") || strings.Contains(q, "noprune=1") {
		t.Fatalf("query %q", q)
	}
	if err := d.RemoveVolume(bg, "v"); err != nil {
		t.Fatal(err)
	}
	if q, _ := e.called("DELETE /volumes/v"); !strings.Contains(q, "force=1") {
		t.Fatalf("query %q", q)
	}
	if err := d.RemoveImage(bg, "gone"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatal(err)
	}
	if err := d.RemoveVolume(bg, "gone"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestRunMountsNamedVolumes(t *testing.T) {
	e, d := newFakeEngine(t)
	e.onJSON("POST /containers/create", container.CreateResponse{ID: "abc"})
	e.on("POST /containers/abc/start", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	if _, err := d.Run(bg, engine.Container{Name: "n", Image: "i", Volumes: []engine.NamedVolume{{Name: "v", Target: "/var/lib/docker"}}}); err != nil {
		t.Fatal(err)
	}
	var b createBody
	if err := json.Unmarshal([]byte(e.body("POST /containers/create")), &b); err != nil {
		t.Fatal(err)
	}
	m := b.HostConfig.Mounts
	if len(m) != 1 || m[0].Type != "volume" || m[0].Source != "v" || m[0].Target != "/var/lib/docker" {
		t.Fatalf("mounts %+v", m)
	}
}
