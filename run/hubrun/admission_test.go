package hubrun

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/run/exec"
)

// full refuses the first n creates as a full quota would.
type full struct {
	stub
	n int
}

func (f *full) Create(ctx context.Context, c string, j hub.Job) (hub.Handle, hub.Resolved, error) {
	if f.n > 0 {
		f.n--
		return "", hub.Resolved{}, &hub.Refusal{Reason: "client quota", RetryAfter: time.Millisecond}
	}
	return f.stub.Create(ctx, c, j)
}

func TestCreateWaitsForRoom(t *testing.T) {
	f := &full{stub: stub{stream: hello + `{"type":"job-end","conclusion":"success"}` + "\n"}, n: 2}
	r := New(Config{Hub: f, Client: "c", Profile: "ci", Agent: "/a", Prefix: "t", Source: []byte(plain)})
	if o := r.RunJob(context.Background(), exec.Instance{Job: jobOf(t, plain), Name: "a"}); o.Result != exec.Success || f.n != 0 {
		t.Fatalf("%+v %d", o, f.n)
	}
	// no room until the context ends: the refusal is the error
	f.n = 1 << 30
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := create(ctx, f, "c", hub.Job{}); !errors.Is(err, hub.ErrAdmission) {
		t.Fatal(err)
	}
	// other errors are not retried
	f.n, f.createErr = 0, errBoom
	if _, err := create(context.Background(), f, "c", hub.Job{}); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
}

// deaf can't be signalled (as Docker's exec'd processes); removing its
// sandbox ends it.
type deaf struct {
	stub
	proc *stubProc
}

func (d *deaf) Exec(ctx context.Context, c string, h hub.Handle, p sandbox.ProcessSpec) (sandbox.Process, error) {
	pr, err := d.stub.Exec(ctx, c, h, p)
	d.proc = pr.(*stubProc)
	return deafProc{d.proc}, err
}

func (d *deaf) Delete(ctx context.Context, c string, h hub.Handle) error {
	first := d.deleted == 0
	err := d.stub.Delete(ctx, c, h)
	if first {
		close(d.proc.done) // after the count: the close orders it before RunJob returns
	}
	return err
}

type deafProc struct{ *stubProc }

func (deafProc) Signal(os.Signal) error { return sandbox.ErrUnsupported }

// A cancelled job whose agent can't be signalled: its sandbox is removed
// at once (and again, harmlessly, when the job ends); the job is cancelled.
func TestCancelRemovesUnsignallable(t *testing.T) {
	d := &deaf{stub: stub{stream: hello, block: true}}
	r := New(Config{Hub: d, Client: "c", Profile: "ci", Agent: "/a", Prefix: "t", Source: []byte(plain)})
	ctx, cancel := context.WithCancel(context.Background())
	go cancel()
	if o := r.RunJob(ctx, exec.Instance{Job: jobOf(t, plain), Name: "a"}); o.Result != exec.Cancelled || d.deleted != 2 {
		t.Fatalf("%+v deleted %d", o, d.deleted)
	}
}
