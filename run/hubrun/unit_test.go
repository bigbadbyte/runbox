package hubrun

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/spec"
)

var errBoom = errors.New("boom")

// stub is a Sandboxes whose process writes a fixed agent stream.
type stub struct {
	createErr error
	execErr   error
	stream    string
	code      int
	waitErr   error
	block     bool
	jobs      []hub.Job
	deleted   int
	signalled bool
}

func (s *stub) Create(_ context.Context, _ string, j hub.Job) (hub.Handle, hub.Resolved, error) {
	s.jobs = append(s.jobs, j)
	return "ci." + hub.Handle(j.Name), hub.Resolved{}, s.createErr
}

func (s *stub) Delete(context.Context, string, hub.Handle) error { s.deleted++; return nil }

func (s *stub) Exec(_ context.Context, _ string, _ hub.Handle, p sandbox.ProcessSpec) (sandbox.Process, error) {
	if s.execErr != nil {
		return nil, s.execErr
	}
	io.Copy(io.Discard, p.Stdin) //nolint:errcheck
	pr := &stubProc{s: s, done: make(chan struct{})}
	go func() {
		io.WriteString(p.Stdout, s.stream) //nolint:errcheck
		if !s.block {
			close(pr.done)
		}
	}()
	return pr, nil
}

type stubProc struct {
	s    *stub
	done chan struct{}
}

func (p *stubProc) Wait(context.Context) (sandbox.ExitStatus, error) {
	<-p.done
	return sandbox.ExitStatus{Code: p.s.code}, p.s.waitErr
}

func (p *stubProc) Signal(os.Signal) error {
	p.s.signalled = true
	close(p.done)
	return nil
}

const hello = `{"type":"hello","protocol":"agent/v1"}` + "\n"

func jobOf(t *testing.T, src string) *spec.Job {
	t.Helper()
	w, ds := spec.Parse("w.yml", []byte(src))
	if ds.HasErrors() {
		t.Fatalf("%s", ds)
	}
	return w.Jobs[0]
}

// jobsOf parses src and returns its jobs by id.
func jobsOf(t *testing.T, src string) map[string]*spec.Job {
	t.Helper()
	w, ds := spec.Parse("w.yml", []byte(src))
	if ds.HasErrors() {
		t.Fatalf("%s", ds)
	}
	out := map[string]*spec.Job{}
	for _, j := range w.Jobs {
		out[j.ID] = j
	}
	return out
}

const plain = "on: push\njobs:\n  a: {runs-on: x, steps: [{run: x}]}\n"

func runOne(t *testing.T, s *stub, ctx context.Context, src string) exec.Outcome {
	t.Helper()
	r := New(Config{Hub: s, Client: "c", Profile: "ci", Agent: "/a", Prefix: "t", Source: []byte(src)})
	return r.RunJob(ctx, exec.Instance{Job: jobOf(t, src), Name: "a"})
}

func TestOutcomes(t *testing.T) {
	for name, c := range map[string]struct {
		s    *stub
		want exec.Result
		err  string
	}{
		"success":  {&stub{stream: hello + `{"type":"job-end","conclusion":"success","outputs":{"o":"1"}}` + "\n"}, exec.Success, ""},
		"failure":  {&stub{stream: hello + `{"type":"job-end","conclusion":"failure","exitCode":4}` + "\n", code: 1}, exec.Failure, ""},
		"cancel":   {&stub{stream: hello + `{"type":"job-end","conclusion":"cancelled"}` + "\n", code: 2}, exec.Cancelled, ""},
		"no end":   {&stub{stream: hello, code: 3}, exec.Failure, "no job-end"},
		"bad":      {&stub{stream: "junk"}, exec.Failure, "decode"},
		"wait err": {&stub{stream: hello, waitErr: errBoom}, exec.Failure, "boom"},
		"create":   {&stub{createErr: errBoom}, exec.Failure, "create sandbox: boom"},
		"exec":     {&stub{execErr: errBoom}, exec.Failure, "start agent: boom"},
	} {
		t.Run(name, func(t *testing.T) {
			o := runOne(t, c.s, context.Background(), plain)
			if o.Result != c.want || (c.err == "") != (o.Err == nil) || (o.Err != nil && !strings.Contains(o.Err.Error(), c.err)) {
				t.Fatalf("%+v", o)
			}
			if name == "failure" && o.ExitCode != 4 || name == "success" && o.Outputs["o"] != "1" {
				t.Fatalf("%+v", o)
			}
			if name != "create" && c.s.deleted != 1 {
				t.Fatal("sandbox not deleted")
			}
		})
	}
}

