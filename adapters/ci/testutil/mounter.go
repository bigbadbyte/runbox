package testutil

import (
	"fmt"
	"sync"
)

// FakeMounter is a jobvol.Mounter that records calls ("shared <dir>",
// "attach <src> <dst> <pid> ro=<b> noexec=<b>", "detach <dst>"). Fail
// injects an error per op ("shared", "attach", "detach").
type FakeMounter struct {
	mu    sync.Mutex
	calls []string
	Fail  map[string]error
}

func (m *FakeMounter) record(op, call string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, call)
	return m.Fail[op]
}

// Calls returns the recorded calls in order.
func (m *FakeMounter) Calls() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.calls...)
}

// EnsureShared records "shared <dir>".
func (m *FakeMounter) EnsureShared(dir string) error { return m.record("shared", "shared "+dir) }

// AttachIDMapped records the attach.
func (m *FakeMounter) AttachIDMapped(src, dst string, pid int, ro, noexec bool) error {
	return m.record("attach", fmt.Sprintf("attach %s %s %d ro=%t noexec=%t", src, dst, pid, ro, noexec))
}

// Detach records "detach <dst>".
func (m *FakeMounter) Detach(dst string) error { return m.record("detach", "detach "+dst) }
