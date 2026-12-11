package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/notify"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/control/trigger"
	"github.com/bigbadbyte/runbox/control/worker"
	"github.com/bigbadbyte/runbox/run/exec"
)

var bg = context.Background()

type clock struct{}

func (clock) Now() time.Time { return time.Now() }

func newQueue() *sched.Queue { return sched.New(clock{}, time.Minute) }

func TestRecover(t *testing.T) {
	st := store.NewMemory()
	t0 := time.Unix(100, 0)
	for i, r := range []store.Run{
		{ID: "done", State: store.Succeeded},
		{ID: "held", State: store.Waiting},
		{ID: "old", State: store.Running, Group: "g", Priority: 1, Needs: sched.Resources{MemoryMB: 64}},
		{ID: "mid", State: store.Queued, Group: "g", Jobs: []store.Job{{Name: "a", State: store.Queued}, {Name: "b", State: store.Skipped}}},
		{ID: "new", State: store.Assigned, Group: "g"},
	} {
		r.Created = t0.Add(time.Duration(i) * time.Second)
		if err := st.CreateRun(bg, r); err != nil {
			t.Fatal(err)
		}
	}
	q := newQueue()
	if err := Recover(bg, st, q); err != nil {
		t.Fatal(err)
	}
	unqueued(t, q, "done", "held") // finished; waiting for approval
	mid, _ := st.GetRun(bg, "mid")
	evs, _ := st.Events(bg, "mid", 0, 0)
	if mid.State != store.Cancelled || mid.Jobs[0].State != store.Cancelled || mid.Jobs[1].State != store.Skipped || len(evs) != 1 {
		t.Fatalf("%+v %v", mid, evs)
	}
	if _, ok := q.LeaseWithin("w", nil, sched.Resources{MemoryMB: 32}); ok {
		t.Fatal("needs lost")
	}
	if l, ok := q.Lease("w", nil); !ok || l.ID != "old" {
		t.Fatal("group's active run first:", l)
	}
}

type failStore struct {
	store.Store
	list, update, appendEv bool
}

var errDisk = errors.New("disk on fire")

func (s failStore) ListRuns(ctx context.Context, f store.Filter) ([]store.Run, error) {
	if s.list {
		return nil, errDisk
	}
	return s.Store.ListRuns(ctx, f)
}

func (s failStore) UpdateRun(ctx context.Context, id string, fn func(*store.Run) error) (store.Run, error) {
	if s.update {
		return store.Run{}, errDisk
	}
	return s.Store.UpdateRun(ctx, id, fn)
}

func (s failStore) AppendEvents(ctx context.Context, id string, evs ...store.Event) (int64, error) {
	if s.appendEv {
		return 0, errDisk
	}
	return s.Store.AppendEvents(ctx, id, evs...)
}

