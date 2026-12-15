package hubrun

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/run/exec"
)

func parseHealth(opts string) (Health, error) {
	o, err := parseOptions(opts, healthOptions)
	return o.Health, err
}

func TestParseHealth(t *testing.T) {
	h, err := parseHealth(`--health-cmd "pg_isready -U 'x y'" --health-interval=2s --health-timeout 1s --health-retries 5 --health-start-period 3s`)
	want := Health{Cmd: "pg_isready -U 'x y'", Interval: 2 * time.Second, Timeout: time.Second, Retries: 5, StartPeriod: 3 * time.Second}
	if err != nil || h != want {
		t.Fatalf("%+v %v", h, err)
	}
	if h, _ := parseHealth(""); h != (Health{Interval: defaultInterval, Timeout: defaultTimeout, Retries: defaultRetries}) {
		t.Fatalf("defaults %+v", h)
	}
	h, _ = parseHealth("--health-cmd='a b'  --health-cmd ''")
	if h.Cmd != "" {
		t.Fatalf("empty quoted word: %q", h.Cmd)
	}
	for opts, want := range map[string]string{
		"--privileged": "supported: --health-cmd,", "--health-cmd": "no value", `--health-cmd "x`: "unterminated",
		"--health-interval 0s": "positive duration", "--health-retries x": "positive number",
	} {
		if _, err := parseHealth(opts); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", opts, err, want)
		}
	}
}

func TestParseResourceOptions(t *testing.T) {
	for opts, want := range map[string]hub.Resources{
		"--cpus 1.5 --memory 512m --pids-limit=100": {CPUs: 1.5, MemoryMB: 512, Pids: 100},
		"-m 1.5g":          {MemoryMB: 1536},
		"--memory=1GiB":    {MemoryMB: 1024},
		"--memory 1kb":     {MemoryMB: 1},
		"--memory 3145728": {MemoryMB: 3},
	} {
		o, err := parseOptions(opts, resourceOptions)
		if err != nil || o.Res != want {
			t.Errorf("%s: %+v %v", opts, o.Res, err)
		}
	}
	for opts, want := range map[string]string{
		"--cpus 0": "positive number", "--memory 2x": "memory size", "--memory -1m": "memory size", "--memory m": "memory size",
		"--pids-limit 0": "positive number", "--health-cmd x": "supported: --cpus, --memory, --pids-limit, -m",
	} {
		if _, err := parseOptions(opts, resourceOptions); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", opts, err, want)
		}
	}
}

func TestServiceName(t *testing.T) {
	if n := serviceName("rb-1", 0, "db"); n != "rb-1-svc-db" {
		t.Fatal(n)
	}
	if n := serviceName("rb-1", 2, "a.b"); n != "rb-1-svc-2" {
		t.Fatal(n)
	}
	if n := serviceName("rb-1", 3, strings.Repeat("x", 30)); n != "rb-1-svc-3" {
		t.Fatal(n)
	}
}

func TestWithServices(t *testing.T) {
	in := map[string]any{"github": 1}
	if got := withServices(in, nil); len(got) != 1 {
		t.Fatal(got)
	}
	got := withServices(nil, []Started{{Key: "db", Handle: "ci.x", Ports: []string{"5432"}}})
	db := got["job"].(map[string]any)["services"].(map[string]any)["db"].(map[string]any)
	if db["id"] != "ci.x" || db["ports"].(map[string]any)["5432"] != "5432" {
		t.Fatal(got)
	}
}

// svcStub answers health probes: fail is how many fail first; err fails
// the exec itself.
type svcStub struct {
	*stub
	fail, probes int
	execErr      error
	hang         bool
}

func (s *svcStub) Exec(ctx context.Context, c string, h hub.Handle, p sandbox.ProcessSpec) (sandbox.Process, error) {
	if !strings.Contains(string(h), "-svc-") {
		return s.stub.Exec(ctx, c, h, p)
	}
	s.probes++
	if s.execErr != nil {
		return nil, s.execErr
	}
	code := 0
	if s.probes <= s.fail {
		code = 1
	}
	return &probeProc{code: code, hang: s.hang}, nil
}

type probeProc struct {
	code int
	hang bool
}

