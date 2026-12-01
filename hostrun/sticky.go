package hostrun

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Sticky host sandboxes (gha-scaleset rfc GHA-026): the state of key k
// lives in sticky/<k>/{upper,docker} with the image id it was built on in
// sticky/<k>/base; a sandbox started for k takes them over (rename, so a
// state is never used by two sandboxes) and gives them back on cleanup.

// stickyKeyRE: a key as stored.
var stickyKeyRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,99}$`)

// StickyKey maps an owner and a Keep key to a directory name: the owner is
// part of it, so one owner never starts from another's state.
func StickyKey(owner, key string) string {
	return strings.ToLower(strings.ReplaceAll(owner+"."+key, "/", "_"))
}

// restoreSticky moves key's kept state into the sandbox (same image only;
// a state built on another image is dropped). Records the key.
func (l *Local) restoreSticky(d sandboxDirs, key, imageID string) error {
	if !stickyKeyRE.MatchString(key) {
		return fmt.Errorf("sticky key %q", key)
	}
	sd := l.layout().sticky(key)
	if err := os.WriteFile(d.stickyF(), []byte(key+"\n"+imageID+"\n"), 0o600); err != nil {
		return err
	}
	base, err := os.ReadFile(filepath.Join(sd, "base"))
	if err != nil {
		return nil // nothing kept yet
	}
	if strings.TrimSpace(string(base)) != imageID {
		return os.RemoveAll(sd) // built on another image: start over
	}
	for _, m := range []struct{ from, to string }{{filepath.Join(sd, "upper"), d.upper()}, {filepath.Join(sd, "docker"), d.docker()}} {
		if _, err := os.Stat(m.from); err != nil {
			continue
		}
		if err := os.RemoveAll(m.to); err != nil {
			return err
		}
		if err := os.Rename(m.from, m.to); err != nil {
			return fmt.Errorf("restore sticky state: %w", err)
		}
	}
	return nil
}

// keepSticky moves a sticky sandbox's upper and docker dirs back to its key
// (after the overlay is unmounted).
func (l *Local) keepSticky(d sandboxDirs) error {
	b, err := os.ReadFile(d.stickyF())
	if err != nil {
		return nil // not sticky
	}
	f := strings.Fields(string(b))
	if len(f) != 2 || !stickyKeyRE.MatchString(f[0]) {
		return nil
	}
	sd := l.layout().sticky(f[0])
	if err := os.MkdirAll(sd, 0o700); err != nil {
		return err
	}
	for _, m := range []struct{ from, to string }{{d.upper(), filepath.Join(sd, "upper")}, {d.docker(), filepath.Join(sd, "docker")}} {
		_ = os.RemoveAll(m.to)
		if err := os.Rename(m.from, m.to); err != nil {
			return fmt.Errorf("keep sticky state: %w", err)
		}
	}
	return os.WriteFile(filepath.Join(sd, "base"), []byte(f[1]+"\n"), 0o600)
}

// StickyReset drops key's kept state.
func (l *Local) StickyReset(key string) error {
	if !stickyKeyRE.MatchString(key) {
		return fmt.Errorf("sticky key %q", key)
	}
	return os.RemoveAll(l.layout().sticky(key))
}
