package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
)

// IOLimitsAt is the path whose disk runner IO limits apply to: Docker's
// root, where runner data lives without a disk cap (gha-scaleset
// runnerSpec).
const IOLimitsAt = "/var/lib/docker"

// SysDevBlock and SysClassBlock are where IODevice resolves partitions to
// their disk.
var (
	SysDevBlock   = "/sys/dev/block"
	SysClassBlock = "/sys/class/block"
)

// IOLimits are runner.resources.max.io* on device dev (MB/s -> bytes/s).
func IOLimits(m config.ResourceMax, dev string) sandbox.IOLimits {
	return sandbox.IOLimits{
		Device:  dev,
		ReadBps: uint64(m.IOReadMBps) << 20, WriteBps: uint64(m.IOWriteMBps) << 20,
		ReadIOPS: uint64(m.IOReadIOPS), WriteIOPS: uint64(m.IOWriteIOPS),
	}
}

// IOLimited reports whether runner.resources.max sets an IO limit.
func IOLimited(m config.ResourceMax) bool {
	return IOLimits(m, "").Set()
}

// IODevice returns "major:minor" of the whole disk holding path (cgroup
// io.max works on whole devices, not partitions; gha-scaleset ioDevice).
func IODevice(path string) (string, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return "", fmt.Errorf("find the disk of %s: %w", path, err)
	}
	majmin := fmt.Sprintf("%d:%d", unix.Major(uint64(st.Dev)), unix.Minor(uint64(st.Dev))) //nolint:unconvert // int on some platforms
	if _, err := os.Stat(filepath.Join(SysDevBlock, majmin, "partition")); err != nil {
		return majmin, nil
	}
	link, err := os.Readlink(filepath.Join(SysDevBlock, majmin))
	if err != nil {
		return majmin, nil
	}
	b, err := os.ReadFile(filepath.Join(SysClassBlock, filepath.Base(filepath.Dir(link)), "dev"))
	if err != nil {
		return majmin, nil
	}
	return strings.TrimSpace(string(b)), nil
}
