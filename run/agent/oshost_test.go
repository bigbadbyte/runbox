package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/spec"
)

func TestOSHost(t *testing.T) {
	h := OSHost{TempDir: t.TempDir(), Grace: 100 * time.Millisecond}
	p, err := h.TempFile("x-*")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.WriteFile(p, []byte("echo out; echo err >&2; exit 7")); err != nil {
		t.Fatal(err)
	}
	if b, err := h.ReadFile(p); err != nil || !strings.HasPrefix(string(b), "echo") {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatal(fi.Mode())
	}
	checkProcs(t, h, p)
}

func checkProcs(t *testing.T, h OSHost, p string) {
	t.Helper()
	var out, errb bytes.Buffer
	proc, err := h.Start(context.Background(), Proc{Args: []string{"sh", p}, Env: []string{"PATH=" + os.Getenv("PATH")}, Stdout: &out, Stderr: &errb})
	if err != nil {
		t.Fatal(err)
	}
	if code, err := proc.Wait(); code != 7 || err != nil || out.String() != "out\n" || errb.String() != "err\n" {
		t.Fatal(code, err, out.String(), errb.String())
	}
	proc, _ = h.Start(context.Background(), Proc{Args: []string{"true"}, Env: []string{"PATH=" + os.Getenv("PATH")}})
	if code, err := proc.Wait(); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	if err := h.MkdirAll(filepath.Join(h.TempDir, "a/b")); err != nil {
		t.Fatal(err)
	}
	if err := h.Remove(p); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Start(context.Background(), Proc{Args: []string{"/nonexistent"}}); err == nil {
		t.Fatal("want start error")
	}
	if _, err := (OSHost{TempDir: "/nonexistent"}).TempFile("x"); err == nil {
		t.Fatal("want temp error")
	}
}

// A cancelled step's whole process group goes, even children that ignore
// SIGTERM.
func TestOSHostCancelKillsGroup(t *testing.T) {
	h := OSHost{Grace: 200 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	pidFile := filepath.Join(t.TempDir(), "pid")
	script := "sh -c 'trap \"\" TERM; echo $$ > " + pidFile + "; sleep 30' & wait"
	proc, err := h.Start(ctx, Proc{Args: []string{"sh", "-c", script}, Env: []string{"PATH=" + os.Getenv("PATH")}})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if code, err := proc.Wait(); code != -1 || err == nil || time.Since(start) > 5*time.Second {
		t.Fatal(code, err)
	}
	b, _ := os.ReadFile(pidFile)
	pid := strings.TrimSpace(string(b))
	for i := 0; i < 50; i++ {
		if _, err := os.Stat("/proc/" + pid); os.IsNotExist(err) || pid == "" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("child %s survived", pid)
}

func TestReadInput(t *testing.T) {
	src := "on: push\njobs:\n  a: {runs-on: x, steps: [{run: x}]}\n"
	enc := func(in Input) *bytes.Buffer {
		b, _ := json.Marshal(in)
		return bytes.NewBuffer(b)
	}
	if _, req, err := ReadInput(enc(Input{Protocol: Protocol, File: "w", Source: src, Job: "a"})); err != nil || req.Job.ID != "a" {
		t.Fatal(err)
	}
	for _, in := range []Input{
		{Protocol: "agent/v0", Source: src, Job: "a"},
		{Protocol: Protocol, Source: "jobs: [", Job: "a"},
		{Protocol: Protocol, Source: src, Job: "b"},
	} {
		if _, _, err := ReadInput(enc(in)); err == nil {
			t.Errorf("%+v: want error", in)
		}
	}
	if _, _, err := ReadInput(strings.NewReader("{")); err == nil {
		t.Fatal("want decode error")
	}
	if ExitCode(Success) != 0 || ExitCode(Cancelled) != 2 || ExitCode(Failure) != 1 {
		t.Fatal("exit codes")
	}
}

func TestJobSecrets(t *testing.T) {
	all := map[string]string{"A": "1", "B": "2"}
	j := &spec.Job{}
	if len(JobSecrets(j, all)) != 2 {
		t.Fatal("all")
	}
	j.Ext.Secrets = []spec.String{{Value: "A"}, {Value: "C"}}
	if got := JobSecrets(j, all); len(got) != 1 || got["A"] != "1" {
		t.Fatal(got)
	}
}
