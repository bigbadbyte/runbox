package jobvol

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/testutil"
)

// recordChown replaces chown for the test (no root needed).
func recordChown(t *testing.T) *[]string {
	t.Helper()
	var got []string
	orig := chown
	chown = func(p string, _, _ int) error { got = append(got, p); return nil }
	t.Cleanup(func() { chown = orig })
	return &got
}

func TestKeyDir(t *testing.T) {
	if d, err := KeyDir("/b", "Owner", "Repo"); err != nil || d != "/b/owner/repo" {
		t.Fatalf("%q %v", d, err)
	}
	for _, bad := range [][]string{nil, {".."}, {"."}, {".slots"}, {"a/b"}, {""}, {strings.Repeat("x", 101)}} {
		if _, err := KeyDir("/b", bad...); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestKey(t *testing.T) {
	if k, err := Key(KindRepo, "o", "r", ""); err != nil || !slices.Equal(k, []string{"o", "r"}) {
		t.Fatalf("repo: %q %v", k, err)
	}
	k, err := Key(KindWorkflow, "o", "r", "x/lib/.github/workflows/ci.yaml@refs/heads/main")
	if err != nil || !slices.Equal(k, []string{"o", "r", "ci"}) {
		t.Fatalf("workflow: %q %v", k, err)
	}
	for _, ref := range []string{"o/r/ci.yml", "o/r/.github/workflows/", "o/r/.github/workflows/a/b.yml", "o/r/.github/workflows/.yml"} {
		if _, err := Key(KindWorkflow, "o", "r", ref); err == nil {
			t.Fatalf("%q accepted", ref)
		}
	}
	if _, err := Key("other", "o", "r", ""); err == nil {
		t.Fatal("unknown kind accepted")
	}
}

func newSet(t *testing.T) (Set, *testutil.FakeMounter, string) {
	t.Helper()
	base := t.TempDir()
	m := &testutil.FakeMounter{}
	return Set{M: m, Vols: []Volume{
		{Kind: KindRepo, Base: filepath.Join(base, "repo"), Mount: "/mnt/repo"},
		{Kind: KindWorkflow, Base: filepath.Join(base, "wf"), Mount: "/mnt/workflow", ReadOnly: true, NoExec: true},
	}}, m, base
}

// A slot per kind, shared slot roots, attach of the key dir (owned by
// the runner), release and listing.
func TestSetLifecycle(t *testing.T) {
	owned := recordChown(t)
	s, m, base := newSet(t)
	if !slices.Equal(s.Kinds(), []string{KindRepo, KindWorkflow}) {
		t.Fatal(s.Kinds())
	}
	if err := s.Prepare("gha-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Prepare("gha-2"); err != nil {
		t.Fatal(err)
	}
	if names, err := s.Slots(); err != nil || !slices.Equal(names, []string{"gha-1", "gha-2"}) {
		t.Fatalf("%q %v", names, err)
	}
	dir, err := s.Attach("gha-1", KindWorkflow, []string{"O", "r", "ci"}, 77)
	if err != nil || dir != filepath.Join(base, "wf/o/r/ci") {
		t.Fatalf("%q %v", dir, err)
	}
	want := "attach " + dir + " " + filepath.Join(base, "wf/.slots/gha-1") + " 77 ro=true noexec=true"
	if c := m.Calls(); c[0] != "shared "+filepath.Join(base, "repo/.slots") || c[len(c)-1] != want {
		t.Fatalf("calls %q", c)
	}
	if !slices.Contains(*owned, filepath.Join(base, "wf/o")) || slices.Contains(*owned, filepath.Join(base, "wf")) {
		t.Fatalf("chown %q", *owned)
	}
	if err := s.Release("gha-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Release("gha-1"); err != nil {
		t.Fatal("release twice:", err)
	}
	if names, _ := s.Slots(); !slices.Equal(names, []string{"gha-2"}) {
		t.Fatalf("after release: %q", names)
	}
}

func TestSetErrors(t *testing.T) {
	recordChown(t)
	s, m, base := newSet(t)
	if _, err := s.Attach("gha-1", "shared", []string{"o", "r"}, 1); err == nil {
		t.Fatal("unconfigured kind")
	}
	if _, err := s.Attach("gha-1", KindRepo, []string{"o", "r", "x"}, 1); err == nil {
		t.Fatal("repo key with 3 parts")
	}
	if _, err := s.Attach("gha-1", KindRepo, []string{"..", "r"}, 1); err == nil {
		t.Fatal("escaping key")
	}
	m.Fail = map[string]error{"attach": errors.New("boom"), "shared": errors.New("no")}
	if _, err := s.Attach("gha-1", KindRepo, []string{"o", "r"}, 1); err == nil {
		t.Fatal("attach failure")
	}
	if err := s.Prepare("gha-1"); err == nil {
		t.Fatal("shared failure")
	}
	m.Fail = map[string]error{"detach": errors.New("busy")}
	if err := s.Release("gha-1"); err == nil {
		t.Fatal("detach failure")
	}
	blocker := filepath.Join(base, "repo")
	_ = os.RemoveAll(blocker)
	_ = os.WriteFile(blocker, nil, 0o600)
	m.Fail = nil
	if err := s.Prepare("gha-1"); err == nil {
		t.Fatal("base is a file")
	}
	if _, err := s.Slots(); err == nil {
		t.Fatal("slots under a file")
	}
	if _, err := s.Attach("gha-1", KindRepo, []string{"o", "r"}, 1); err == nil {
		t.Fatal("key dir under a file")
	}
}

func TestPrepareSlotErrors(t *testing.T) {
	recordChown(t)
	s, _, base := newSet(t)
	slots := filepath.Join(base, "repo/.slots")
	if err := os.MkdirAll(slots, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(slots, "gha-x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Prepare("gha-x/y"); err == nil {
		t.Fatal("slot under a file")
	}
	if err := os.Mkdir(filepath.Join(slots, "full"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(slots, "full", "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Release("full"); err == nil {
		t.Fatal("non-empty slot removed")
	}
	if names, _ := s.Slots(); !slices.Equal(names, []string{"full"}) {
		t.Fatalf("files are no slots: %q", names)
	}
}

func TestRunnerSpec(t *testing.T) {
	if ms, env := RunnerSpec(nil, "r"); ms != nil || env != nil {
		t.Fatal("no volumes, no mounts")
	}
	ms, env := RunnerSpec([]Volume{{Kind: KindRepo, Base: "/b", Mount: "/mnt/repo"}, {Kind: KindWorkflow, Base: "/w", Mount: "/mnt/workflow"}}, "r")
	if len(ms) != 2 || ms[0].Source != "/b/.slots/r" || !ms[0].Receive || ms[1].Target != "/mnt/workflow" {
		t.Fatalf("%+v", ms)
	}
	want := []string{"RUNNER_REPO_DIR=/mnt/repo", "RUNNER_WORKFLOW_DIR=/mnt/workflow", EnvMounts + "=/mnt/repo:/mnt/workflow"}
	if !slices.Equal(env, want) {
		t.Fatalf("%q", env)
	}
}

func TestFromConfig(t *testing.T) {
	c := config.Default()
	if FromConfig(c) != nil {
		t.Fatal("none configured")
	}
	c.Volumes = config.VolumesConfig{config.VolWorkflow: {HostPath: "/w", MountPath: "/mnt/workflow", Mode: "r"}}
	got := FromConfig(c)
	if len(got) != 1 || got[0] != (Volume{Kind: KindWorkflow, Base: "/w", Mount: "/mnt/workflow", ReadOnly: true, NoExec: true}) {
		t.Fatalf("%+v", got)
	}
}
