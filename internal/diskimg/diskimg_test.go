package diskimg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeX struct {
	calls []string
	mi    string // mountinfo file
}

func (f *fakeX) run(name string, args ...string) (string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	switch name {
	case "mount":
		b, _ := os.ReadFile(f.mi)
		_ = os.WriteFile(f.mi, append(b, []byte("1 2 0:1 / "+args[len(args)-1]+" rw - ext4 /dev/loop9 rw\n")...), 0o644)
	case "umount":
		b, _ := os.ReadFile(f.mi)
		var keep []string
		for _, l := range strings.Split(string(b), "\n") {
			if l != "" && !strings.Contains(l, " "+args[len(args)-1]+" ") {
				keep = append(keep, l)
			}
		}
		_ = os.WriteFile(f.mi, []byte(strings.Join(keep, "\n")), 0o644)
	case "losetup":
		if args[0] == "-j" {
			return "/dev/loop9: [2049]:12 (" + args[1] + ")\n", nil
		}
	}
	return "", nil
}

func setup(t *testing.T) (*fakeX, Image) {
	d := t.TempDir()
	f := &fakeX{mi: filepath.Join(d, "mountinfo")}
	_ = os.WriteFile(f.mi, nil, 0o644)
	mountsFile = f.mi
	mountLoop = func(file, dir string, noexec bool) error {
		o := "nodev,nosuid"
		if noexec {
			o += ",noexec"
		}
		_, err := f.run("mount", "-o", "loop,"+o, file, dir)
		return err
	}
	unmount = func(dir string) error { _, err := f.run("umount", dir); return err }
	loopDevOf = func(string) (string, error) { return "/dev/loop9", nil }
	refreshCapacity = func(dev string) error { _, err := f.run("losetup", "-c", dev); return err }
	t.Cleanup(func() {
		mountsFile = "/proc/self/mountinfo"
		mountLoop, unmount, loopDevOf, refreshCapacity = sysMountLoop, sysUnmount, sysLoopDevOf, sysRefreshCapacity
	})
	return f, Image{File: filepath.Join(d, "img", "r.img"), Mount: filepath.Join(d, "mnt"), SizeMB: 64}
}

func TestEnsureCreateKeepGrowShrink(t *testing.T) {
	f, im := setup(t)
	if a, err := Ensure(f.run, im); err != nil || a != "created" {
		t.Fatalf("create: %s %v", a, err)
	}
	if st, _ := os.Stat(im.File); st.Size() != 64<<20 {
		t.Fatalf("size %d", st.Size())
	}
	joined := strings.Join(f.calls, "\n")
	if !strings.Contains(joined, "mkfs.ext4") || !strings.Contains(joined, "mount -o loop,nodev,nosuid") || strings.Contains(joined, "fallocate") {
		t.Fatalf("calls:\n%s", joined)
	}
	f.calls = nil
	if a, err := Ensure(f.run, im); err != nil || a != "kept" || len(f.calls) != 0 {
		t.Fatalf("idempotent: %s %v %v", a, err, f.calls)
	}
	im.SizeMB = 128
	if a, err := Ensure(f.run, im); err != nil || a != "grown" {
		t.Fatalf("grow: %s %v", a, err)
	}
	if !strings.Contains(strings.Join(f.calls, "\n"), "resize2fs /dev/loop9") {
		t.Fatalf("grow calls: %v", f.calls)
	}
	im.SizeMB = 32
	if _, err := Ensure(f.run, im); err == nil || !strings.Contains(err.Error(), "shrinking") {
		t.Fatalf("shrink: %v", err)
	}
	if err := Remove(f.run, im); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(im.File); !os.IsNotExist(err) {
		t.Fatal("image not removed")
	}
	if mounted(im.Mount) {
		t.Fatal("still mounted")
	}
	if err := Remove(f.run, im); err != nil {
		t.Fatal("remove must be idempotent")
	}
}

func TestPreallocateNoExec(t *testing.T) {
	f, im := setup(t)
	im.Preallocate, im.NoExec = true, true
	if _, err := Ensure(f.run, im); err != nil {
		t.Fatal(err)
	}
	j := strings.Join(f.calls, "\n")
	if !strings.Contains(j, "fallocate -l 67108864") || !strings.Contains(j, "loop,nodev,nosuid,noexec") {
		t.Fatalf("calls:\n%s", j)
	}
	if _, err := Ensure(f.run, Image{File: im.File, Mount: im.Mount}); err == nil {
		t.Fatal("size 0 accepted")
	}
}
