// Package uidslots gives each tenant its own range of host user ids
// (property tenant_uid_isolation, RFC 056). With a user namespace, root
// inside a sandbox is an ordinary uid on the host; when every tenant has a
// different range, one tenant's files are foreign to another tenant's
// processes, even if a mount leaks across.
//
// The ranges are a fixed Block: Slots ranges of Size ids from Base, reserved
// for Block.Owner in /etc/subuid and /etc/subgid so that useradd, sysbox
// and rootless Docker never hand them out (Check verifies this at
// preflight). A tenant claims a slot with an O_EXCL file under the
// allocator's directory; the claim survives restarts and stays until
// Release, because the tenant's data stays owned by its range.
//
// Ported from gha-scaleset internal/runtime/host/userns.go (GHA-026).
package uidslots

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
)

// Block is the reserved id block.
type Block struct {
	Owner string // /etc/subuid owner of the block
	Base  uint32 // first host id
	Size  uint32 // ids per slot
	Slots int    // number of slots
}

// DefaultBlock lies in what systemd documents as unused
// (0x70000000-0x7FFDFFFF), after gha-scaleset's gha-host-runners block
// (0x70000000, 64 × 65536) and far from sysbox (165536+).
var DefaultBlock = Block{Owner: "wisp-sandbox", Base: 0x71000000, Size: 65536, Slots: 64}

// maxID keeps the block below 2^31 (no signedness trouble in tools).
const maxID = 1 << 31

func (b Block) end() uint64 { return uint64(b.Base) + uint64(b.Size)*uint64(b.Slots) }

// Line is the /etc/subuid and /etc/subgid entry reserving the block.
func (b Block) Line() string {
	return fmt.Sprintf("%s:%d:%d", b.Owner, b.Base, uint64(b.Size)*uint64(b.Slots))
}

// Validate checks the block's shape: an owner, positive sizes and an end
// below 2^31. Check adds the host rules (above ordinary users' ids,
// reserved in subuid/subgid).
func (b Block) Validate() error {
	switch {
	case b.Owner == "" || strings.ContainsAny(b.Owner, ":\n"):
		return fmt.Errorf("uid block owner %q: want a name without ':'", b.Owner)
	case b.Size == 0 || b.Slots <= 0:
		return errors.New("uid block: size and slots must be positive")
	case b.end() > maxID:
		return fmt.Errorf("uid block %d+%d×%d: ends above 2^31", b.Base, b.Slots, b.Size)
	}
	return nil
}

// Range is one tenant's host id range (uids and gids alike).
type Range struct {
	Base uint32
	Size uint32
}

// Mappings is the user-namespace mapping of r: container ids 0..Size-1.
func (r Range) Mappings() []sandbox.IDMapping {
	return []sandbox.IDMapping{{ContainerID: 0, HostID: r.Base, Size: r.Size}}
}

// Contains reports whether host id id is in r.
func (r Range) Contains(id uint32) bool {
	return id >= r.Base && uint64(id) < uint64(r.Base)+uint64(r.Size)
}

// Allocator claims slots of Block for owners, with claim files under Dir.
type Allocator struct {
	block    Block
	dir      string
	subidDir string
}

// New returns an allocator for b with its claim files under dir (created
// 0700 on first claim). subidDir is where subuid/subgid live; "" = /etc.
func New(b Block, dir, subidDir string) (*Allocator, error) {
	if err := b.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", sandbox.ErrInvalidSpec, err)
	}
	if dir == "" || !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("%w: uid slots dir %q must be absolute", sandbox.ErrInvalidSpec, dir)
	}
	if subidDir == "" {
		subidDir = "/etc"
	}
	return &Allocator{block: b, dir: filepath.Clean(dir), subidDir: subidDir}, nil
}

// Block is the allocator's block.
func (a *Allocator) Block() Block { return a.block }

func (a *Allocator) slotFile(i int) string { return filepath.Join(a.dir, strconv.Itoa(i)) }

func (a *Allocator) rangeOf(i int) Range {
	return Range{Base: a.block.Base + uint32(i)*a.block.Size, Size: a.block.Size}
}

func checkOwner(owner string) error {
	if owner == "" || strings.ContainsAny(owner, "\n\x00") {
		return fmt.Errorf("%w: uid slot owner %q", sandbox.ErrInvalidSpec, owner)
	}
	return nil
}

// Claim gives owner its range: the one it holds, else the first free slot.
// Claims are serialized across processes (flock) and written with O_EXCL,
// so two owners never share a range.
func (a *Allocator) Claim(owner string) (Range, error) {
	if err := checkOwner(owner); err != nil {
		return Range{}, err
	}
	unlock, err := a.lock()
	if err != nil {
		return Range{}, err
	}
	defer unlock()
	if i, ok := a.slotOf(owner); ok {
		return a.rangeOf(i), nil
	}
	for i := 0; i < a.block.Slots; i++ {
		ok, err := a.claimSlot(i, owner)
		if err != nil {
			return Range{}, err
		}
		if ok {
			return a.rangeOf(i), nil
		}
	}
	return Range{}, fmt.Errorf("uid slots: all %d ranges in use", a.block.Slots)
}

// Lookup returns owner's range without claiming one.
func (a *Allocator) Lookup(owner string) (Range, bool) {
	if i, ok := a.slotOf(owner); ok {
		return a.rangeOf(i), true
	}
	return Range{}, false
}

// Release frees owner's slot, if it holds one. The caller first makes sure
// nothing on disk is still owned by the range: the next owner inherits it.
func (a *Allocator) Release(owner string) error {
	unlock, err := a.lock()
	if err != nil {
		return err
	}
	defer unlock()
	if i, ok := a.slotOf(owner); ok {
		return os.Remove(a.slotFile(i))
	}
	return nil
}

// Prune frees every slot whose owner gone reports as gone (an owner
// removed without Release, e.g. after a crash). An empty claim counts as
// gone.
func (a *Allocator) Prune(gone func(owner string) bool) error {
	unlock, err := a.lock()
	if err != nil {
		return err
	}
	defer unlock()
	for i := 0; i < a.block.Slots; i++ {
		b, err := os.ReadFile(a.slotFile(i))
		if err != nil {
			continue
		}
		if owner := strings.TrimSuffix(string(b), "\n"); owner == "" || gone(owner) {
			if err := os.Remove(a.slotFile(i)); err != nil {
				return fmt.Errorf("uid slots: %w", err)
			}
		}
	}
	return nil
}

// lock takes the allocator's flock (across goroutines and processes).
func (a *Allocator) lock() (func(), error) {
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		return nil, fmt.Errorf("uid slots: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(a.dir, ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("uid slots: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("uid slots: %w", err)
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}

// openFile is os.OpenFile; a variable so tests can make writes fail.
var openFile = os.OpenFile

// claimSlot claims slot i for owner (false: taken). Called under lock.
func (a *Allocator) claimSlot(i int, owner string) (bool, error) {
	f, err := openFile(a.slotFile(i), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("uid slots: %w", err)
	}
	_, werr := f.WriteString(owner + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(a.slotFile(i))
		return false, fmt.Errorf("uid slots: %w", werr)
	}
	return true, nil
}

// slotOf is the slot owner holds, if any.
func (a *Allocator) slotOf(owner string) (int, bool) {
	for i := 0; i < a.block.Slots; i++ {
		if b, err := os.ReadFile(a.slotFile(i)); err == nil && strings.TrimSuffix(string(b), "\n") == owner {
			return i, true
		}
	}
	return 0, false
}