func TestRecoverErrors(t *testing.T) {
	for _, fs := range []failStore{{list: true}, {update: true}, {appendEv: true}} {
		mem := store.NewMemory()
		_ = mem.CreateRun(bg, store.Run{ID: "a", State: store.Queued, Group: "g"})
		_ = mem.CreateRun(bg, store.Run{ID: "b", State: store.Queued, Group: "g", Created: time.Unix(1, 0)})
		_ = mem.CreateRun(bg, store.Run{ID: "c", State: store.Queued, Group: "g", Created: time.Unix(2, 0)})
		fs.Store = mem
		if err := Recover(bg, fs, newQueue()); !errors.Is(err, errDisk) {
			t.Errorf("%+v: %v", fs, err)
		}
	}
	q := newQueue()
	_, _ = q.Enqueue(sched.Item{ID: "a"})
	mem := store.NewMemory()
	_ = mem.CreateRun(bg, store.Run{ID: "a", State: store.Queued})
	if err := Recover(bg, mem, q); !errors.Is(err, sched.ErrDuplicate) {
		t.Fatal(err)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	if err := Serve(bg, ln, Config{Store: failStore{Store: mem, list: true}, Queue: newQueue()}); !errors.Is(err, errDisk) {
		t.Fatal(err)
	}
}

const wf = `on: workflow_dispatch
jobs:
  a: {runs-on: x, steps: [{run: "true"}]}
`

// End to end in process: submit over HTTP, an in-process worker runs it.
func TestServe(t *testing.T) {
	token, line, err := NewToken("ci", []api.Scope{api.ScopeRead, api.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	toks, err := ReadTokens(strings.NewReader(line))
	if err != nil {
		t.Fatal(err)
	}
	ok := exec.RunnerFunc(func(context.Context, exec.Instance) exec.Outcome { return exec.Outcome{Result: exec.Success} })
	w := &worker.Worker{Name: "local", Labels: []string{sched.AnyLabel}, Dir: t.TempDir(), Poll: time.Millisecond,
		Runner: func(worker.Job) (exec.Runner, error) { return ok, nil }}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error, 1)
	ended := make(chan notify.Message, 1)
	n := notifyFunc(func(m notify.Message) error { ended <- m; return nil })
	go func() {
		done <- Serve(ctx, ln, Config{Store: store.NewMemory(), Queue: newQueue(), Auth: toks, Workers: []*worker.Worker{w}, Notifier: n})
	}()
	base := "http://" + ln.Addr().String()
	push, _ := json.Marshal(api.WorkflowRequest{Source: wf})
	var pushed api.WorkflowJSON
	call(t, token, "PUT "+base+"/api/v1/workflows/ci", push, &pushed) // the memory store is the registry too
	body, _ := json.Marshal(api.SubmitRequest{Workflow: "ci"})
	var run api.RunJSON
	call(t, token, "POST "+base+"/api/v1/runs", body, &run)
	deadline := time.Now().Add(5 * time.Second)
	for run.State != "succeeded" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		call(t, token, "GET "+base+"/api/v1/runs/"+run.ID, nil, &run)
	}
	if run.State != "succeeded" {
		t.Fatal(run)
	}
	if m := <-ended; m.ID != run.ID || m.State != "succeeded" {
		t.Fatalf("%+v", m)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type notifyFunc func(notify.Message) error

func (f notifyFunc) Notify(_ context.Context, m notify.Message) error { return f(m) }

// A registered workflow's schedule fires (each minute: at once), and a
// signed webhook reaches the API without a token.
var writeToken = api.Tokens{api.HashToken("w"): {Name: "u", Scopes: []api.Scope{api.ScopeWrite}}}

func TestServeTriggers(t *testing.T) {
	st := store.NewMemory()
	src := "on: {schedule: [{cron: '* * * * *'}]}\njobs:\n  a: {runs-on: x, steps: [{run: \"true\"}]}\n"
	_, _ = st.PutWorkflow(bg, store.Workflow{Name: "tick", Version: "v", Source: []byte(src), Created: time.Now()})
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, ln, Config{Store: st, Queue: newQueue(), Auth: writeToken, CronEvery: time.Millisecond,
			Hooks: trigger.StaticHooks{}})
	}()
	deadline := time.Now().Add(5 * time.Second)
	var runs []store.Run
	for len(runs) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		runs, _ = st.ListRuns(bg, store.Filter{})
	}
	if len(runs) == 0 || runs[0].Event != "schedule" || !strings.HasPrefix(runs[0].ID, "cron-") {
		t.Fatalf("%+v", runs)
	}
	resp, err := http.Post("http://"+ln.Addr().String()+"/api/v1/hooks/github", "application/json", strings.NewReader("{}"))
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatal(resp, err)
	}
	resp.Body.Close()
	checkChain(t, st, "http://"+ln.Addr().String(), runs[len(runs)-1].ID)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// checkChain: when run id (of tick) ends, a workflow following tick