func TestCancelSignalsAgent(t *testing.T) {
	s := &stub{stream: hello, block: true}
	ctx, cancel := context.WithCancel(context.Background())
	go cancel()
	o := runOne(t, s, ctx, plain)
	if !s.signalled || o.Result != exec.Cancelled {
		t.Fatalf("%+v", o)
	}
	s = &stub{createErr: errBoom}
	if o := runOne(t, s, ctx, plain); o.Result != exec.Cancelled {
		t.Fatalf("%+v", o)
	}
}

func TestJobFor(t *testing.T) {
	src := `on: push
jobs:
  a:
    runs-on: x
    container: {image: "img:${{ matrix.v }}"}
    sandbox: {backend: gvisor}
    resources: {cpus: 2, memoryMB: 512, diskMB: 100}
    strategy: {matrix: {v: [1]}}
    steps: [{run: x}]
`
	s := &stub{stream: hello + `{"type":"job-end","conclusion":"success"}` + "\n"}
	r := New(Config{Hub: s, Profile: "ci", Prefix: "rb"})
	r.RunJob(context.Background(), exec.Instance{Job: jobOf(t, src), Contexts: map[string]any{"matrix": map[string]any{"v": "1"}}})
	j := s.jobs[0]
	if j.Name != "rb-1" || j.Mode != hub.ModeExec || j.Start.Image != "img:1" || j.Start.Runtime != "gvisor" ||
		j.Start.Resources.CPUs != 2 || j.Start.Resources.MemoryMB != 512 || j.Start.Resources.DiskMB != 100 {
		t.Fatalf("%+v", j)
	}
}

func TestJobForErrors(t *testing.T) {
	bad := `"${{ fromJSON('{') }}"`
	for name, c := range map[string]struct{ job, want string }{
		"svc vols":  {"services: {db: {image: pg, volumes: [/a:/b]}}", "services.db.volumes: not supported"},
		"svc vexpr": {"services: {db: {image: pg, volumes: [" + bad + "]}}", "services.db.volumes"},
		"svc creds": {"services: {db: {image: pg, credentials: {username: u}}}", "services.db.credentials: username and password"},
		"svc ckey":  {"services: {db: {image: pg, credentials: {token: t}}}", `services.db.credentials: not supported by this runner: key "token"`},
		"c creds":   {"container: {image: a, credentials: {username: u, password: " + bad + "}}", "container.credentials: password"},
		"svc key":   {"services: {-db: {image: pg}}", "services.-db.key"},
		"svc image": {"services: {db: {image: " + bad + "}}", "services.db.image"},
		"svc none":  {"services: {db: {env: {A: b}}}", "services.db.image"},
		"svc env":   {"services: {db: {image: pg, env: {A: " + bad + "}}}", "services.db.env"},
		"svc port":  {"services: {db: {image: pg, ports: [8080:80]}}", "services.db.ports"},
		"svc pexpr": {"services: {db: {image: pg, ports: [" + bad + "]}}", "services.db.ports"},
		"svc opt":   {"services: {db: {image: pg, options: --privileged}}", "services.db.options"},
		"svc oexpr": {"services: {db: {image: pg, options: " + bad + "}}", "services.db.options"},
		"container": {"container: {image: a, options: --privileged}", `container.options: not supported by this runner: "--privileged"`},
		"c oexpr":   {"container: {image: a, options: " + bad + "}", "container.options"},
		"c health":  {"container: {image: a, options: --health-cmd x}", "container.options"},
		"ports":     {"container: {image: a, ports: [80]}", "container.ports"},
		"vol path":  {"volumes: [{name: v, path: " + bad + "}]", "volumes[0].path"},
		"vol ro":    {"volumes: [{name: v, path: /v, readOnly: " + bad + "}]", "volumes[0].readOnly"},
		"c vols":    {"container: {image: a, volumes: [/host:/x]}", "container.volumes: not supported"},
		"c anon":    {"container: {image: a, volumes: [/x]}", "container.volumes"},
		"c mode":    {"container: {image: a, volumes: [\"v:/x:z\"]}", "mode \"z\""},
		"c rel":     {"container: {image: a, volumes: [./x:/x]}", "container.volumes"},
		"c expr":    {"container: {image: a, volumes: [" + bad + "]}", "container.volumes"},
		"caches":    {"caches: [{key: k, paths: [p]}]", "caches"},
		"preset":    {"sandbox: {preset: hardened}", "sandbox.preset"},
		"image":     {"container: {image: " + bad + "}", "container.image"},
		"memory":    {"resources: {memoryMB: " + bad + "}", "resources.memoryMB"},
		"cpus":      {"resources: {cpus: " + bad + "}", "resources.cpus"},
	} {
		t.Run(name, func(t *testing.T) {
			src := "on: push\njobs:\n  a:\n    runs-on: x\n    " + c.job + "\n    steps: [{run: x}]\n"
			w, ds := spec.Parse("w.yml", []byte(src))
			if ds.HasErrors() {
				t.Fatalf("%s", ds)
			}
			o := New(Config{Hub: &stub{}}).RunJob(context.Background(), exec.Instance{Job: w.Jobs[0]})
			if o.Result != exec.Failure || o.Err == nil || !strings.Contains(o.Err.Error(), c.want) {
				t.Fatalf("%+v", o)
			}
		})
	}
}

