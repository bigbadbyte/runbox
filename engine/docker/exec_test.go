package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

func onExec(e *fakeEngine, exit int, running bool) {
	e.onJSON("POST /containers/n/exec", container.ExecCreateResponse{ID: "ex1"})
	e.onJSON("GET /exec/ex1/json", container.ExecInspect{ExecID: "ex1", ExitCode: exit, Running: running})
}

func TestExecSplitsOutput(t *testing.T) {
	e, d := newFakeEngine(t)
	onExec(e, 3, false)
	e.onHijack("POST /exec/ex1/start", func(_ net.Conn, rw *bufio.ReadWriter) {
		frames(rw, "out", "err")
		_ = rw.Flush()
	})
	var out, errb bytes.Buffer
	p, err := d.Exec(bg, "n", engine.ExecSpec{Args: []string{"sh", "-c", "x"}, Env: []string{"A=1"}, Stdout: &out, Stderr: &errb})
	if err != nil {
		t.Fatal(err)
	}
	st, err := p.Wait(bg)
	if err != nil || st.Code != 3 || out.String() != "out" || errb.String() != "err" {
		t.Fatalf("%+v %v %q %q", st, err, out.String(), errb.String())
	}
	checkExecOptions(t, e)
	if err := p.Signal(syscall.SIGTERM); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("signal after exit: %v", err)
	}
}

// The exec runs as the container's user, unprivileged, without stdin.
func checkExecOptions(t *testing.T, e *fakeEngine) {
	t.Helper()
	var opts container.ExecOptions
	_ = json.Unmarshal([]byte(e.body("POST /containers/n/exec")), &opts)
	if opts.Privileged || opts.User != "" || opts.AttachStdin || !opts.AttachStdout || opts.Env[0] != "A=1" || opts.Cmd[0] != "sh" {
		t.Fatalf("exec options: %+v", opts)
	}
}

func TestExecStdin(t *testing.T) {
	e, d := newFakeEngine(t)
	onExec(e, 0, false)
	e.onHijack("POST /exec/ex1/start", func(conn net.Conn, rw *bufio.ReadWriter) {
		in, _ := io.ReadAll(rw) // until the client half-closes
		frames(rw, strings.ToUpper(string(in)), "")
		_ = rw.Flush()
	})
	var out bytes.Buffer
	p, err := d.Exec(bg, "n", engine.ExecSpec{Args: []string{"tr"}, Stdin: strings.NewReader("hi"), Stdout: &out, Stderr: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if st, err := p.Wait(bg); err != nil || st.Code != 0 || out.String() != "HI" {
		t.Fatalf("%+v %v %q", st, err, out.String())
	}
	var opts container.ExecOptions
	_ = json.Unmarshal([]byte(e.body("POST /containers/n/exec")), &opts)
	if !opts.AttachStdin {
		t.Fatal("stdin not attached")
	}
}

// A process still running cannot be signalled; cancelling the context
// ends the stream, and Wait reports the cut stream.
func TestExecCancelAndSignal(t *testing.T) {
	e, d := newFakeEngine(t)
	onExec(e, 0, true)
	release := make(chan struct{})
	e.onHijack("POST /exec/ex1/start", func(conn net.Conn, _ *bufio.ReadWriter) {
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	})
	defer close(release)
	ctx, cancel := context.WithCancel(bg)
	p, err := d.Exec(ctx, "n", engine.ExecSpec{Args: []string{"sleep"}, Stdout: io.Discard, Stderr: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Signal(syscall.SIGTERM); !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatalf("signal: %v", err)
	}
	short, stop := context.WithTimeout(bg, 20*time.Millisecond)
	defer stop()
	if _, err := p.Wait(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait before exit: %v", err)
	}
	cancel()
	if st, err := p.Wait(bg); err == nil || st.Code != -1 || !strings.Contains(err.Error(), "ended early") {
		t.Fatalf("cut stream: %+v %v", st, err)
	}
}

func TestExecFailures(t *testing.T) {
	e, d := newFakeEngine(t)
	spec := engine.ExecSpec{Args: []string{"true"}, Stdout: io.Discard, Stderr: io.Discard}
	if _, err := d.Exec(bg, "gone", spec); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("missing container: %v", err)
	}
	e.onJSON("POST /containers/n/exec", container.ExecCreateResponse{ID: "ex1"})
	e.onStatus("POST /exec/ex1/start", http.StatusInternalServerError)
	if _, err := d.Exec(bg, "n", spec); err == nil || !strings.Contains(err.Error(), "attach") {
		t.Fatalf("attach failure: %v", err)
	}
	e.onHijack("POST /exec/ex1/start", func(net.Conn, *bufio.ReadWriter) {})
	p, err := d.Exec(bg, "n", spec)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := p.Wait(bg); err == nil || st.Code != -1 { // no GET /exec/ex1/json route
		t.Fatalf("inspect failure: %+v %v", st, err)
	}
}
