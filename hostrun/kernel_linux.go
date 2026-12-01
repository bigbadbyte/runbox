package hostrun

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

// Syscall numbers the syscall package lacks. open_tree, move_mount and
// mount_setattr are in the unified table (the same on every arch); setns
// is per arch (sysSetns, sysnum_*.go).
const (
	sysOpenTree     = 428
	sysMoveMount    = 429
	sysMountSetattr = 442
)

// Flags of those syscalls (linux/mount.h, fcntl.h).
const (
	openTreeClone       = 0x1
	atEmptyPath         = 0x1000
	atFDCWD             = -100
	moveMountFEmptyPath = 0x4
	mountAttrIdmap      = 0x00100000
)

// mountAttr is struct mount_attr.
type mountAttr struct {
	attrSet, attrClr, propagation, usernsFD uint64
}

// hk is the helper's kernel and process side; tests replace it.
var hk = struct {
	setns        func(fd int, nstype int) error
	idmapLower   func(lower string, usernsFD int, target string) error
	mount        func(source, target, fstype string, flags uintptr, data string) error
	run          func(name string, args ...string) ([]byte, error)
	executable   func() (string, error)
	start        func(c *exec.Cmd) error
	enter        func(s []byte) error // rootplan.Enter of the decoded spec
	lockOSThread func()
	args         func() []string
}{
	args:         func() []string { return os.Args },
	setns:        setns,
	idmapLower:   idmapLower,
	mount:        syscall.Mount,
	run:          func(name string, args ...string) ([]byte, error) { return exec.Command(name, args...).CombinedOutput() },
	executable:   os.Executable,
	start:        func(c *exec.Cmd) error { return c.Start() },
	enter:        enterSpec,
	lockOSThread: lockOSThread,
}

func setns(fd, nstype int) error {
	if sysSetns < 0 {
		return errors.New("setns: unsupported architecture")
	}
	if _, _, e := syscall.Syscall(uintptr(sysSetns), uintptr(fd), uintptr(nstype), 0); e != 0 {
		return e
	}
	return nil
}

// idmapLower clones the mount at lower, ID-maps it to the user namespace
// usernsFD and attaches it at target.
func idmapLower(lower string, usernsFD int, target string) error {
	p, err := syscall.BytePtrFromString(lower)
	if err != nil {
		return err
	}
	fd, _, e := syscall.Syscall(sysOpenTree, uintptr(atFDCWD&0xffffffff), uintptr(unsafe.Pointer(p)), openTreeClone|syscall.O_CLOEXEC)
	if e != 0 {
		return &os.PathError{Op: "open_tree", Path: lower, Err: e}
	}
	tree := int(fd)
	defer syscall.Close(tree)
	empty, _ := syscall.BytePtrFromString("")
	attr := mountAttr{attrSet: mountAttrIdmap, usernsFD: uint64(usernsFD)}
	if _, _, e := syscall.Syscall6(sysMountSetattr, uintptr(tree), uintptr(unsafe.Pointer(empty)), atEmptyPath,
		uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0); e != 0 {
		return &os.PathError{Op: "mount_setattr", Path: lower, Err: e}
	}
	t, err := syscall.BytePtrFromString(target)
	if err != nil {
		return err
	}
	if _, _, e := syscall.Syscall6(sysMoveMount, uintptr(tree), uintptr(unsafe.Pointer(empty)), uintptr(atFDCWD&0xffffffff),
		uintptr(unsafe.Pointer(t)), moveMountFEmptyPath, 0); e != 0 {
		return &os.PathError{Op: "move_mount", Path: target, Err: e}
	}
	return nil
}
