package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/diskimg"
)

func managedProfile(id, uri, size string) config.Profile {
	p := supProfile(id, 1)
	v := cloneVolume(uri)
	v.Source.Clone.Backend = "btrfs"
	v.Source.Clone.Image = config.CloneImage{Size: size}
	p.Config.Volumes = config.VolumesConfig{config.VolDocker: v}
	return p
}

func TestCloneImages(t *testing.T) {
	res := &config.Resolved{Profiles: []config.Profile{
		managedProfile("a", "/srv/gha/docker", "100GiB"),
		managedProfile("b", "/srv/gha/docker", "100GiB"), // shared uri: once
		supProfile("plain", 1),
	}}
	ims, err := cloneImages(res)
	if err != nil || len(ims) != 1 {
		t.Fatalf("%v %v", ims, err)
	}
	want := diskimg.Image{File: "/srv/gha/docker.img", Mount: "/srv/gha/docker", SizeMB: 100 << 10, NoExec: true, FS: "btrfs"}
	if ims[0] != want {
		t.Fatalf("%+v", ims[0])
	}
}

// setupCloneImages: mounts the image, reports direct I/O, refuses to hide
// existing data under a new mount, and fails when the mount isn't visible.
func TestSetupCloneImages(t *testing.T) {
	uri := filepath.Join(t.TempDir(), "docker")
	if err := os.MkdirAll(uri, 0o755); err != nil {
		t.Fatal(err)
	}
	res := &config.Resolved{Profiles: []config.Profile{managedProfile("a", uri, "10GiB")}}
	prevE, prevD, prevMI := ensureImage, directIO, mountinfoPath
	t.Cleanup(func() { ensureImage, directIO, mountinfoPath = prevE, prevD, prevMI })
	mi := filepath.Join(t.TempDir(), "mountinfo")
	mountinfoPath = mi
	_ = os.WriteFile(mi, nil, 0o644)
	var got []diskimg.Image
	ensureImage = func(im diskimg.Image) (string, error) {
		got = append(got, im)
		return "created", os.WriteFile(mi, []byte("40 1 0:50 / "+im.Mount+" rw - btrfs /dev/loop3 rw\n"), 0o644)
	}
	directIO = func(string) (bool, error) { return true, nil }
	if err := setupCloneImages(res, discard()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].FS != "btrfs" || got[0].Mount != uri {
		t.Fatalf("%+v", got)
	}
	// not mounted afterwards (private mount namespace)
	_ = os.WriteFile(mi, nil, 0o644)
	ensureImage = func(diskimg.Image) (string, error) { return "kept", nil }
	if err := setupCloneImages(res, discard()); err == nil || !strings.Contains(err.Error(), "not mounted") {
		t.Fatalf("invisible mount: %v", err)
	}
	ensureImage = func(diskimg.Image) (string, error) { return "", errors.New("mkfs.btrfs: not found") }
	if err := setupCloneImages(res, discard()); err == nil || !strings.Contains(err.Error(), "mkfs.btrfs") {
		t.Fatalf("ensure error: %v", err)
	}
	// existing data in an unmounted uri is never hidden
	_ = os.WriteFile(filepath.Join(uri, "keep"), []byte("x"), 0o644)
	ensureImage = func(diskimg.Image) (string, error) { t.Fatal("must not mount over data"); return "", nil }
	if err := setupCloneImages(res, discard()); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("data under uri: %v", err)
	}
}

// A backend without a managed image fails loudly (config validation
// normally refuses it first).
func TestCloneImagesUnsupportedBackend(t *testing.T) {
	p := managedProfile("a", "/srv/c", "10GiB")
	p.Config.Volumes[config.VolDocker].Source.Clone.Backend = "zfs"
	if _, err := cloneImages(&config.Resolved{Profiles: []config.Profile{p}}); err == nil {
		t.Fatal("zfs has no managed image")
	}
}
