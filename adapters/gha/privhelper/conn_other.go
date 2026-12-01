//go:build !linux

package privhelper

import (
	"errors"
	"os"
)

// ErrClosed: the peer closed its end.
var ErrClosed = errors.New("privhelper: connection closed")

var errUnsupported = errors.New("privhelper needs Linux")

// Pair needs Linux.
func Pair() (p, c *os.File, err error) { return nil, nil, errUnsupported }

// NewFile wraps fd.
func NewFile(fd int, name string) *os.File { return os.NewFile(uintptr(fd), name) }

// Conn is one end (Linux only).
type Conn struct{}

// NewConn wraps an end of the pair.
func NewConn(*os.File) *Conn { return &Conn{} }

// Close implements io.Closer.
func (*Conn) Close() error { return nil }

// Call needs Linux.
func (*Conn) Call(Request) (Response, error) { return Response{}, errUnsupported }

// CallFile needs Linux.
func (*Conn) CallFile(Request, *os.File) (Response, error) { return Response{}, errUnsupported }

// Recv needs Linux.
func (*Conn) Recv() ([]byte, *os.File, error) { return nil, nil, errUnsupported }

// Reply needs Linux.
func (*Conn) Reply(Response) error { return errUnsupported }
