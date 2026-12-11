package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/control/client"
)

const (
	secretValue = "hunter2-e2e-secret"
	echoValues  = `on: workflow_dispatch
jobs:
  show:
    runs-on: x
    steps:
      - run: echo "token=$TOKEN region=${{ vars.REGION }}"
        env: {TOKEN: "${{ secrets.TOKEN }}"}
`
)

// valuesServer starts `runbox server start` with -vars, -secrets and the
// local runner, and calls fn with the API URL and an all-scopes token.
func valuesServer(t *testing.T, dir string, fn func(url, tok string)) string {
	t.Helper()
	var out bytes.Buffer
	if code := Root().Run(context.Background(), []string{"server", "token", "ops", "runs:read", "runs:write", "vars:read", "vars:write",
		"secrets:write"}, IO{Stdout: &out, Stderr: io.Discard}); code != ExitOK {
		t.Fatal(code)
	}
	tok, line, _ := strings.Cut(strings.TrimSpace(out.String()), "\n")
	_ = os.WriteFile(filepath.Join(dir, "tokens"), []byte(line+"\n"), 0o600)
	out.Reset()
	if code := Root().Run(context.Background(), []string{"server", "key"}, IO{Stdout: &out, Stderr: io.Discard}); code != ExitOK {
		t.Fatal(code)
	}
	_ = os.WriteFile(filepath.Join(dir, "key"), out.Bytes(), 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errb := &syncBuf{onServe: func(addr string) { defer cancel(); fn("http://"+addr, tok) }}
	code := Root().Run(ctx, []string{"server", "start", "-listen", "127.0.0.1:0", "-tokens", filepath.Join(dir, "tokens"), "-runner", "local",
		"-workdir", t.TempDir(), "-vars", filepath.Join(dir, "vars.json"), "-secrets", filepath.Join(dir, "secrets"),
		"-secrets-key", filepath.Join(dir, "key")}, IO{Stdout: io.Discard, Stderr: errb})
	if code != ExitOK {
		t.Fatal(code, errb.String())
	}
	return errb.String()
}

// RFC 005 acceptance: a secret is never in API replies, logs (masked) or
// stored plaintext; a variable reaches the vars context.
func TestValuesEndToEnd(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "wf.yml"), []byte(echoValues), 0o600)
	var logs, list string
	valuesServer(t, dir, func(url, tok string) {
		env := map[string]string{EnvServer: url, EnvToken: tok}
		r := remote{getenv: func(k string) string { return env[k] }, readFile: os.ReadFile}
		run := func(stdin string, args ...string) string {
			var o, e bytes.Buffer
			root := NewGroup("runbox", "t").Add(submitCmd{r}).Add(logsCmd{r}).
				Add(NewGroup("runbox vars", "").Add(valueSetCmd{r, client.Vars}).Add(valueListCmd{r, client.Vars})).
				Add(NewGroup("runbox secrets", "").Add(valueSetCmd{r, client.Secrets}).Add(valueListCmd{r, client.Secrets}))
			if code := root.Run(context.Background(), args, IO{Stdin: strings.NewReader(stdin), Stdout: &o, Stderr: &e}); code != ExitOK {
				t.Error(args, code, e.String())
			}
			return o.String() + e.String()
		}
		run(secretValue+"\n", "secrets", "set", "TOKEN")
		run("", "vars", "set", "REGION", "eu-west")
		run("", "vars", "set", "-scope", "workflow:wf", "REGION", "eu-north")
		list = run("", "secrets", "list") + run("", "vars", "list", "-scope", "workflow:wf")
		logs = run("", "submit", "-f", filepath.Join(dir, "wf.yml"))
	})
	if !strings.Contains(logs, "token=*** region=eu-north") || strings.Contains(logs, secretValue) {
		t.Fatal("log:", logs)
	}
	if list != "TOKEN\nREGION=eu-north\n" {
		t.Fatalf("list: %q", list)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "secrets")); len(b) == 0 || bytes.Contains(b, []byte(secretValue)) {
		t.Fatal("secrets file:", string(b))
	}
}

