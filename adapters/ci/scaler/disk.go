package scaler

import (
	"strings"
)

// prepareDisk creates and mounts the runner's capped disk before its
// sandbox exists (gha-scaleset prepareSpec; the spec binds its dirs).
func (s *Scaler) prepareDisk(name string) error {
	if s.o.Disk == nil {
		return nil
	}
	return s.o.Disk.Prepare(name)
}

// releaseDisk unmounts and deletes the runner's disk (it is gone).
func (s *Scaler) releaseDisk(name string) {
	if s.o.Disk == nil {
		return
	}
	if err := s.o.Disk.Release(name); err != nil {
		s.log.Warn("release runner disk image failed", "runner", name, "err", err)
	}
}

// cleanupStaleDisks releases the disks of runners this scaler does not
// know (left by a crash), with this scaler's prefix only. Holds s.mu.
func (s *Scaler) cleanupStaleDisksLocked() {
	if s.o.Disk == nil {
		return
	}
	names, err := s.o.Disk.Disks()
	if err != nil {
		s.log.Warn("list runner disk images", "err", err)
		return
	}
	for _, n := range names {
		if strings.HasPrefix(n, s.o.NamePrefix) && s.runners[n] == nil {
			s.releaseDisk(n)
			s.log.Info("released stale runner disk image", "runner", n)
		}
	}
}