func (p *probeProc) Wait(ctx context.Context) (sandbox.ExitStatus, error) {
	if p.hang {
		<-ctx.Done()
		return sandbox.ExitStatus{}, ctx.Err()
	}
	return sandbox.ExitStatus{Code: p.code}, nil
}

func (p *probeProc) Signal(os.Signal) error { return nil }

const svcJob = `on: push
jobs:
  a:
    runs-on: x
    strategy: {matrix: {v: ["16"]}}
    services:
      db: {image: "pg:${{ matrix.v }}", env: {P: x}, ports: ["5432", "6379:6379/tcp"], options: "--health-cmd ok --health-interval 1ms --health-retries 2"}
      web: web:1
    steps: [{run: x}]
`

func runSvc(t *testing.T, s *svcStub, ctx context.Context) exec.Outcome {
	t.Helper()
	r := New(Config{Hub: s, Client: "c", Profile: "ci", Agent: "/a", Prefix: "t", Source: []byte(svcJob)})
	return r.RunJob(ctx, exec.Instance{Job: jobOf(t, svcJob), Name: "a", Contexts: map[string]any{"matrix": map[string]any{"v": "16"}}})
}

// The job box gets a host entry per key; each service joins its network,
// runs its image's init and is removed with the job.
func TestRunJobServices(t *testing.T) {
	s := &svcStub{stub: &stub{stream: hello + `{"type":"job-end","conclusion":"success"}` + "\n"}, fail: 1}
	if o := runSvc(t, s, context.Background()); o.Result != exec.Success {
		t.Fatalf("%+v", o)
	}
	job, db, web := s.jobs[0], s.jobs[1], s.jobs[2]
	if !slices.Equal(job.Start.Hosts, []hub.Host{{Name: "db", Addr: "127.0.0.1"}, {Name: "web", Addr: "127.0.0.1"}}) {
		t.Fatalf("job: %+v", job.Start)
	}
	if db.Name != "t-1-svc-db" || db.Start.Image != "pg:16" || !db.Start.Service || db.Start.NetworkOf != "ci.t-1" || db.Agent.Env["P"] != "x" {
		t.Fatalf("db: %+v", db)
	}
	if web.Start.Image != "web:1" || s.probes != 2 || s.deleted != 3 {
		t.Fatalf("web %+v probes %d deleted %d", web, s.probes, s.deleted)
	}
}

func TestRunJobServiceFailures(t *testing.T) {
	ok := hello + `{"type":"job-end","conclusion":"success"}` + "\n"
	for name, c := range map[string]struct {
		s    *svcStub
		want string
	}{
		"unhealthy": {&svcStub{stub: &stub{stream: ok}, fail: 5}, "unhealthy"},
		"exec":      {&svcStub{stub: &stub{stream: ok}, execErr: errBoom}, "boom"},
	} {
		t.Run(name, func(t *testing.T) {
			o := runSvc(t, c.s, context.Background())
			if o.Result != exec.Failure || !strings.Contains(o.Err.Error(), c.want) || c.s.deleted != 2 {
				t.Fatalf("%+v deleted %d", o, c.s.deleted)
			}
		})
	}
	s := &svcStub{stub: &stub{stream: ok, createErr: errBoom}}
	n := NetworkServices{Hub: s, Profile: "ci"}
	if st, err := n.Start(context.Background(), "ci.j", "j", []Service{{Key: "db"}}); len(st) != 0 || !errors.Is(err, errBoom) {
		t.Fatalf("%v %v", st, err)
	}
}

func TestServiceWaitCancel(t *testing.T) {
	s := &svcStub{stub: &stub{}, hang: true}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	n := NetworkServices{Hub: s}
	err := n.wait(ctx, "ci.t-1-svc-db", Health{Cmd: "x", Interval: time.Hour, Timeout: time.Hour, Retries: 3})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	s = &svcStub{stub: &stub{}, fail: 100}
	ctx, cancel = context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	err = n.wait(ctx, "ci.t-1-svc-db", Health{Cmd: "x", Interval: time.Hour, Timeout: time.Hour, Retries: 3, StartPeriod: time.Hour})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// A configured Services replaces the default.
func TestConfigServices(t *testing.T) {
	r := New(Config{Services: NetworkServices{Profile: "x"}})
	if r.services("x").(NetworkServices).Profile != "x" {
		t.Fatal("not used")
	}
}
