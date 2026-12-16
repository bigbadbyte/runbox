package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/bigbadbyte/runbox/run/agent"
)

const wf = `on: push
jobs:
  a:
    runs-on: x
    outputs: {v: "${{ steps.s.outputs.v }}"}
    steps:
      - id: s
        shell: sh
        run: |
          echo "hello $NAME ${{ secrets.TOKEN }}"
          echo "v=42" >> "$GITHUB_OUTPUT"
`

func input(t *testing.T, job string) *bytes.Buffer {
	t.Helper()
	b, err := json.Marshal(agent.Input{Protocol: agent.Protocol, File: "w.yml", Source: wf, Job: job,
		Secrets: map[string]string{"TOKEN": "tok-123"}, Workdir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewBuffer(b)
}

func TestRealMain(t *testing.T) {
	var out, errb bytes.Buffer
	host := agent.OSHost{TempDir: t.TempDir()}
	env := []string{"PATH=" + os.Getenv("PATH"), "NAME=box", "junk"}
	if code := realMain(input(t, "a"), &out, &errb, env, host); code != 0 {
		t.Fatalf("%d %s %s", code, out.String(), errb.String())
	}
	var end agent.Event
	var logs []string
	err := agent.Decode(&out, func(e agent.Event) error {
		switch e.Type {
		case agent.EvLog:
			logs = append(logs, e.Text)
		case agent.EvJobEnd:
			end = e
		}
		return nil
	})
	if err != nil || end.Conclusion != agent.Success || end.Outputs["v"] != "42" || strings.Join(logs, "|") != "hello box ***" {
		t.Fatal(err, end, logs)
	}
	if left, _ := filepath.Glob(filepath.Join(host.TempDir, "*")); len(left) != 0 {
		t.Fatal(left)
	}
}

func TestBadInput(t *testing.T) {
	var out, errb bytes.Buffer
	if code := realMain(input(t, "nope"), &out, &errb, nil, agent.OSHost{}); code != agent.ExitBadInput || !strings.Contains(errb.String(), "no job") {
		t.Fatal(code, errb.String())
	}
}

func TestSinkFailure(t *testing.T) {
	var errb bytes.Buffer
	if code := realMain(input(t, "a"), failWriter{}, &errb, []string{"PATH=" + os.Getenv("PATH")}, agent.OSHost{TempDir: t.TempDir()}); code != 0 ||
		!strings.Contains(errb.String(), "closed") {
		t.Fatal(code, errb.String())
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

func TestMain_(t *testing.T) {
	var got int
	exit = func(c int) { got = c }
	defer func() { exit = os.Exit }()
	stdin, stderr := os.Stdin, os.Stderr
	os.Stdin, _ = os.Open(os.DevNull)
	os.Stderr, _ = os.Open(os.DevNull)
	defer func() { os.Stdin, os.Stderr = stdin, stderr }()
	main()
	if got != agent.ExitBadInput {
		t.Fatal(got)
	}
}

func TestPackCmd(t *testing.T) {
	if _, ok := packCmd(nil, nil, nil, nil); ok {
		t.Fatal("no args")
	}
	if _, ok := packCmd([]string{"run"}, nil, nil, nil); ok {
		t.Fatal("other")
	}
	src, dst := t.TempDir(), t.TempDir()
	if err := os.WriteFile(src+"/f", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stream, errb bytes.Buffer
	if code, _ := packCmd([]string{"pack", src}, nil, &stream, &errb); code != 0 {
		t.Fatal(code, errb.String())
	}
	if code, _ := packCmd([]string{"unpack", dst + "/d"}, &stream, nil, &errb); code != 0 {
		t.Fatal(code, errb.String())
	}
	if b, _ := os.ReadFile(dst + "/d/f"); string(b) != "x" {
		t.Fatal(string(b))
	}
	if code, _ := packCmd([]string{"pack", src + "/none"}, nil, &stream, &errb); code != agent.ExitNothing {
		t.Fatal(code)
	}
	if code, _ := packCmd([]string{"unpack", dst}, strings.NewReader("junk"), nil, &errb); code != agent.ExitFailure || errb.Len() == 0 {
		t.Fatal(code)
	}
}

// TestTransfers: with Transfers set the agent asks for its caches with
// request events and reads the replies after the input.
func TestTransfers(t *testing.T) {
	src := "on: push\njobs:\n  a:\n    runs-on: x\n    caches: [{key: k, paths: [p]}]\n    steps:\n      - run: \"true\"\n"
	b, err := json.Marshal(agent.Input{Protocol: agent.Protocol, File: "w.yml", Source: src, Job: "a", Workdir: t.TempDir(),
		Stores: []string{agent.StoreCaches}})
	if err != nil {
		t.Fatal(err)
	}
	stdin := string(b) + "\n" + `{"id":1,"key":"k"}` + "\n"
	var out, errb bytes.Buffer
	host := agent.OSHost{TempDir: t.TempDir()}
	if code := realMain(strings.NewReader(stdin), &out, &errb, []string{"PATH=" + os.Getenv("PATH")}, host); code != 0 {
		t.Fatal(code, out.String(), errb.String())
	}
	var reqs []string
	_ = agent.Decode(&out, func(e agent.Event) error {
		if e.Type == agent.EvRequest {
			reqs = append(reqs, e.Request.Op)
		}
		return nil
	})
	if strings.Join(reqs, ",") != agent.OpCacheRestore {
		t.Fatal(reqs)
	}
}

func TestPackFilesCmd(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	if err := os.WriteFile(src+"/f", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stream, errb bytes.Buffer
	if code, _ := packCmd([]string{"pack-files", src}, strings.NewReader("f\x00"), &stream, &errb); code != 0 {
		t.Fatal(code, errb.String())
	}
	if code, _ := packCmd([]string{"unpack", dst + "/d"}, &stream, nil, &errb); code != 0 {
		t.Fatal(code, errb.String())
	}
	if b, _ := os.ReadFile(dst + "/d/f"); string(b) != "x" {
		t.Fatal(string(b))
	}
	if code, _ := packCmd([]string{"pack-files"}, strings.NewReader(""), &stream, &errb); code != agent.ExitFailure {
		t.Fatal(code)
	}
	if code, _ := packCmd([]string{"pack-files", src}, strings.NewReader(""), &stream, &errb); code != agent.ExitNothing {
		t.Fatal(code)
	}
	if code, _ := packCmd([]string{"pack-files", src}, iotest.ErrReader(errors.New("x")), &stream, &errb); code != agent.ExitFailure {
		t.Fatal(code)
	}
}

// Without a PATH (a backend whose exec doesn't keep the image's), the agent
// uses DefaultPath, so steps still find sh and the usual tools.
func TestRealMainDefaultPath(t *testing.T) {
	var out, errb bytes.Buffer
	if code := realMain(input(t, "a"), &out, &errb, []string{"NAME=box"}, agent.OSHost{TempDir: t.TempDir()}); code != 0 {
		t.Fatalf("%d %s %s", code, out.String(), errb.String())
	}
}

func TestVersionCmd(t *testing.T) {
	for _, arg := range []string{"version", "-version", "--version"} {
		var out bytes.Buffer
		if code, ok := packCmd([]string{arg}, nil, &out, nil); !ok || code != 0 || out.String() != "dev\n" {
			t.Fatal(arg, code, ok, out.String())
		}
	}
}