// (on.workflow_run) fires.
func checkChain(t *testing.T, st *store.Memory, base, id string) {
	t.Helper()
	src := "on: {workflow_run: {workflows: [tick]}}\njobs:\n  a: {runs-on: x, steps: [{run: \"true\"}]}\n"
	_, _ = st.PutWorkflow(bg, store.Workflow{Name: "after", Version: "v", Source: []byte(src), Created: time.Now()})
	var out map[string]any
	call(t, "w", "POST "+base+"/api/v1/runs/"+id+"/cancel", nil, &out)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if runs, _ := st.ListRuns(bg, store.Filter{Workflow: "after"}); len(runs) > 0 {
			if runs[0].Event != "workflow_run" {
				t.Fatalf("%+v", runs[0])
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("workflow_run did not fire")
}

// An explicit registry wins over the store's; a store that isn't one gives
// none.
func TestRegistry(t *testing.T) {
	m := store.NewMemory()
	if registry(Config{Store: failStore{Store: m}, Workflows: m}) != m || registry(Config{Store: failStore{Store: m}}) != nil {
		t.Fatal("registry")
	}
}

// call does "METHOD url".
func call(t *testing.T, token, do string, body []byte, out any) {
	t.Helper()
	method, url, _ := strings.Cut(do, " ")
	req, _ := http.NewRequest(method, url, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 || json.Unmarshal(b, out) != nil {
		t.Fatal(resp.StatusCode, string(b))
	}
}

// Stopped before it serves: a clean exit.
func TestServeStopped(t *testing.T) {
	ctx, cancel := context.WithCancel(bg)
	cancel()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	if err := Serve(ctx, ln, Config{Store: failStore{Store: store.NewMemory(), list: true}, Queue: newQueue()}); err != nil {
		t.Fatal(err)
	}
}

func TestServeErrors(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	if err := Serve(bg, ln, Config{Store: store.NewMemory(), Queue: newQueue(), CertFile: "x"}); err == nil {
		t.Fatal("half a TLS config")
	}
	_ = ln.Close()
	if err := Serve(bg, ln, Config{Store: store.NewMemory(), Queue: newQueue()}); err == nil {
		t.Fatal("closed listener")
	}
	ln, _ = net.Listen("tcp", "127.0.0.1:0")
	if err := Serve(bg, ln, Config{Store: store.NewMemory(), Queue: newQueue(), CertFile: "/nonexistent", KeyFile: "/nonexistent"}); err == nil {
		t.Fatal("missing certificate")
	}
}

func TestTokens(t *testing.T) {
	h := api.HashToken("x")
	got, err := ReadTokens(strings.NewReader("# c\n\nci " + strings.ToUpper(h) + " runs:read\n"))
	if err != nil || got[h].Name != "ci" || !got[h].Has(api.ScopeRead) || got[h].Has(api.ScopeWrite) {
		t.Fatal(got, err)
	}
	for in, want := range map[string]string{
		"a b":                    "want <name>",
		"a zz runs:read":         "not a sha256",
		"a " + h + " runs:admin": "unknown scope",
		"a " + h + " runs:read\nb " + h + " runs:read": "line 2: the same token twice",
	} {
		if _, err := ReadTokens(strings.NewReader(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", in, err)
		}
	}
}

func TestNewToken(t *testing.T) {
	for _, c := range []struct {
		name   string
		scopes []api.Scope
		want   string
	}{{"two words", []api.Scope{api.ScopeRead}, "one word"}, {"", []api.Scope{api.ScopeRead}, "one word"},
		{"a", []api.Scope{"x"}, "unknown scope"}, {"a", nil, "needs a scope"}} {
		if _, _, err := NewToken(c.name, c.scopes); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	a, _, _ := NewToken("a", []api.Scope{api.ScopeRead})
	b, _, _ := NewToken("a", []api.Scope{api.ScopeRead})
	if a == b || !strings.HasPrefix(a, "rbx_") || len(a) != 68 {
		t.Fatal(a, b)
	}
}

func unqueued(t *testing.T, q *sched.Queue, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, ok := q.State(id); ok {
			t.Fatal(id, "queued")
		}
	}
}