func TestInputError(t *testing.T) {
	r := New(Config{})
	if _, err := r.input(exec.Instance{Job: &spec.Job{}, Contexts: map[string]any{"x": func() {}}}); err == nil {
		t.Fatal("want marshal error")
	}
}

// A retried job's events say which attempt they belong to.
func TestJobAttempt(t *testing.T) {
	s := &stub{stream: hello + `{"type":"job-end","conclusion":"success"}` + "\n"}
	var got []int
	r := New(Config{Hub: s, Client: "c", Profile: "ci", Agent: "/a", Prefix: "t", Source: []byte(plain),
		Events: func(_ string, e agent.Event) { got = append(got, e.JobAttempt) }})
	r.RunJob(context.Background(), exec.Instance{Job: jobOf(t, plain), Name: "a", Attempt: 2})
	if len(got) != 2 || got[0] != 2 || got[1] != 2 {
		t.Fatal(got)
	}
}

// runbox volumes:, container.volumes and service volumes become hub mounts
// of the profile's host volumes by name.
func TestJobForMounts(t *testing.T) {
	src := `on: push
jobs:
  a:
    runs-on: x
    container: {image: img, volumes: ["cache:/c:ro", "work:/w:rw"]}
    volumes: [{name: data, path: "/d/${{ matrix.v }}", readOnly: true}, {name: data, path: /e}]
    strategy: {matrix: {v: [1]}}
    services:
      db: {image: pg, volumes: ["pgdata:/var/lib/pg"]}
    steps: [{run: x}]
`
	s := &stub{stream: hello + `{"type":"job-end","conclusion":"success"}` + "\n"}
	r := New(Config{Hub: s, Profile: "ci", Prefix: "rb"})
	r.RunJob(context.Background(), exec.Instance{Job: jobOf(t, src), Contexts: map[string]any{"matrix": map[string]any{"v": "1"}}})
	want := []hub.VolumeMount{{Volume: "cache", Path: "/c", ReadOnly: true}, {Volume: "work", Path: "/w"},
		{Volume: "data", Path: "/d/1", ReadOnly: true}, {Volume: "data", Path: "/e"}}
	if len(s.jobs) != 2 || !slices.Equal(s.jobs[0].Start.Mounts, want) {
		t.Fatalf("job mounts %+v", s.jobs)
	}
	if m := s.jobs[1].Start.Mounts; !slices.Equal(m, []hub.VolumeMount{{Volume: "pgdata", Path: "/var/lib/pg"}}) {
		t.Fatalf("service mounts %+v", m)
	}
}

