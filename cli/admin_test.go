package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// adminServer starts `runbox server start` with a tokens file holding an
// admin token, and calls fn with a Root reaching it as that admin.
func adminServer(t *testing.T, fn func(root Command, tokens string)) {
	t.Helper()
	dir := t.TempDir()
	var out bytes.Buffer
	if code := Root().Run(context.Background(), []string{"server", "token", "root", "admin", "workers:run", "runs:write"},
		IO{Stdout: &out, Stderr: io.Discard}); code != ExitOK {
		t.Fatal(code)
	}
	tok, line, _ := strings.Cut(strings.TrimSpace(out.String()), "\n")
	tokens := filepath.Join(dir, "tokens")
	_ = os.WriteFile(tokens, []byte(line+"\n"), 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errb := &syncBuf{onServe: func(addr string) {
		defer cancel()
		env := map[string]string{EnvServer: "http://" + addr, EnvToken: tok}
		fn(NewGroup("runbox", "t").Add(adminGroup(remote{getenv: func(k string) string { return env[k] }, readFile: os.ReadFile})), tokens)
	}}
	if code := Root().Run(ctx, []string{"server", "start", "-listen", "127.0.0.1:0", "-tokens", tokens, "-workers", "0"},
		IO{Stdout: io.Discard, Stderr: errb}); code != ExitOK {
		t.Fatal(code, errb.String())
	}
}

// An admin issues a token (kept in the tokens file), lists and revokes it,
// and lists pools and workers.
func TestAdminCmd(t *testing.T) {
	adminServer(t, func(root Command, tokens string) {
		r := run(t, root, "", "admin", "issue-token", "ci", "runs:read")
		if r.code != ExitOK || !strings.HasPrefix(r.stdout, "rbx_") {
			t.Fatal(r)
		}
		if b, _ := os.ReadFile(tokens); !strings.Contains(string(b), "\nci ") {
			t.Fatalf("not kept in the tokens file: %q", b)
		}
		if r := run(t, root, "", "admin", "tokens"); r.code != ExitOK || !strings.Contains(r.stdout, "ci    runs:read") {
			t.Fatal(r)
		}
		if r := run(t, root, "", "admin", "tokens", "-json"); !strings.Contains(r.stdout, `"name": "root"`) {
			t.Fatal(r)
		}
		if r := run(t, root, "", "admin", "issue-token", "-json", "ci2", "admin"); !strings.Contains(r.stdout, `"token": "rbx_`) {
			t.Fatal(r)
		}
		for _, args := range [][]string{{"revoke-token", "ci"}, {"revoke-token", "ci2"}, {"revoke-runner", "p", "x"}} {
			if r := run(t, root, "", append([]string{"admin"}, args...)...); r.code != ExitOK {
				t.Fatal(args, r)
			}
		}
		if b, _ := os.ReadFile(tokens); strings.Contains(string(b), "ci") {
			t.Fatalf("still in the tokens file: %q", b)
		}
		checkAdminLists(t, root)
		checkAdminFails(t, root)
	})
}

func checkAdminLists(t *testing.T, root Command) {
	t.Helper()
	for args, want := range map[string]string{
		"pools":         "POOL",
		"pools -json":   "[]",
		"workers":       "WORKER",
		"workers -json": "[]",
	} {
		if r := run(t, root, "", append([]string{"admin"}, strings.Fields(args)...)...); r.code != ExitOK || !strings.Contains(r.stdout, want) {
			t.Error(args, r)
		}
	}
}

func checkAdminFails(t *testing.T, root Command) {
	t.Helper()
	for _, args := range []string{"issue-token root runs:read", "issue-token x nope"} {
		if r := run(t, root, "", append([]string{"admin"}, strings.Fields(args)...)...); r.code != ExitFail {
			t.Error(args, r)
		}
	}
	for _, args := range []string{"tokens x", "issue-token x", "revoke-token", "pools -x", "workers -h"} {
		want := ExitUsage
		if strings.HasSuffix(args, "-h") {
			want = ExitOK
		}
		if r := run(t, root, "", append([]string{"admin"}, strings.Fields(args)...)...); r.code != want {
			t.Error(args, r)
		}
	}
}

// Without a server, or a token file, every admin command fails.
func TestAdminCmdUnreachable(t *testing.T) {
	env := map[string]string{EnvServer: "http://127.0.0.1:1", EnvToken: "x"}
	root := NewGroup("runbox", "t").Add(adminGroup(remote{getenv: func(k string) string { return env[k] }, readFile: os.ReadFile}))
	for _, args := range []string{"pools", "workers", "tokens", "issue-token a runs:read", "revoke-token a", "revoke-runner p x",
		"pools -token-file /nonexistent"} {
		if r := run(t, root, "", append([]string{"admin"}, strings.Fields(args)...)...); r.code != ExitFail {
			t.Error(args, r)
		}
	}
	if r := run(t, Root(), "", "admin", "-h"); r.code != ExitOK || !strings.Contains(r.stdout+r.stderr, "issue-token") {
		t.Fatal(r)
	}
}
