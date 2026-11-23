package host

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Pure checks and helpers. No mounts, no deletion outside t.TempDir().

func TestDefaultBinds(t *testing.T) {
	old := stat
	t.Cleanup(func() { stat = old })
	stat = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist }
	if b := DefaultBinds(); len(b) != 4 || b[0].Src != "/bin" {
		t.Fatalf("without /lib64: %+v", b)
	}
	stat = func(string) (os.FileInfo, error) { return nil, nil }
	if b := DefaultBinds(); len(b) != 5 || b[4].Dst != "/lib64" {
		t.Fatalf("with /lib64: %+v", b)
	}
}

func TestResolveBinds(t *testing.T) {
	tmp := t.TempDir()
	if b, err := ResolveBinds(nil, tmp); err != nil || len(b) < 4 {
		t.Fatalf("default: %v %+v", err, b)
	}
	src1, src2 := t.TempDir(), t.TempDir()
	b, err := ResolveBinds(map[string]string{"usr": src1, " /bin ": src2}, tmp)
	if err != nil || len(b) != 2 || b[0].Dst != "/bin" || b[1].Dst != "/usr" {
		t.Fatalf("custom (sorted by dst): %v %+v", err, b)
	}
}

func TestResolveBindsRefusesDangerous(t *testing.T) {
	base := t.TempDir()
	tmp := filepath.Join(base, "jails")
	ok := t.TempDir()
	link := filepath.Join(t.TempDir(), "rootlink")
	if err := os.Symlink("/", link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]map[string]string{
		"dst root":           {"/": ok},
		"dst proc":           {"/proc": ok},
		"dst cache":          {"/cache": ok},
		"dst traversal":      {"/usr/../proc": ok},
		"src relative":       {"/usr": "usr"},
		"src unclean":        {"/usr": ok + "/../" + filepath.Base(ok)},
		"src missing":        {"/usr": filepath.Join(ok, "does-not-exist")},
		"src is root":        {"/usr": "/"},
		"src symlink root":   {"/usr": link},
		"src is file":        {"/usr": file},
		"src holds temp dir": {"/usr": base},
		"src is temp dir":    {"/usr": tmp},
	}
	if err := os.Mkdir(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, cfg := range cases {
		if _, err := ResolveBinds(cfg, tmp); err == nil {
			t.Errorf("%s: %v accepted", name, cfg)
		}
	}
}

func TestCreateDir(t *testing.T) {
	base := t.TempDir()
	dir, err := CreateDir(base, "wisp-cmd-")
	if err != nil {
		t.Fatal(err)
	}
	rest := strings.TrimPrefix(filepath.Base(dir), "wisp-cmd-")
	parts := strings.Split(rest, "-")
	if filepath.Dir(dir) != base || len(parts) != 3 || len(parts[0]) != 8 || len(parts[1]) != 6 || len(parts[2]) != 4 {
		t.Fatalf("expected <base>/wisp-cmd-yyyymmdd-hhmmss-xxxx, got %s", dir)
	}
	if _, err := CreateDir(filepath.Join(base, "x\x00"), "p-"); err == nil {
		t.Fatal("bad base must fail")
	}
}

func TestJailPath(t *testing.T) {
	jail := "/tmp/j"
	for name, want := range map[string]string{
		"f": "/tmp/j/f", "/etc/x": "/tmp/j/etc/x", "a/../b": "/tmp/j/b", "./c": "/tmp/j/c",
	} {
		if got, ok := jailPath(jail, name); !ok || got != want {
			t.Errorf("%q -> %q %v, want %q", name, got, ok, want)
		}
	}
	for _, bad := range []string{"", ".", "/", "..", "../x", "../../etc/passwd", "a/../../x"} {
		if got, ok := jailPath(jail, bad); ok {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
}

func TestWriteFiles(t *testing.T) {
	jail := t.TempDir()
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	if err := os.WriteFile(filepath.Join(jail, "blocker"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(jail, "isdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFiles(log, jail, map[string]string{
		"certs/ca.pem": "CA", "../../escape": "x", "blocker/x": "y", "isdir": "z",
	})
	if b, _ := os.ReadFile(filepath.Join(jail, "certs/ca.pem")); string(b) != "CA" {
		t.Fatalf("ca.pem = %q", b)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(filepath.Dir(jail)), "escape")); err == nil {
		t.Fatal("traversal escaped the jail")
	}
	for _, want := range []string{"traversal", "mkdir for file failed", "write file failed"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %q: %s", want, logs.String())
		}
	}
}

func TestEntryScriptQuotesAndNeverInterpolatesCommand(t *testing.T) {
	s := entryScript("/tmp/it's")
	if !strings.Contains(s, `'/tmp/it'\''s'`) {
		t.Fatalf("jail path not quoted: %s", s)
	}
	if !strings.Contains(s, `cmd="$1"; shift`) || !strings.Contains(s, "exit 127") {
		t.Fatalf("script: %s", s)
	}
}

// Fail closed: when the jail cannot be entered (here: non-root, so
// pivot_root fails) the command must NOT run on the host.
func TestEntryScriptRefusesToRunOutsideJail(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root the script would really pivot_root")
	}
	jail := t.TempDir()
	script := filepath.Join(jail, "entry")
	if err := os.WriteFile(script, []byte(entryScript(jail)), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "ran")
	cmd := exec.Command("sh", script, "touch", marker)
	cmd.Env = []string{"PATH=/nonexistent"} // the setup must not depend on the caller's PATH
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 126 || !strings.Contains(string(out), "jail setup failed") {
		t.Fatalf("want exit 126 and a setup error, got %v %q", err, out)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("command ran although the jail was not entered")
	}
}

// The lookup part alone finds commands only in the bin dirs and passes
// arguments through unchanged.
func TestEntryLookupFindsCommand(t *testing.T) {
	script := filepath.Join(t.TempDir(), "lookup")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+entryLookup), 0o755); err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command("sh", script, "echo", "a b", "$HOME").CombinedOutput()
	if !strings.Contains(string(out), "a b $HOME") {
		t.Fatalf("args not passed through: %q", out)
	}
	out, err := exec.Command("sh", script, "no-such-cmd-xyz").CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 127 || !strings.Contains(string(out), "command not found") {
		t.Fatalf("missing command: %v %q", err, out)
	}
}

