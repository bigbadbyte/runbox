//go:build linux

package diskimg

import (
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// Loop mounts are done with syscalls, not mount(8): util-linux treats a
// non-root uid as a "user mount" and refuses loop setup even with
// CAP_SYS_ADMIN, which is exactly the dropped daemon (rfc GHA-009).
// Needs CAP_SYS_ADMIN (mount, LOOP_*) and access to /dev/loop* (root:disk
// 0660: CAP_DAC_OVERRIDE).

func sysMountLoop(file, dir string, noexec bool) error {
	ctl, err := os.OpenFile("/dev/loop-control", os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open /dev/loop-control: %w", err)
	}
	defer ctl.Close()
	img, err := os.OpenFile(file, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer img.Close()
	for attempt := 0; attempt < 5; attempt++ {
		n, err := unix.IoctlRetInt(int(ctl.Fd()), unix.LOOP_CTL_GET_FREE)
		if err != nil {
			return fmt.Errorf("get free loop device: %w", err)
		}
		dev := fmt.Sprintf("/dev/loop%d", n)
		lf, err := os.OpenFile(dev, os.O_RDWR, 0)
		if err != nil {
			return fmt.Errorf("open %s: %w", dev, err)
		}
		cfg := unix.LoopConfig{Fd: uint32(img.Fd())}
		cfg.Info.Flags = unix.LO_FLAGS_AUTOCLEAR // detached when unmounted
		copy(cfg.Info.File_name[:], file)
		err = unix.IoctlLoopConfigure(int(lf.Fd()), &cfg)
		if err == unix.EBUSY {
			lf.Close()
			continue // raced with another user of that device
		}
		if err != nil {
			lf.Close()
			return fmt.Errorf("configure %s: %w", dev, err)
		}
		flags := uintptr(unix.MS_NODEV | unix.MS_NOSUID)
		if noexec {
			flags |= unix.MS_NOEXEC
		}
		err = unix.Mount(dev, dir, "ext4", flags, "")
		lf.Close() // autoclear: the mount keeps the device bound
		if err != nil {
			return fmt.Errorf("mount %s on %s: %w", dev, dir, err)
		}
		return nil
	}
	return fmt.Errorf("no free loop device for %s", file)
}

func sysUnmount(dir string) error {
	if err := unix.Unmount(dir, 0); err != nil {
		if err2 := unix.Unmount(dir, unix.MNT_DETACH); err2 != nil {
			return fmt.Errorf("unmount %s: %w", dir, err)
		}
	}
	return nil
}

// sysLoopDevOf finds the loop device mounted on dir (from mountinfo).
func sysLoopDevOf(dir string) (string, error) {
	b, err := os.ReadFile(mountsFile)
	if err != nil {
		return "", err
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) > 4 && f[4] == dir {
			for i, x := range f {
				if x == "-" && i+2 < len(f) && strings.HasPrefix(f[i+2], "/dev/loop") {
					return f[i+2], nil
				}
			}
		}
	}
	return "", fmt.Errorf("no loop device mounted on %s", dir)
}

// sysRefreshCapacity tells the loop device the backing file grew.
func sysRefreshCapacity(dev string) error {
	f, err := os.OpenFile(dev, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	_, _, e := unix.Syscall(unix.SYS_IOCTL, f.Fd(), unix.LOOP_SET_CAPACITY, 0)
	if e != 0 {
		return e
	}
	return nil
}
