package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
