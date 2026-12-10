// Package stage is gha-scaleset's internal/runtime staging mounts. They
// apply mount flags (ro, noexec, nosuid, nodev) that Docker's bind mounts
// can't express. A volume's host path is bind-mounted once, with the flags,
// under a private staging directory; containers then bind the staging path.
// Inside a Sysbox container these flags are locked: root in the job can't
// remount them away, not even via a fresh bind.
//
// The adapter splits the work: the root phase (-setup-network) stages with
// Host; the unprivileged main process derives the same paths with Checker,
// which only verifies that the staging mount is there and current.
package stage

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
)

// Dir holds the adapter's staging mounts (gha-scaleset: /run/gha-scaleset/stage).
// A named install sets its own (RFC 002).
var Dir = "/run/sandbox-adapter-gha/stage"

// ErrUnsupported is returned by host mount operations on operating systems
// other than Linux.
var ErrUnsupported = errors.New("not supported on this operating system (requires Linux)")

// Flags for a staging mount.
type Flags struct {
	ReadOnly, NoExec, NoSuid, NoDev bool
}

// Stager prepares staging mounts (fake in tests).
type Stager interface {
	// Stage makes a bind of src at a stable path with flags and returns that path.
	// Idempotent: an existing staging mount of the same src+flags is reused.
	Stage(key, src string, f Flags) (string, error)
}

// Path is where src with flags f is staged under dir for key. The name
// encodes src and flags so a config change produces a new staging mount.
func Path(dir, key, src string, f Flags) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s|%v", filepath.Clean(src), f))
	return filepath.Join(dir, key+"-"+hex.EncodeToString(sum[:6]))
}

// Fake records staging requests (tests).
type Fake struct {
	Calls    []string
	Flags    map[string]Flags
	Err      error
	Unstaged []string
}

// Unstage records key.
func (f *Fake) Unstage(key string) error {
	f.Unstaged = append(f.Unstaged, key)
	return nil
}

// Stage implements Stager.
func (f *Fake) Stage(key, src string, fl Flags) (string, error) {
	if f.Err != nil {
		return "", f.Err
	}
	if f.Flags == nil {
		f.Flags = map[string]Flags{}
	}
	dst := "/stage/" + key
	f.Calls = append(f.Calls, key+"="+src)
	f.Flags[dst] = fl
	return dst, nil
}
