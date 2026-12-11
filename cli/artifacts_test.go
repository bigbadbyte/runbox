package cli

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	rstore "github.com/bigbadbyte/runbox/run/store"
)

// artAPI is a server holding run "r1" with artifact "out.txt".
func artAPI(t *testing.T) Command {
	t.Helper()
	st := store.NewMemory()
	_ = st.CreateRun(context.Background(), store.Run{ID: "r1", State: store.Succeeded})
	arts := rstore.ArtifactDir{Dir: t.TempDir()}
	_ = arts.Put(context.Background(), "r1", "out.txt", strings.NewReader("hello"))
	srv := &api.Server{Store: st, Queue: sched.New(wallClock{}, time.Minute), Artifacts: arts,
		Auth: api.Tokens{api.HashToken("tok"): {Name: "me", Scopes: []api.Scope{api.ScopeRead}}}}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	f := &apiFixture{env: map[string]string{EnvServer: hs.URL, EnvToken: "tok"}}
	return NewGroup("runbox", "test").Add(artifactGroup(f.remote()))
}

func TestArtifactsCmd(t *testing.T) {
	root := artAPI(t)
	if r := run(t, root, "", "artifacts", "list", "r1"); r.code != ExitOK || r.stdout != "out.txt\n" {
		t.Fatal(r)
	}
	if r := run(t, root, "", "artifacts", "list", "-json", "r1"); r.code != ExitOK || !strings.Contains(r.stdout, `"out.txt"`) {
		t.Fatal(r)
	}
	if r := run(t, root, "", "artifacts", "get", "r1", "out.txt"); r.code != ExitOK || r.stdout != "hello" {
		t.Fatal(r)
	}
	out := filepath.Join(t.TempDir(), "o")
	if r := run(t, root, "", "artifacts", "get", "-o", out, "r1", "out.txt"); r.code != ExitOK {
		t.Fatal(r)
	}
	if b, _ := os.ReadFile(out); string(b) != "hello" {
		t.Fatal(string(b))
	}
	checkArtifactsCmdFails(t, root, out)
}

func checkArtifactsCmdFails(t *testing.T, root Command, out string) {
	t.Helper()
	for _, args := range [][]string{
		{"get", "-o", out, "r1", "out.txt"}, // exists
		{"get", "r1", "nope"},
		{"list", "zz"},
	} {
		if r := run(t, root, "", append([]string{"artifacts"}, args...)...); r.code != ExitFail {
			t.Error(args, r)
		}
	}
	for _, args := range [][]string{{"list"}, {"get", "r1"}, {"list", "-x"}, {"get", "-x"}} {
		if r := run(t, root, "", append([]string{"artifacts"}, args...)...); r.code != ExitUsage {
			t.Error(args, r)
		}
	}
	bad := NewGroup("runbox", "test").Add(artifactGroup(remote{getenv: func(string) string { return "" },
		readFile: func(string) ([]byte, error) { return nil, os.ErrNotExist }}))
	for _, args := range [][]string{{"list", "-token-file", "x", "r1"}, {"get", "-token-file", "x", "r1", "a"}} {
		if r := run(t, bad, "", append([]string{"artifacts"}, args...)...); r.code != ExitFail {
			t.Error(args, r)
		}
	}
}
