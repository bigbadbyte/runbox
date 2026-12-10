package logs

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
)

var report = &exec.Report{Result: exec.Failure, Jobs: []*exec.JobReport{{ID: "a", Result: exec.Failure, Err: errors.New("e"),
	Outputs: map[string]string{"o": "1"}, Instances: []exec.InstanceReport{{Name: "a (1)", Result: exec.Failure, Err: errors.New("ie")}}},
	{ID: "b", Result: exec.Success}}}

func TestConsole(t *testing.T) {
	var b strings.Builder
	c := NewConsole(&b, false)
	c.Event("a", agent.Event{Type: agent.EvStepStart, Name: "s"})
	c.Event("a", agent.Event{Type: agent.EvLog, Text: "hi"})
	c.Event("a", agent.Event{Type: agent.EvAnnot, Level: "warning", Text: "w"})
	c.Event("a", agent.Event{Type: agent.EvStepEnd, Conclusion: agent.Failure})
	c.Event("a", agent.Event{Type: agent.EvStepEnd, Conclusion: agent.Success})
	c.Report(report)
	want := "[a] ▶ s\n[a]   hi\n[a] warning: w\n[a] ◀ failure\nfailure    a: e\n  a (1): ie\nsuccess    b\nworkflow: failure\n"
	if b.String() != want {
		t.Fatalf("%q", b.String())
	}
	b.Reset()
	q := NewConsole(&b, true)
	q.Event("a", agent.Event{Type: agent.EvLog, Text: "hi"})
	q.Event("a", agent.Event{Type: agent.EvAnnot, Level: "error", Text: "x"})
	if b.String() != "[a] error: x\n" {
		t.Fatalf("%q", b.String())
	}
	b.Reset()
	c.Event("a", agent.Event{Type: agent.EvStepStart, Name: "s", JobAttempt: 2})
	c.Event("a", agent.Event{Type: agent.EvStepEnd, Conclusion: agent.Failure, Attempt: 3})
	if b.String() != "[a#2] ▶ s\n[a] ◀ failure (attempt 3)\n" {
		t.Fatalf("attempts: %q", b.String())
	}
}

func TestDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	d, err := NewDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var m Multi = []Sink{d}
	m.Event("a (1)", agent.Event{Type: agent.EvLog, Text: "one"})
	m.Event("a (1)", agent.Event{Type: agent.EvLog, Text: "two"})
	m.Report(report)
	if d.Err() != nil {
		t.Fatal(d.Err())
	}
	b, err := os.ReadFile(filepath.Join(dir, "a__1_.jsonl"))
	if err != nil || strings.Count(string(b), "\n") != 2 || !strings.Contains(string(b), `"two"`) {
		t.Fatalf("%s %v", b, err)
	}
	var r ReportJSON
	b, _ = os.ReadFile(filepath.Join(dir, "report.json"))
	if err := json.Unmarshal(b, &r); err != nil || r.Result != "failure" || r.Jobs[0].Instances[0].Error != "ie" || r.Jobs[0].Outputs["o"] != "1" {
		t.Fatalf("%s %v", b, err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "report.json")); fi.Mode().Perm() != 0o600 {
		t.Fatal(fi.Mode())
	}
}

func TestDirErrors(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f")
	_ = os.WriteFile(file, nil, 0o600)
	if _, err := NewDir(filepath.Join(file, "x")); err == nil {
		t.Fatal("want mkdir error")
	}
	dir := t.TempDir()
	d, _ := NewDir(dir)
	_ = os.Mkdir(filepath.Join(dir, "a.jsonl"), 0o700) // can't open a directory for writing
	d.Event("a", agent.Event{Type: agent.EvLog})
	first := d.Err()
	_ = os.Mkdir(filepath.Join(dir, "report.json"), 0o700)
	d.Report(&exec.Report{})
	if first == nil || d.Err() != first {
		t.Fatal(first, d.Err())
	}
}

func TestFileName(t *testing.T) {
	for in, want := range map[string]string{"build (1.24, linux)": "build__1.24__linux_", "..": "_..", "a/b": "a_b", "": "_"} {
		if got := FileName(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
