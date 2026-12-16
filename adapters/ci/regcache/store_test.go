package regcache

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreRejectsBadDigests(t *testing.T) {
	s, _ := storeWithClock(t)
	if _, _, _, ok := s.OpenBlob("sha256:nothex", ""); ok {
		t.Fatal("OpenBlob: bad digest")
	}
	if _, _, ok := s.Manifest("md5:x", ""); ok {
		t.Fatal("Manifest: bad digest")
	}
	if _, _, ok := s.ManifestNoTouch("md5:x"); ok {
		t.Fatal("ManifestNoTouch: bad digest")
	}
	if err := s.PutManifest(digestOf([]byte("a")), "t", "r", []byte("b"), nil); err == nil {
		t.Fatal("PutManifest: digest mismatch")
	}
	// a manifest is not a blob
	man := putImage(t, s, "r/x")
	if _, _, _, ok := s.OpenBlob(man, "r/x"); ok {
		t.Fatal("OpenBlob must not open manifests")
	}
}

func TestStoreManifestNoTouchKeepsLastUse(t *testing.T) {
	s, clk := storeWithClock(t)
	man := putImage(t, s, "r/x")
	stored := s.idx[man].lastUsed
	clk.Add(time.Hour)
	body, mt, ok := s.ManifestNoTouch(man)
	if !ok || digestOf(body) != man || mt == "" {
		t.Fatalf("ManifestNoTouch: %v %q", ok, mt)
	}
	if !s.idx[man].lastUsed.Equal(stored) {
		t.Fatal("ManifestNoTouch must not touch")
	}
	// corrupt on disk: refused
	if err := os.WriteFile(s.path(true, man), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.ManifestNoTouch(man); ok {
		t.Fatal("corrupt manifest must not be returned")
	}
}

func TestOpenBlobFileGone(t *testing.T) {
	s, _ := storeWithClock(t)
	dg := putBlob(t, s, "r/x", 10, 1)
	if err := os.Remove(s.path(false, dg)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, ok := s.OpenBlob(dg, "r/x"); ok {
		t.Fatal("missing file: not ok")
	}
	if s.Remove(dg) != 10 {
		t.Fatal("a failed open must release the reader")
	}
}

func TestBlobWriterAbortAndRepeatedObject(t *testing.T) {
	s, clk := storeWithClock(t)
	body := []byte("abort me")
	w := s.NewBlobWriter(digestOf(body), "r/x", nil)
	_, _ = w.Write(body)
	w.Abort()
	if s.Reserved() != 0 || s.Count() != 0 {
		t.Fatalf("abort: reserved=%d count=%d", s.Reserved(), s.Count())
	}
	if ents, _ := os.ReadDir(filepath.Join(s.dir, "tmp")); len(ents) != 0 {
		t.Fatalf("abort left %d temp files", len(ents))
	}
	// the same blob committed again under another repo: one object, both repos, newer use
	dg := putBlob(t, s, "r/x", 20, 2)
	clk.Add(time.Hour)
	putBlob(t, s, "r/y", 20, 2)
	o := s.idx[dg]
	if s.Count() != 1 || s.Used() != 20 || len(o.repos) != 2 || !o.lastUsed.Equal(clk.Now()) {
		t.Fatalf("re-commit: count=%d used=%d repos=%v", s.Count(), s.Used(), o.repos)
	}
}

func TestBlobWriterNoTempDir(t *testing.T) {
	s, _ := storeWithClock(t)
	if err := os.RemoveAll(filepath.Join(s.dir, "tmp")); err != nil {
		t.Fatal(err)
	}
	body := []byte("nowhere to write")
	w := s.NewBlobWriter(digestOf(body), "r/x", nil)
	if n, err := w.Write(body); n != len(body) || err != nil {
		t.Fatalf("write must not fail the client stream: %d %v", n, err)
	}
	if err := w.Commit(); err != ErrFull {
		t.Fatalf("commit: %v", err)
	}
	if err := writeAtomic(filepath.Join(s.dir, "tmp"), filepath.Join(s.dir, "x"), body); err == nil {
		t.Fatal("writeAtomic without temp dir must fail")
	}
	man := []byte(`{"schemaVersion":2}`)
	if err := s.PutManifest(digestOf(man), "t", "r/x", man, nil); err == nil || s.Reserved() != 0 {
		t.Fatalf("PutManifest without temp dir: %v reserved=%d", err, s.Reserved())
	}
}

func TestBlobWriterRenameFails(t *testing.T) {
	s, _ := storeWithClock(t)
	body := []byte("cannot land")
	dg := digestOf(body)
	// a non-empty directory at the destination makes the rename fail
	if err := os.MkdirAll(filepath.Join(s.path(false, dg), "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	w := s.NewBlobWriter(dg, "r/x", nil)
	_, _ = w.Write(body)
	if err := w.Commit(); err == nil {
		t.Fatal("rename failure must surface")
	}
	if s.Reserved() != 0 || s.Count() != 0 {
		t.Fatalf("reserved=%d count=%d", s.Reserved(), s.Count())
	}
	if err := writeAtomic(filepath.Join(s.dir, "tmp"), s.path(false, dg), body); err == nil {
		t.Fatal("writeAtomic rename failure must surface")
	}
	if ents, _ := os.ReadDir(filepath.Join(s.dir, "tmp")); len(ents) != 0 {
		t.Fatalf("failed writes left %d temp files", len(ents))
	}
}

func TestPutManifestTypeWriteFails(t *testing.T) {
	s, _ := storeWithClock(t)
	man := []byte(`{"schemaVersion":2,"x":1}`)
	dg := digestOf(man)
	if err := os.MkdirAll(filepath.Join(s.path(true, dg)+".type", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.PutManifest(dg, "t", "r/x", man, nil); err == nil {
		t.Fatal("type write failure must surface")
	}
	if s.Count() != 0 || s.Reserved() != 0 {
		t.Fatal("nothing stored")
	}
}

func TestOpenStoreCleansAndSkips(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	dg := putBlob(t, s, "r/x", 10, 3)
	if err := s.SaveMeta(true); err != nil {
		t.Fatal(err)
	}
	junk := []string{filepath.Join(dir, "tmp", "blob-stale"), filepath.Join(dir, "blobs", "sha256", "not-a-digest")}
	for _, p := range junk {
		if err := os.WriteFile(p, []byte("j"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s2, err := OpenStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Count() != 1 || s2.Used() != 10 || len(s2.idx[dg].repos) != 1 {
		t.Fatalf("reopen: count=%d used=%d", s2.Count(), s2.Used())
	}
	if _, err := os.Stat(junk[0]); !os.IsNotExist(err) {
		t.Fatal("stale temp files are removed at start")
	}
	// a regular file where the store directory should be
	if _, err := OpenStore(filepath.Join(s2.metaPath(), "sub"), nil); err == nil {
		t.Fatal("unusable directory must fail")
	}
}

func TestLoadMetaIgnoresBadAndUnknown(t *testing.T) {
	dir := t.TempDir()
	s, _ := OpenStore(dir, nil)
	dg := putBlob(t, s, "r/x", 10, 4)
	other := digestOf([]byte("gone"))
	meta := `{"` + other + `":{"repos":["r/y"]},"` + dg + `":{"repos":["r/z"]}}`
	if err := os.WriteFile(s.metaPath(), []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	s2, _ := OpenStore(dir, nil)
	if _, ok := s2.idx[other]; ok || s2.idx[dg].lastUsed.IsZero() || len(s2.idx[dg].repos) != 1 {
		t.Fatal("unknown entries skipped; zero lastUsed keeps the file time")
	}
	if err := os.WriteFile(s.metaPath(), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s3, err := OpenStore(dir, nil); err != nil || s3.Count() != 1 {
		t.Fatal("corrupt meta.json must be ignored")
	}
}

func TestSaveMetaThrottled(t *testing.T) {
	s, clk := storeWithClock(t)
	s.metaEvery = time.Minute
	if err := s.SaveMeta(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.metaPath()); !os.IsNotExist(err) {
		t.Fatal("nothing dirty: no save")
	}
	putBlob(t, s, "r/x", 10, 5)
	s.lastSave = clk.Now()
	if err := s.SaveMeta(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.metaPath()); !os.IsNotExist(err) {
		t.Fatal("within metaEvery: no save")
	}
	clk.Add(2 * time.Minute)
	if err := s.SaveMeta(false); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(s.metaPath()); err != nil || !bytes.Contains(b, []byte("r/x")) {
		t.Fatalf("after metaEvery: %s %v", b, err)
	}
}

func TestUnreserveNeverNegative(t *testing.T) {
	s, _ := storeWithClock(t)
	s.unreserve(5)
	s.commitReserved(digestOf([]byte("z")), 1, 5, "")
	if s.Reserved() != 0 {
		t.Fatalf("reserved %d", s.Reserved())
	}
}

func TestOpenTagsErrors(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "tags.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenTags(dir, nil); err == nil || strings.Contains(err.Error(), "no such") {
		t.Fatalf("unreadable tag state must fail: %v", err)
	}
	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "tags.json"), []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	tg, err := OpenTags(dir2, nil)
	if err != nil {
		t.Fatal(err)
	}
	tg.Resolved("r", "x", "1", "d", true)
	if _, ok := tg.Public("d"); !ok {
		t.Fatal("corrupt state starts empty and stays usable")
	}
}
