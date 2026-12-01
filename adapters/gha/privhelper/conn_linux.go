//go:build linux

package privhelper

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"

	"golang.org/x/sys/unix"
)

// maxMsg bounds one message (request or response).
const maxMsg = 1 << 20

// ErrClosed: the peer closed its end.
var ErrClosed = errors.New("privhelper: connection closed")

// Pair creates the socket pair: the parent keeps p, the child gets c (an
// inherited fd; close it in the parent once the child runs).
func Pair() (p, c *os.File, err error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	return NewFile(fds[0], "privhelper-parent"), NewFile(fds[1], "privhelper-child"), nil
}

// NewFile wraps a socket fd for the runtime poller (non-blocking), so
// Close and a blocked read on another goroutine are safe.
func NewFile(fd int, name string) *os.File {
	_ = unix.SetNonblock(fd, true)
	return os.NewFile(uintptr(fd), name)
}

// Conn is one end. Call is a locked round trip (the client side).
type Conn struct {
	f      *os.File
	mu     sync.Mutex
	closed atomic.Bool
}

// NewConn wraps an end of the pair.
func NewConn(f *os.File) *Conn { return &Conn{f: f} }

// Close closes the end.
func (c *Conn) Close() error {
	c.closed.Store(true)
	return c.f.Close()
}

// send writes one message, with f's fd when f is not nil.
func (c *Conn) send(b []byte, f *os.File) error {
	if len(b) > maxMsg {
		return errors.New("privhelper: message too large")
	}
	rc, err := c.f.SyscallConn()
	if err != nil {
		return err
	}
	var oob []byte
	if f != nil {
		oob = unix.UnixRights(int(f.Fd()))
	}
	var serr error
	if err := rc.Write(func(s uintptr) bool {
		serr = unix.Sendmsg(int(s), b, oob, nil, 0)
		return serr != unix.EAGAIN
	}); err != nil {
		return err
	}
	return serr
}

// recv reads one message and the fds passed with it.
func (c *Conn) recv() ([]byte, []int, error) {
	buf, oob := make([]byte, maxMsg), make([]byte, unix.CmsgSpace(4*8))
	rc, err := c.f.SyscallConn()
	var n, oobn, flags int
	var rerr error
	if err == nil {
		err = rc.Read(func(s uintptr) bool {
			n, oobn, flags, _, rerr = unix.Recvmsg(int(s), buf, oob, unix.MSG_CMSG_CLOEXEC)
			return rerr != unix.EAGAIN
		})
	}
	if err != nil && (c.closed.Load() || errors.Is(err, os.ErrClosed)) {
		return nil, nil, ErrClosed
	}
	if err != nil {
		return nil, nil, err
	}
	if rerr != nil {
		return nil, nil, rerr
	}
	fds := parseFds(oob[:oobn])
	if n == 0 && oobn == 0 {
		return nil, nil, ErrClosed
	}
	if flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 {
		closeFds(fds)
		return nil, nil, errors.New("privhelper: message truncated")
	}
	return buf[:n], fds, nil
}

func parseFds(oob []byte) []int {
	msgs, err := unix.ParseSocketControlMessage(oob)
	if err != nil {
		return nil
	}
	var out []int
	for _, m := range msgs {
		if fds, err := unix.ParseUnixRights(&m); err == nil {
			out = append(out, fds...)
		}
	}
	return out
}

func closeFds(fds []int) {
	for _, fd := range fds {
		_ = unix.Close(fd)
	}
}

// Call sends req and waits for the response; a response error is returned
// as an error.
func (c *Conn) Call(req Request) (Response, error) { return c.CallFile(req, nil) }

// CallFile is Call passing f's fd along (nil: none); the peer gets its own
// copy, the caller still closes f.
func (c *Conn) CallFile(req Request, f *os.File) (Response, error) {
	b, err := Encode(req)
	if err != nil {
		return Response{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.send(b, f); err != nil {
		return Response{}, fmt.Errorf("privhelper %s: %w", req.Op, err)
	}
	rb, fds, err := c.recv()
	closeFds(fds) // a response never carries any
	if err != nil {
		return Response{}, fmt.Errorf("privhelper %s: %w", req.Op, err)
	}
	var resp Response
	if err := decodeStrict(rb, &resp); err != nil {
		return Response{}, err
	}
	if resp.Err != "" {
		return resp, errors.New(resp.Err)
	}
	return resp, nil
}

// Recv reads one request (server side) and the first file passed with it
// (more are closed).
func (c *Conn) Recv() ([]byte, *os.File, error) {
	b, fds, err := c.recv()
	if err != nil || len(fds) == 0 {
		return b, nil, err
	}
	closeFds(fds[1:])
	return b, os.NewFile(uintptr(fds[0]), "privhelper-passed"), nil
}

// Reply writes one response (server side).
func (c *Conn) Reply(r Response) error {
	b, err := Encode(r)
	if err != nil {
		return err
	}
	return c.send(b, nil)
}
