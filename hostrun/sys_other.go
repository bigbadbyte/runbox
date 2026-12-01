//go:build !linux

package hostrun

import (
	"errors"
	"fmt"
	"os"
)

var errLinuxOnly = errors.New("hostrun needs Linux")

// HostSys is unavailable outside Linux.
type HostSys struct{}

var _ Sys = HostSys{}

// MountOverlay is unavailable outside Linux.
func (HostSys) MountOverlay(string, string, string, string) error { return errLinuxOnly }

// Unmount is unavailable outside Linux.
func (HostSys) Unmount(string) error { return errLinuxOnly }

// StartUnit is unavailable outside Linux.
func (HostSys) StartUnit(Unit) error { return errLinuxOnly }

// StopUnit is unavailable outside Linux.
func (HostSys) StopUnit(string) error { return errLinuxOnly }

// UnitActive is false outside Linux.
func (HostSys) UnitActive(string) bool { return false }

// Check fails outside Linux.
func (HostSys) Check() error { return errLinuxOnly }

// Helper is unavailable outside Linux.
func Helper([]string) int {
	fmt.Fprintln(os.Stderr, "host sandbox:", errLinuxOnly)
	return 70
}
