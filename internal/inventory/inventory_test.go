package inventory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteReadRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "owner.json")
	want := Record{ID: "j1", Owner: "o", Name: "n", Labels: map[string]string{"k": "v"}, Network: "none", PID: 7, Start: 9}
	if err := Write(p, want); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	got, err := Read(p)
	if err != nil || got.ID != want.ID || got.Owner != want.Owner || got.Labels["k"] != "v" || got.PID != 7 || got.Start != 9 {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestReadRejectsBadRecords(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{"garbage": "{", "no owner": `{"id":"x"}`, "no id": `{"owner":"o"}`} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "_"))
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(p); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	if _, err := Read(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
		t.Fatalf("missing: %v", err)
	}
	if err := Write(filepath.Join(dir, "no", "such", "dir"), Record{}); err == nil {
		t.Fatal("write into a missing dir must fail")
	}
	if err := Write(filepath.Join(dir, "x"), Record{Labels: nil, ID: string([]byte{0xff})}); err != nil {
		t.Fatalf("invalid utf-8 is still marshalled: %v", err)
	}
}

func TestEntries(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"p-1", "p-2", "q-1"} {
		if err := os.Mkdir(filepath.Join(dir, n), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Entries(dir, "p-")
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := Entries(filepath.Join(dir, "missing"), "p-"); err != nil || got != nil {
		t.Fatalf("missing dir: %v %v", got, err)
	}
	f := filepath.Join(dir, "file")
	_ = os.WriteFile(f, nil, 0o600)
	if _, err := Entries(f, "p-"); err == nil {
		t.Fatal("a file is not a dir")
	}
}

func TestSafeID(t *testing.T) {
	for id, want := range map[string]bool{"a": true, "": false, ".": false, "..": false, "a/b": false, "a\x00": false} {
		if SafeID(id) != want {
			t.Errorf("SafeID(%q) != %v", id, want)
		}
	}
}

func fakeProc(t *testing.T, pid, stat string) {
	t.Helper()
	old := procRoot
	procRoot = t.TempDir()
	t.Cleanup(func() { procRoot = old })
	if err := os.MkdirAll(filepath.Join(procRoot, "self", "ns"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("pid:[1]", filepath.Join(procRoot, "self", "ns", "pid")); err != nil {
		t.Fatal(err)
	}
	if stat == "" {
		return
	}
	if err := os.MkdirAll(filepath.Join(procRoot, pid), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procRoot, pid, "stat"), []byte(stat), 0o600); err != nil {
		t.Fatal(err)
	}
}

// stat line with start time 4242 (field 22) and a command name with spaces.
const statLine = "5 (a b) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 4242 0 0\n"

func TestStartTime(t *testing.T) {
	fakeProc(t, "5", statLine)
	if st, err := StartTime(5); err != nil || st != 4242 {
		t.Fatalf("%d %v", st, err)
	}
	fakeProc(t, "5", "5 no-paren")
	if _, err := StartTime(5); err == nil {
		t.Fatal("malformed")
	}
	fakeProc(t, "5", "5 (x) S 1")
	if _, err := StartTime(5); err == nil {
		t.Fatal("short")
	}
}

func TestAlive(t *testing.T) {
	fakeProc(t, "5", statLine)
	cases := map[string]struct {
		r    Record
		want bool
	}{
		"untracked":     {Record{}, true},
		"no namespace":  {Record{PID: 6, Start: 1}, true},
		"other ns":      {Record{PID: 6, Start: 1, PIDNS: "pid:[2]"}, true},
		"same process":  {Record{PID: 5, Start: 4242, PIDNS: "pid:[1]"}, true},
		"pid reused":    {Record{PID: 5, Start: 1, PIDNS: "pid:[1]"}, false},
		"gone":          {Record{PID: 6, Start: 1, PIDNS: "pid:[1]"}, false},
		"start unknown": {Record{PID: 5, PIDNS: "pid:[1]"}, true},
	}
	for name, c := range cases {
		if got := c.r.Alive(); got != c.want {
			t.Errorf("%s: Alive = %v", name, got)
		}
	}
	fakeProc(t, "5", "garbage")
	if !(Record{PID: 5, Start: 1, PIDNS: "pid:[1]"}).Alive() {
		t.Fatal("unreadable stat of a live pid must count as alive")
	}
}

func TestSelf(t *testing.T) {
	pid, start, ns := Self()
	if pid != os.Getpid() {
		t.Fatalf("pid %d", pid)
	}
	if _, err := os.Stat("/proc/self/stat"); err == nil && (start == 0 || ns == "") {
		t.Fatalf("start time %d / namespace %q not read", start, ns)
	}
	if !(Record{PID: pid, Start: start, PIDNS: ns}).Alive() {
		t.Fatal("this process must be alive")
	}
}

func TestClaimAndHeldByOther(t *testing.T) {
	mine := Record{ID: "a", Owner: "o"}.Claim()
	if mine.ID != "a" || mine.PID != os.Getpid() {
		t.Fatalf("claim: %+v", mine)
	}
	if mine.HeldByOther() {
		t.Fatal("a record this process holds is not held by another")
	}
	if !(Record{}).HeldByOther() {
		t.Fatal("an untracked record counts as held (nothing is reaped)")
	}
	fakeProc(t, "5", statLine)
	if !(Record{PID: 5, Start: 4242, PIDNS: "pid:[1]"}).HeldByOther() {
		t.Fatal("another live process holds it")
	}
	if (Record{PID: 6, Start: 1, PIDNS: "pid:[1]"}).HeldByOther() {
		t.Fatal("the holder is gone")
	}
}