func TestValuesCmdErrors(t *testing.T) {
	f := newAPI(t, false)
	r := f.remote()
	f.fs["val"] = "from-file\n"
	root := NewGroup("runbox", "t").
		Add(NewGroup("runbox vars", "").Add(valueSetCmd{r, client.Vars}).Add(valueListCmd{r, client.Vars}).Add(valueRmCmd{r, client.Vars})).
		Add(NewGroup("runbox secrets", "").Add(valueSetCmd{r, client.Secrets}).Add(valueListCmd{r, client.Secrets}).
			Add(valueRmCmd{r, client.Secrets}))
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"secrets", "set", "A", "inline"}, ExitUsage, "< value"},
		{[]string{"vars", "set", "-file", "val", "A", "x"}, ExitUsage, "usage"},
		{[]string{"vars", "set"}, ExitUsage, "usage"},
		{[]string{"vars", "set", "-bogus"}, ExitUsage, ""},
		{[]string{"vars", "set", "-file", "nope", "A"}, ExitFail, "no file nope"},
		{[]string{"vars", "set", "-file", "val", "A"}, ExitFail, "scope"},
		{[]string{"secrets", "list"}, ExitFail, "scope"},
		{[]string{"vars", "list"}, ExitFail, "scope"},
		{[]string{"vars", "list", "x"}, ExitUsage, "usage"},
		{[]string{"vars", "list", "-bogus"}, ExitUsage, ""},
		{[]string{"vars", "rm"}, ExitUsage, "usage"},
		{[]string{"vars", "rm", "-bogus"}, ExitUsage, ""},
		{[]string{"secrets", "rm", "A"}, ExitFail, "scope"},
		{[]string{"secrets", "set", "-h"}, ExitOK, "-scope"},
	} {
		var errb bytes.Buffer
		if code := root.Run(context.Background(), c.args, IO{Stdout: io.Discard, Stderr: &errb}); code != c.code ||
			!strings.Contains(errb.String(), c.want) {
			t.Errorf("%v: %d %s", c.args, code, errb.String())
		}
	}
	f.env[EnvServer] = "http://127.0.0.1:1"
	f.env[EnvToken] = ""
	for _, args := range [][]string{{"vars", "set", "A", "b"}, {"vars", "list"}, {"secrets", "list"}, {"vars", "rm", "A"}} {
		if code := root.Run(context.Background(), args, IO{Stdout: io.Discard, Stderr: io.Discard}); code != ExitFail {
			t.Error(args, code)
		}
	}
}

func TestServerValueFlags(t *testing.T) {
	_, tokens := tokensFile(t)
	dir := t.TempDir()
	_ = os.WriteFile(dir+"/badkey", []byte("abc\n"), 0o600)
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"key alone":    {[]string{"-secrets-key", dir + "/badkey"}, "go together"},
		"secrets only": {[]string{"-secrets", dir + "/s"}, "go together"},
		"missing key":  {[]string{"-secrets", dir + "/s", "-secrets-key", dir + "/nokey"}, "nokey"},
		"bad key":      {[]string{"-secrets", dir + "/s", "-secrets-key", dir + "/badkey"}, "-secrets-key: kv: a key is 64 hex digits"},
	} {
		var errb bytes.Buffer
		args := append([]string{"server", "start", "-tokens", tokens, "-listen", "127.0.0.1:0"}, c.args...)
		if code := Root().Run(context.Background(), args, IO{Stdout: io.Discard, Stderr: &errb}); code != ExitFail ||
			!strings.Contains(errb.String(), c.want) {
			t.Errorf("%s: %d %s", name, code, errb.String())
		}
	}
	for _, args := range [][]string{{"x"}, {"-bogus"}} {
		if code := Root().Run(context.Background(), append([]string{"server", "key"}, args...), IO{Stdout: io.Discard,
			Stderr: io.Discard}); code != ExitUsage {
			t.Error(args, code)
		}
	}
}
