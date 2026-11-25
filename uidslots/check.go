package uidslots

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Check is the preflight: /etc/subuid and /etc/subgid both reserve the
// block for its owner (the exact Line) and no other entry overlaps it.
func (a *Allocator) Check() error {
	if a.block.Base < minBase {
		return fmt.Errorf("uid slots: block base %d is below %d (ordinary users' ids)", a.block.Base, minBase)
	}
	for _, f := range []string{"subuid", "subgid"} {
		p := filepath.Join(a.subidDir, f)
		data, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("uid slots: %w (add %q)", err, a.block.Line())
		}
		if err := a.block.checkFile(p, string(data)); err != nil {
			return err
		}
	}
	return nil
}

// minBase: ids below are ordinary users' and groups'.
const minBase = 1 << 16

func (b Block) checkFile(path, content string) error {
	found := false
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == b.Line() {
			found = true
			continue
		}
		p := strings.Split(line, ":")
		if len(p) != 3 {
			continue
		}
		start, err1 := strconv.ParseUint(p[1], 10, 64)
		size, err2 := strconv.ParseUint(p[2], 10, 64)
		if err1 == nil && err2 == nil && start < b.end() && start+size > uint64(b.Base) {
			return fmt.Errorf("uid slots: %s entry %q overlaps the block %d-%d", path, line, b.Base, b.end()-1)
		}
	}
	if !found {
		return fmt.Errorf("uid slots: %s lacks %q", path, b.Line())
	}
	return nil
}
