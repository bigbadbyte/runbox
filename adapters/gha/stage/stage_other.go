//go:build !linux

package stage

// Host stages volumes on the host (Linux only).
type Host struct{ Dir string }

// Stage implements Stager.
func (Host) Stage(string, string, Flags) (string, error) { return "", ErrUnsupported }

// Unstage removes every staging mount of key.
func (Host) Unstage(string) error { return ErrUnsupported }

// Checker is the unprivileged side (Linux only).
type Checker struct{ Dir string }

// Stage implements Stager.
func (Checker) Stage(string, string, Flags) (string, error) { return "", ErrUnsupported }

// IsMountPoint reports whether p is a mount point (Linux only).
func IsMountPoint(string) bool { return false }