func TestCheckCommandName(t *testing.T) {
	for _, ok := range []string{"echo", "kubectl", "a.b-c"} {
		if err := checkCommandName(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", ".", "..", "/bin/sh", "a/b", "x\x00"} {
		if err := checkCommandName(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestUnshareLauncher(t *testing.T) {
	jail := t.TempDir()
	if _, err := unshareLauncher(context.Background(), launch{jail: jail, args: []string{"echo"}}); err == nil {
		t.Fatal("command missing from jail must fail")
	}
	for _, d := range []string{"usr/bin", "tmp"} {
		if err := os.MkdirAll(filepath.Join(jail, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(jail, "usr/bin/echo"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd, err := unshareLauncher(context.Background(), launch{jail: jail, isoNet: true, args: []string{"echo", "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"unshare", "--mount", "--pid", "--fork", "--kill-child", "--net", "/bin/sh", filepath.Join(jail, "tmp/.entry"), "echo", "hi"}
	if strings.Join(cmd.Args, " ") != strings.Join(want, " ") {
		t.Fatalf("argv %v", cmd.Args)
	}
	cmd, _ = unshareLauncher(context.Background(), launch{jail: jail, args: []string{"echo"}})
	if strings.Contains(strings.Join(cmd.Args, " "), "--net") {
		t.Fatalf("host network must not unshare net: %v", cmd.Args)
	}
	if err := os.RemoveAll(filepath.Join(jail, "tmp")); err != nil {
		t.Fatal(err)
	}
	if _, err := unshareLauncher(context.Background(), launch{jail: jail, args: []string{"echo"}}); err == nil {
		t.Fatal("unwritable entrypoint must fail")
	}
}
