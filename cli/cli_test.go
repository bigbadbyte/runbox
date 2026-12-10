package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/spec"
)

type result struct {
	code           int
	stdout, stderr string
}

func run(t *testing.T, root Command, stdin string, args ...string) result {
	t.Helper()
	var out, errb bytes.Buffer
	code := root.Run(context.Background(), args, IO{Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errb})
	return result{code, out.String(), errb.String()}
}

const good = "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo\n"

// fakeFiles is a Root whose validate reads from a map.
func fakeFiles(files map[string]string) Command {
	return NewGroup("runbox", "test").Add(NewGroup("runbox spec", "spec").Add(validateCmd{
		readFile: func(name string) ([]byte, error) {
			s, ok := files[name]
			if !ok {
				return nil, os.ErrNotExist
			}
			return []byte(s), nil
		},
	}).Add(schemaCmd{}))
}

func TestValidate(t *testing.T) {
	root := fakeFiles(map[string]string{
		"good.yml": good,
		"warn.yml": "permissions: {}\n" + good,
		"bad.yml":  strings.Replace(good, "runs-on: x", "runs_on: x", 1),
	})
	for name, c := range map[string]struct {
		args       []string
		stdin      string
		code       int
		out, errIn string
	}{
		"good":      {[]string{"good.yml"}, "", ExitOK, "", ""},
		"warning":   {[]string{"warn.yml"}, "", ExitOK, "warn.yml:1:1: warning: workflow.permissions is ignored", ""},
		"werror":    {[]string{"-werror", "warn.yml"}, "", ExitFail, "warning", ""},
		"error":     {[]string{"good.yml", "bad.yml"}, "", ExitFail, "bad.yml:4:5: error: jobs.a: unknown key \"runs_on\"", ""},
		"stdin":     {[]string{"-"}, good, ExitOK, "", ""},
		"stdin bad": {[]string{"-"}, "on: [", ExitFail, "-:1:1: error: yaml:", ""},
		"missing":   {[]string{"nope.yml"}, "", ExitFail, "", "file does not exist"},
		"no files":  {nil, "", ExitUsage, "", "usage: runbox spec validate"},
		"bad flag":  {[]string{"-x"}, "", ExitUsage, "", "flag provided but not defined"},
		"flag help": {[]string{"-h"}, "", ExitOK, "", "-werror"},
	} {
		t.Run(name, func(t *testing.T) {
			r := run(t, root, c.stdin, append([]string{"spec", "validate"}, c.args...)...)
			if r.code != c.code || !strings.Contains(r.stdout, c.out) || !strings.Contains(r.stderr, c.errIn) {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestValidateJSON(t *testing.T) {
	root := fakeFiles(map[string]string{"bad.yml": strings.Replace(good, "runs-on: x", "runs_on: x", 1), "good.yml": good})
	r := run(t, root, "", "spec", "validate", "-json", "bad.yml")
	var ds []jsonDiag
	if err := json.Unmarshal([]byte(r.stdout), &ds); err != nil || r.code != ExitFail || len(ds) == 0 {
		t.Fatalf("%v %+v", err, r)
	}
	if d := ds[1]; d.File != "bad.yml" || d.Line != 4 || d.Col != 5 || d.Severity != "error" || !strings.Contains(d.Message, "runs_on") {
		t.Fatalf("%+v", ds)
	}
	if r := run(t, root, "", "spec", "validate", "-json", "good.yml"); r.code != ExitOK || strings.TrimSpace(r.stdout) != "[]" {
		t.Fatalf("%+v", r)
	}
}

func TestSchemaCommand(t *testing.T) {
	r := run(t, Root(), "", "spec", "schema")
	if r.code != ExitOK || r.stdout != string(spec.Schema()) {
		t.Fatalf("%+v", r)
	}
	if r := run(t, Root(), "", "spec", "schema", "extra"); r.code != ExitUsage {
		t.Fatalf("%+v", r)
	}
	if r := run(t, Root(), "", "spec", "schema", "-bogus"); r.code != ExitUsage {
		t.Fatalf("%+v", r)
	}
}

func TestGroups(t *testing.T) {
	root := Root()
	if r := run(t, root, ""); r.code != ExitUsage || !strings.Contains(r.stdout, "spec") {
		t.Fatalf("%+v", r)
	}
	if r := run(t, root, "", "help"); r.code != ExitOK || !strings.Contains(r.stdout, "usage: runbox <command>") {
		t.Fatalf("%+v", r)
	}
	if r := run(t, root, "", "spec", "--help"); r.code != ExitOK || !strings.Contains(r.stdout, "validate") {
		t.Fatalf("%+v", r)
	}
	if r := run(t, root, "", "nope"); r.code != ExitUsage || !strings.Contains(r.stderr, "unknown command \"nope\"") {
		t.Fatalf("%+v", r)
	}
	if root.Name() != "runbox" || root.Summary() == "" {
		t.Fatal(root.Name())
	}
	defer func() {
		if recover() == nil {
			t.Fatal("duplicate must panic")
		}
	}()
	root.Add(NewGroup("spec", ""))
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestWriteErrors(t *testing.T) {
	var errb bytes.Buffer
	io := IO{Stdout: failWriter{}, Stderr: &errb}
	root := fakeFiles(map[string]string{"warn.yml": "permissions: {}\n" + good})
	for _, args := range [][]string{{"spec", "schema"}, {"spec", "validate", "warn.yml"}, {"spec", "validate", "-json", "warn.yml"}} {
		errb.Reset()
		if code := root.Run(context.Background(), args, io); code != ExitFail || !strings.Contains(errb.String(), "disk full") {
			t.Fatalf("%v: %d %s", args, code, errb.String())
		}
	}
}
