package main

import (
	"os"
	"path/filepath"
	"syscall"

	"github.com/bigbadbyte/runbox/adapters/gha/privdrop"
)

// unreachableFor is the first directory on the way to path (or path) the
// user can't traverse/execute, "" if none or the user is unknown
// (gha-scaleset rootphase.go): the child re-executes this binary as the
// user, which fails without a clear error from a root-only home.
func unreachableFor(path, user string) string {
	uid, gid, groups, err := privdrop.Target(user)
	if err != nil {
		return ""
	}
	who := accessor{uid: uid, groups: map[uint32]bool{gid: true}}
	for _, g := range groups {
		who.groups[g] = true
	}
	var chain []string
	for d := filepath.Dir(path); ; d = filepath.Dir(d) {
		chain = append([]string{d}, chain...)
		if d == "/" {
			break
		}
	}
	for _, d := range append(chain, path) {
		if !who.may(d, 1) {
			return d
		}
	}
	return ""
}

// accessor is a user (uid + groups) checking file permissions.
type accessor struct {
	uid    uint32
	groups map[uint32]bool
}

// may: the user has permission bit (1 = x, 2 = w, 4 = r) on p, by owner,
// group or other bits.
func (a accessor) may(p string, bit os.FileMode) bool {
	st, err := os.Stat(p)
	if err != nil {
		return false
	}
	sys, _ := st.Sys().(*syscall.Stat_t)
	m := st.Mode().Perm()
	switch {
	case sys != nil && sys.Uid == a.uid:
		return m&(bit<<6) != 0
	case sys != nil && a.groups[sys.Gid]:
		return m&(bit<<3) != 0
	default:
		return m&bit != 0
	}
}
