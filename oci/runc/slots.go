package runc

import (
	"fmt"
	"os"
	"slices"
	"syscall"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/uidslots"
)

// Seams for the ownership changes, which need root.
var (
	lchown = os.Lchown
	chmod  = os.Chmod
)

// slotKey is the tenant s belongs to (Config.SlotKey, default the owner).
func (b *Backend) slotKey(s sandbox.Spec) string {
	if b.cfg.SlotKey != nil {
		return b.cfg.SlotKey(s)
	}
	return s.Owner
}

// tenantIDs applies Config.UIDSlots to s: the tenant's claimed range becomes
// the uid and gid map, and each writable mount source is given to the range
// (root inside, mode 0700) so other tenants' uids cannot read it. A spec
// with its own map must name exactly that range; a source owned by another
// slot of the block is refused (it is another tenant's data).
func (b *Backend) tenantIDs(s sandbox.Spec) (sandbox.Spec, error) {
	a := b.cfg.UIDSlots
	if a == nil {
		return s, nil
	}
	key := b.slotKey(s)
	r, err := a.Claim(key)
	if err != nil {
		return s, err
	}
	m := r.Mappings()
	for _, own := range [][]sandbox.IDMapping{s.UIDMap, s.GIDMap} {
		if own != nil && !slices.Equal(own, m) {
			return s, fmt.Errorf("%w: id map differs from tenant %s's uid slot %d+%d", sandbox.ErrInvalidSpec, key, r.Base, r.Size)
		}
	}
	s.UIDMap, s.GIDMap = m, m
	for _, mt := range s.Mounts {
		if !mt.ReadOnly {
			if err := giveTo(mt.Source, r, a.Block()); err != nil {
				return s, err
			}
		}
	}
	return s, nil
}

// giveTo makes dir owned by r's root with mode 0700, unless another slot of
// the block owns it. It does not follow a symlink and does not recurse:
// what the tenant writes inside is its own already.
func giveTo(dir string, r uidslots.Range, blk uidslots.Block) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("%w: mount source: %w", sandbox.ErrInvalidSpec, err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || !ok {
		return fmt.Errorf("%w: writable mount source %s is not a directory", sandbox.ErrInvalidSpec, dir)
	}
	whole := uidslots.Range{Base: blk.Base, Size: blk.Size * uint32(blk.Slots)}
	if whole.Contains(st.Uid) && !r.Contains(st.Uid) {
		return fmt.Errorf("%w: %s belongs to another tenant's uid slot (uid %d)", sandbox.ErrForeign, dir, st.Uid)
	}
	if st.Uid != r.Base || st.Gid != r.Base {
		if err := lchown(dir, int(r.Base), int(r.Base)); err != nil {
			return fmt.Errorf("uid slots: chown %s: %w", dir, err)
		}
	}
	if fi.Mode().Perm() != 0o700 {
		if err := chmod(dir, 0o700); err != nil {
			return fmt.Errorf("uid slots: chmod %s: %w", dir, err)
		}
	}
	return nil
}
