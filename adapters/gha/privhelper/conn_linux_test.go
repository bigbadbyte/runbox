//go:build linux

package privhelper

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/bigbadbyte/runbox/adapters/gha/jobvol"
)

// serve starts Serve on a real pair and returns the client end.
func serve(t *testing.T, m *fakeManager) (*Conn, chan error) {
	t.Helper()
	p, c, err := Pair()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	srv := NewConn(p)
	go func() { done <- Serve(srv, pol, Doers{Vols: m, Disk: m}); _ = srv.Close() }()
	return NewConn(c), done
}

func TestRoundTrip(t *testing.T) {
	m := &fakeManager{}
	conn, done := serve(t, m)
	cl := Client{C: conn}
	if err := cl.Prepare(runner); err != nil {
		t.Fatal(err)
	}
	if dir, err := cl.Attach(runner, jobvol.KindRepo, []string{"o", "r"}, 99); err != nil || dir != "/b/o/r" {
		t.Fatalf("%q %v", dir, err)
	}
	if names, err := cl.Slots(); err != nil || !slices.Equal(names, []string{runner}) {
		t.Fatalf("%q %v", names, err)
	}
	if err := cl.Release(runner); err != nil {
		t.Fatal(err)
	}
	if err := cl.Prepare("../etc"); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("refusal: %v", err)
	}
	dc := DiskClient{C: conn}
	if err := dc.Prepare(runner); err != nil {
		t.Fatal(err)
	}
	if names, err := dc.Disks(); err != nil || !slices.Equal(names, []string{runner}) {
		t.Fatalf("%q %v", names, err)
	}
	if err := dc.Release(runner); err != nil {
		t.Fatal(err)
	}
	want := []string{"prepare " + runner, "attach " + runner + " repo o/r", "slots", "release " + runner,
		"prepare " + runner, "disks", "release " + runner}
	_ = conn.Close()
	if err := <-done; err != nil {
		t.Fatal("serve after close:", err)
	}
	// after Serve returned: the race detector can't see the socket's ordering
	if !slices.Equal(m.calls, want) {
		t.Fatalf("%q", m.calls)
	}
}

// Raw datagrams: trailing data is refused, a passed fd is closed after the
// request (Serve), an
// oversized message is not sent.
func TestRawMessages(t *testing.T) {
	p, c, err := Pair()
	if err != nil {
		t.Fatal(err)
	}
	srv, cli := NewConn(p), NewConn(c)
	defer srv.Close()
	defer cli.Close()
	go func() { _ = Serve(srv, pol, Doers{Vols: &fakeManager{}}) }()

	if err := cli.send([]byte(`{"op":"jobvol.slots"} {"op":"x"}`), nil); err != nil {
		t.Fatal(err)
	}
	b, _, err := cli.recv()
	if err != nil || !strings.Contains(string(b), "trailing") {
		t.Fatalf("%s %v", b, err)
	}

	r, w, _ := os.Pipe()
	defer r.Close()
	sendWithFd(t, c, []byte(`{"op":"jobvol.slots"}`), int(w.Fd()))
	_ = w.Close()
	if _, _, err := cli.recv(); err != nil {
		t.Fatal(err)
	}
	// the helper's copy of w is closed, so r reaches EOF
	if n, err := r.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Fatalf("passed fd kept open: %d %v", n, err)
	}

	if err := cli.send(make([]byte, maxMsg+1), nil); err == nil {
		t.Fatal("oversized message sent")
	}
	if _, err := cli.Call(Request{Op: OpSlots}); err != nil {
		t.Fatal(err)
	}
}

func sendWithFd(t *testing.T, f *os.File, b []byte, fd int) {
	t.Helper()
	rc, err := f.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var serr error
	if err := rc.Write(func(s uintptr) bool {
		serr = unix.Sendmsg(int(s), b, unix.UnixRights(fd), nil, 0)
		return serr != unix.EAGAIN
	}); err != nil || serr != nil {
		t.Fatal(err, serr)
	}
}

func TestClosedConn(t *testing.T) {
	p, c, err := Pair()
	if err != nil {
		t.Fatal(err)
	}
	cli := NewConn(c)
	_ = p.Close()
	if _, err := cli.Call(Request{Op: OpSlots}); err == nil {
		t.Fatal("call on a closed pair")
	}
	_ = cli.Close()
	if _, _, err := cli.Recv(); !errors.Is(err, ErrClosed) {
		t.Fatalf("recv after own close: %v", err)
	}
	if err := cli.Reply(Response{}); err == nil {
		t.Fatal("reply after own close")
	}
}

func TestCallBadResponse(t *testing.T) {
	p, c, err := Pair()
	if err != nil {
		t.Fatal(err)
	}
	srv, cli := NewConn(p), NewConn(c)
	defer srv.Close()
	defer cli.Close()
	go func() {
		_, _, _ = srv.Recv()
		_ = srv.send([]byte(`{"err":"x","extra":1}`), nil)
		_ = srv.Close()
	}()
	if _, err := cli.Call(Request{Op: OpSlots}); err == nil {
		t.Fatal("unknown response field accepted")
	}
	if _, err := cli.Call(Request{Op: OpSlots}); err == nil {
		t.Fatal("call after peer close")
	}
}

// The image stream crosses the real pair as a passed fd.
func TestHostRoundTrip(t *testing.T) {
	p, c, err := Pair()
	if err != nil {
		t.Fatal(err)
	}
	srv, cli := NewConn(p), NewConn(c)
	defer cli.Close()
	root := &fakeRoot{data: []byte("ID=x\n")}
	done := make(chan error, 1)
	go func() { done <- Serve(srv, hostPol, Doers{Host: root}); _ = srv.Close() }()
	checkHostClient(t, HostClient{C: cli, Dir: t.TempDir()}, root)
	_ = cli.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Only one passed fd is kept; extra ones are closed.
func TestRecvExtraFds(t *testing.T) {
	p, c, err := Pair()
	if err != nil {
		t.Fatal(err)
	}
	srv := NewConn(p)
	defer srv.Close()
	defer c.Close()
	r1, w1, _ := os.Pipe()
	r2, w2, _ := os.Pipe()
	defer r1.Close()
	defer r2.Close()
	rc, _ := c.SyscallConn()
	_ = rc.Write(func(s uintptr) bool {
		_ = unix.Sendmsg(int(s), []byte(`{}`), unix.UnixRights(int(w1.Fd()), int(w2.Fd())), nil, 0)
		return true
	})
	_, _ = w1.Close(), w2.Close()
	_, f, err := srv.Recv()
	if err != nil || f == nil {
		t.Fatal(f, err)
	}
	if n, err := r2.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Fatalf("extra fd kept open: %d %v", n, err)
	}
	_ = f.Close()
	if n, err := r1.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Fatalf("first fd: %d %v", n, err)
	}
}
