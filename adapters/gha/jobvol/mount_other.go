//go:build !linux

package jobvol

import "errors"

// ErrUnsupported: per-job volumes need Linux.
var ErrUnsupported = errors.New("per-job volumes need Linux")

// HostMounter implements Mounter (Linux only).
type HostMounter struct{}

// EnsureShared implements Mounter.
func (HostMounter) EnsureShared(string) error { return ErrUnsupported }

// AttachIDMapped implements Mounter.
func (HostMounter) AttachIDMapped(string, string, int, bool, bool) error { return ErrUnsupported }

// Detach implements Mounter.
func (HostMounter) Detach(string) error { return ErrUnsupported }