// container and service credentials become the hub jobs' image
// credentials, evaluated with the job's secrets.
func TestJobForCredentials(t *testing.T) {
	src := `on: push
jobs:
  a:
    runs-on: x
    container: {image: img, credentials: {username: bot, password: "${{ secrets.P }}"}}
    services:
      db: {image: pg, credentials: {username: "${{ secrets.U }}", password: "${{ secrets.P }}"}}
    steps: [{run: x}]
`
	s := &stub{stream: hello + `{"type":"job-end","conclusion":"success"}` + "\n"}
	r := New(Config{Hub: s, Profile: "ci", Prefix: "rb", Secrets: map[string]string{"P": "pw", "U": "svc"}})
	in := exec.Instance{Job: jobOf(t, src), Contexts: map[string]any{}}
	r.RunJob(context.Background(), in)
	if len(s.jobs) != 2 || *s.jobs[0].Start.ImageAuth != (hub.ImageAuth{Username: "bot", Password: "pw"}) ||
		*s.jobs[1].Start.ImageAuth != (hub.ImageAuth{Username: "svc", Password: "pw"}) {
		t.Fatalf("jobs %+v", s.jobs)
	}
	if _, ok := in.Contexts["secrets"]; ok {
		t.Fatal("secrets leaked into the instance contexts")
	}
}

// container.options' resource flags fill what resources: leaves unset;
// service resource flags size the service.
func TestJobForOptions(t *testing.T) {
	src := `on: push
jobs:
  a:
    runs-on: x
    container: {image: img, options: "--cpus 2 --memory 1g --pids-limit 50"}
    resources: {cpus: 1}
    services:
      db: {image: pg, options: "--memory 256m --health-retries 2"}
    steps: [{run: x}]
  b:
    runs-on: x
    container: {image: img, options: "-m 64m"}
    steps: [{run: x}]
`
	w := jobsOf(t, src)
	for id, want := range map[string]hub.Resources{"a": {CPUs: 1, MemoryMB: 1024, Pids: 50}, "b": {MemoryMB: 64}} {
		s := &stub{stream: hello + `{"type":"job-end","conclusion":"success"}` + "\n"}
		New(Config{Hub: s, Profile: "ci", Prefix: "rb"}).RunJob(context.Background(), exec.Instance{Job: w[id], Contexts: map[string]any{}})
		if *s.jobs[0].Start.Resources != want {
			t.Errorf("%s: %+v", id, *s.jobs[0].Start.Resources)
		}
		if id == "a" && *s.jobs[1].Start.Resources != (hub.Resources{MemoryMB: 256}) {
			t.Errorf("service: %+v", s.jobs[1].Start)
		}
	}
}

// ProfileFor picks each job's profile (services go there too).
func TestProfileFor(t *testing.T) {
	src := "on: push\njobs:\n  a:\n    runs-on: [x, \"${{ matrix.size }}\"]\n    strategy: {matrix: {size: [big]}}\n    steps: [{run: x}]\n"
	s := &stub{stream: hello + `{"type":"job-end","conclusion":"success"}` + "\n"}
	r := New(Config{Hub: s, Profile: "ci", Prefix: "rb", ProfileFor: func(l []string) string { return "p-" + strings.Join(l, "-") }})
	ctxs := map[string]any{"matrix": map[string]any{"size": "big"}}
	r.RunJob(context.Background(), exec.Instance{Job: jobOf(t, src), Contexts: ctxs})
	if s.jobs[0].Profile != "p-x-big" || r.services("p-big").(NetworkServices).Profile != "p-big" {
		t.Fatalf("%+v", s.jobs[0])
	}
	bad := "on: push\njobs:\n  a:\n    runs-on: \"${{ fromJSON('{') }}\"\n    steps: [{run: x}]\n"
	out := r.RunJob(context.Background(), exec.Instance{Job: jobOf(t, bad), Contexts: map[string]any{}})
	if out.Result != exec.Failure || out.Err == nil || !strings.Contains(out.Err.Error(), "runs-on") {
		t.Fatalf("%+v", out)
	}
}
