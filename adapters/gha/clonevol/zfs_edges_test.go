package clonevol

import (
	"errors"
	"strings"
	"testing"
)

const zroot = "/srv/gha/docker"

// zfsFailing: a checked zfs whose commands starting with one of the
// prefixes fail with msg (others answer from out).
func zfsFailing(t *testing.T, out map[string]string, msg string, prefixes ...string) (*ZFS, *[]string) {
	t.Helper()
	var calls []string
	z := &ZFS{X: func(name string, args ...string) (string, error) {
		c := name + " " + strings.Join(args, " ")
		calls = append(calls, c)
		if strings.HasPrefix(c, "zfs list -H -o name,mountpoint") {
			return "tank/gha\t" + zroot + "\n", nil
		}
		for _, p := range prefixes {
			if strings.HasPrefix(c, p) {
				return "", errors.New(c + ": " + msg)
			}
		}
		for p, o := range out {
			if strings.HasPrefix(c, p) {
				return o, nil
			}
		}
		return "", nil
	}}
	mustDo(t, z.Check(zroot))
	return z, &calls
}

func TestZFSPathErrors(t *testing.T) {
	z, _ := zfsFailing(t, nil, "")
	out := "/elsewhere/x"
	in := zroot + "/active"
	for name, err := range map[string]error{
		"snapshot dst":   z.Snapshot("", out, false),
		"snapshot src":   z.Snapshot(out, in, false),
		"delete":         z.Delete(out),
		"freeze src":     z.Freeze(out, in),
		"freeze dst":     z.Freeze(in, out),
		"rename from":    z.Rename(out, in),
		"rename to":      z.Rename(in, out),
		"limit":          z.Limit(out, 1),
		"total":          errOfInt(z.Total(out)),
		"free unchecked": errOfInt((&ZFS{X: z.X, rootErr: errors.New("x")}).Free(zroot)),
		"size unchecked": errOfInt((&ZFS{X: func(string, ...string) (string, error) { return "", errors.New("no zfs") }}).Size(zroot)),
	} {
		if err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func errOfInt(_ int64, err error) error { return err }

// Command failures surface; "already mounted" is success.
func TestZFSCommandErrors(t *testing.T) {
	cases := []struct {
		name   string
		prefix string
		msg    string
		run    func(z *ZFS) error
		ok     bool
	}{
		{"mount busy", "zfs mount", "already mounted", func(z *ZFS) error { return z.Snapshot("", zroot+"/a", false) }, true},
		{"create", "zfs create", "denied", func(z *ZFS) error { return z.Snapshot("", zroot+"/a", false) }, false},
		{"freeze snapshot", "zfs snapshot", "denied", func(z *ZFS) error { return z.Freeze(zroot+"/stage/r1", zroot+"/latest") }, false},
		{"freeze mounted", "zfs mount", "already mounted", func(z *ZFS) error { return z.Freeze(zroot+"/stage/r1", zroot+"/latest") }, true},
		{"rename", "zfs rename", "denied", func(z *ZFS) error { return z.Rename(zroot+"/latest", zroot+"/active") }, false},
		{"rename mountpoint", "zfs set", "denied", func(z *ZFS) error { return z.Rename(zroot+"/latest", zroot+"/active") }, false},
		{"prop", "zfs get", "denied", func(z *ZFS) error { return errOfInt(z.Exclusive(zroot + "/clones/r1")) }, false},
		{"free", "zfs get", "denied", func(z *ZFS) error { return errOfInt(z.Free(zroot)) }, false},
		{"size get", "zfs get", "denied", func(z *ZFS) error { return errOfInt(z.Size(zroot)) }, false},
		{"retire set", "zfs set", "denied", func(z *ZFS) error { return z.retire("tank/gha/previous", zroot+"/previous") }, false},
		{"retire rename", "zfs rename", "denied", func(z *ZFS) error { return z.retire("tank/gha/previous", zroot+"/previous") }, false},
	}
	for _, c := range cases {
		z, _ := zfsFailing(t, nil, c.msg, c.prefix)
		z.Pipe = func([]string, []string) error { return nil }
		if err := c.run(z); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestZFSSize(t *testing.T) {
	z, calls := zfsFailing(t, map[string]string{"zfs get -H -p -o value used": "100\n", "zfs get -H -p -o value available": "23\n"}, "")
	if n, err := z.Size(zroot); err != nil || n != 123 {
		t.Fatalf("size %d %v", n, err)
	}
	if !strings.Contains(strings.Join(*calls, "\n"), "zfs get -H -p -o value used tank/gha") {
		t.Fatalf("calls: %v", *calls)
	}
	bad, _ := zfsFailing(t, map[string]string{"zfs get": "lots\n"}, "")
	if _, err := bad.Size(zroot); err == nil {
		t.Fatal("unparsable size")
	}
}

// collectRetired gives up quietly when the listing fails.
func TestZFSCollectListFails(t *testing.T) {
	z, calls := zfsFailing(t, nil, "denied", "zfs list -H -o name -d")
	z.collectRetired()
	if len(*calls) != 2 {
		t.Fatalf("only the listing: %v", *calls)
	}
}

// systemPipe: real processes, no zfs needed.
func TestSystemPipe(t *testing.T) {
	if err := systemPipe([]string{"echo", "hi"}, []string{"cat"}); err != nil {
		t.Fatal(err)
	}
	if err := systemPipe([]string{"echo", "hi"}, []string{"sh", "-c", "cat >/dev/null; echo nope >&2; exit 3"}); err == nil ||
		!strings.Contains(err.Error(), "nope") {
		t.Fatalf("receive failure: %v", err)
	}
	if err := systemPipe([]string{"sh", "-c", "echo bad >&2; exit 2"}, []string{"cat"}); err == nil || !strings.Contains(err.Error(), "bad") {
		t.Fatalf("send failure: %v", err)
	}
	if err := systemPipe([]string{"echo"}, []string{"/nonexistent/recv"}); err == nil {
		t.Fatal("receive can't start")
	}
}
