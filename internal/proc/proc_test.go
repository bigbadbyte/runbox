package proc

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestExitCode(t *testing.T) {
	if st, err := ExitCode(nil); err != nil || st.Code != 0 {
		t.Fatal(st, err)
	}
	if st, err := ExitCode(errors.New("x")); err == nil || st.Code != -1 {
		t.Fatal(st, err)
	}
	err := exec.Command("sh", "-c", "exit 7").Run()
	if st, e := ExitCode(err); e != nil || st.Code != 7 {
		t.Fatal(st, e)
	}
}

func TestStartWaitSignal(t *testing.T) {
	called := make(chan struct{})
	p, err := Start(exec.Command("sh", "-c", "exit 3"), func(*Process) { close(called) })
	if err != nil {
		t.Fatal(err)
	}
	if st, err := p.Wait(context.Background()); err != nil || st.Code != 3 {
		t.Fatalf("wait: %v %v", st, err)
	}
	<-called
	<-p.Done()
	if err := p.Signal(syscall.SIGTERM); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("signal after exit: %v", err)
	}
	if _, err := Start(exec.Command(filepath.Join(t.TempDir(), "missing")), nil); err == nil {
		t.Fatal("start of a missing binary must fail")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (&Process{done: make(chan struct{})}).Wait(ctx); err == nil {
		t.Fatal("cancelled wait must fail")
	}
}

func TestTerminateEscalates(t *testing.T) {
	var g Group
	stubborn, err := g.Start(exec.Command("sh", "-c", "trap '' TERM; exec sleep 30"))
	if err != nil {
		t.Fatal(err)
	}
	polite, err := g.Start(exec.Command("sleep", "30"))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond) // let the trap install
	if n := len(g.Running()); n != 2 {
		t.Fatalf("running %d", n)
	}
	start := time.Now()
	Terminate(context.Background(), g.Running(), 100*time.Millisecond)
	if time.Since(start) > 5*time.Second {
		t.Fatal("terminate did not kill")
	}
	for _, p := range []*Process{stubborn, polite} {
		if st, _ := p.Wait(context.Background()); st.Code == 0 {
			t.Fatalf("killed process reported %v", st)
		}
	}
	deadline := time.Now().Add(time.Second)
	for len(g.Running()) != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if n := len(g.Running()); n != 0 {
		t.Fatalf("exited processes still tracked: %d", n)
	}
}

func TestTerminateHonoursContext(t *testing.T) {
	var g Group
	if _, err := g.Start(exec.Command("sh", "-c", "trap '' TERM; exec sleep 30")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	Terminate(ctx, g.Running(), time.Hour)
	if time.Since(start) > 5*time.Second {
		t.Fatal("cancelled context must kill at once")
	}
}

func TestGroupStartError(t *testing.T) {
	var g Group
	if _, err := g.Start(exec.Command(filepath.Join(t.TempDir(), "missing"))); err == nil {
		t.Fatal("start error must surface")
	}
	if len(g.Running()) != 0 {
		t.Fatal("failed start must not be tracked")
	}
}
