package sandboxtest_test

import (
	"context"
	"errors"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

func TestFakePassesContract(t *testing.T) {
	sandboxtest.Contract(t, sandboxtest.Harness{
		New: func(*testing.T) sandbox.Backend { return &sandboxtest.Backend{} },
		Restart: func(_ *testing.T, b sandbox.Backend) sandbox.Backend {
			return &sandboxtest.Backend{Store: b.(*sandboxtest.Backend).Store}
		},
	})
}

func TestFakeWithFewerFeaturesPassesContract(t *testing.T) {
	feats := sandbox.NewSet(sandbox.FeatureNetworkNone)
	sandboxtest.Contract(t, sandboxtest.Harness{
		New:  func(*testing.T) sandbox.Backend { return &sandboxtest.Backend{BackendName: "small", Feats: &feats} },
		Spec: func(o, n string) sandbox.Spec { return sandbox.Spec{Owner: o, Name: n} },
		Env:  []string{"PATH=/usr/bin:/bin"},
	})
}

func TestFakeLifecycle(t *testing.T) {
	ctx := context.Background()
	b := &sandboxtest.Backend{BackendName: "f", Props: sandbox.NewSet(sandbox.PropUserNS)}
	if b.Name() != "f" || !b.Properties().Has(sandbox.PropUserNS) || b.Preflight(ctx) != nil {
		t.Fatal("accessors")
	}
	sb, err := b.Create(ctx, sandbox.Spec{Owner: "o", Name: "n", Labels: map[string]string{"a": "b"}})
	if err != nil {
		t.Fatal(err)
	}
	fs := sb.(*sandboxtest.Sandbox)
	if fs.Spec().Labels["a"] != "b" {
		t.Fatal("spec kept")
	}
	if _, err := b.Create(ctx, sandbox.Spec{Owner: "o", Name: "n"}); !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("duplicate name: %v", err)
	}
	if _, err := sb.Exec(ctx, sandbox.ProcessSpec{}); !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("empty args: %v", err)
	}
	p, err := sb.Exec(ctx, sandbox.ProcessSpec{Args: []string{"true"}, Env: []string{"PATH=/usr/bin:/bin"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Signal(syscall.SIGTERM); !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatalf("signal: %v", err)
	}
	if st, err := p.Wait(ctx); err != nil || st.Code != 0 {
		t.Fatalf("wait %v %v", st, err)
	}
	if len(fs.Execs) != 1 {
		t.Fatalf("execs %v", fs.Execs)
	}
	checkFakeStopRemove(t, b, sb)
}

func checkFakeStopRemove(t *testing.T, b *sandboxtest.Backend, sb sandbox.Sandbox) {
	t.Helper()
	ctx := context.Background()
	short, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if _, err := sb.Wait(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait on running sandbox: %v", err)
	}
	if err := sb.Stop(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err := sb.Stop(ctx, 0); err != nil {
		t.Fatal("stop twice")
	}
	if _, err := sb.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.Exec(ctx, sandbox.ProcessSpec{Args: []string{"true"}}); !errors.Is(err, sandbox.ErrStopped) {
		t.Fatalf("exec after stop: %v", err)
	}
	infos, _ := b.List(ctx, "o")
	if len(infos) != 1 || infos[0].Running {
		t.Fatalf("stopped sandbox listed as %+v", infos)
	}
	_ = sb.Remove(ctx)
	if err := sb.Stop(ctx, 0); !errors.Is(err, sandbox.ErrRemoved) {
		t.Fatalf("stop after remove: %v", err)
	}
	if _, err := b.Create(ctx, sandbox.Spec{Owner: "o", Name: "n"}); err != nil {
		t.Fatalf("name reusable after remove: %v", err)
	}
}

func TestFakeErrors(t *testing.T) {
	ctx := context.Background()
	b := &sandboxtest.Backend{CreateErr: errors.New("nope"), PreflightErr: errors.New("down")}
	if b.Preflight(ctx) == nil {
		t.Fatal("preflight err")
	}
	if _, err := b.Create(ctx, sandbox.Spec{Owner: "o", Name: "n"}); err == nil || err.Error() != "nope" {
		t.Fatalf("create err: %v", err)
	}
	if _, err := sandboxtest.HostHandler(ctx, sandbox.ProcessSpec{}); !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("host handler empty: %v", err)
	}
	if _, err := sandboxtest.HostHandler(ctx, sandbox.ProcessSpec{Args: []string{"/no/such/bin"}}); err == nil {
		t.Fatal("missing binary must fail")
	}
	slow := &sandboxtest.Backend{Handler: func(ctx context.Context, _ sandbox.ProcessSpec) (sandbox.ExitStatus, error) {
		<-ctx.Done()
		return sandbox.ExitStatus{}, ctx.Err()
	}}
	sb, _ := slow.Create(ctx, sandbox.Spec{Owner: "o", Name: "slow"})
	pctx, cancel := context.WithCancel(ctx)
	p, _ := sb.Exec(pctx, sandbox.ProcessSpec{Args: []string{"x"}})
	wctx, wcancel := context.WithTimeout(ctx, 5*time.Millisecond)
	defer wcancel()
	if _, err := p.Wait(wctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("process wait timeout: %v", err)
	}
	cancel()
	if _, err := p.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled process: %v", err)
	}
	if !strings.Contains(sb.ID(), "slow") {
		t.Fatal(sb.ID())
	}
}
