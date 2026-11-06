//go:build !linux

package diskimg

import "errors"

var errUnsupported = errors.New("disk images are only supported on Linux")

func sysMountLoop(string, string, bool) error { return errUnsupported }
func sysUnmount(string) error                 { return errUnsupported }
func sysLoopDevOf(string) (string, error)     { return "", errUnsupported }
func sysRefreshCapacity(string) error         { return errUnsupported }
