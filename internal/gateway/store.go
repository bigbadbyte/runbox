package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var reDigest = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

// Store is a content-addressed object store on disk:
//
//	<dir>/blobs/sha256/<hex>
//	<dir>/manifests/sha256/<hex>       (+ <hex>.type with the media type)
//	<dir>/tmp/                          (in-flight writes)
//
// Objects are written to tmp, verified against their digest and renamed, so a
// partial or corrupt object is never visible. An in-memory index (size,
// stored, last used) is rebuilt from disk at start.
type Store struct {
	dir string
	now func() time.Time

	mu    sync.Mutex
	idx   map[string]*object // digest -> object (blobs and manifests)
	used  int64              // bytes
	inUse map[string]int     // digest -> active readers (never evicted while > 0)
}

type object struct {
	digest   string
	manifest bool
	size     int64
	stored   time.Time
	lastUsed time.Time
	repos    map[string]struct{} // registry/repo seen with it (for exclude rules)
}

// OpenStore opens (creating) a store and rebuilds its index from disk.
func OpenStore(dir string, now func() time.Time) (*Store, error) {
	if now == nil {
		now = time.Now
	}
	s := &Store{dir: dir, now: now, idx: map[string]*object{}, inUse: map[string]int{}}
	for _, d := range []string{"blobs/sha256", "manifests/sha256", "tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o750); err != nil {
			return nil, err
		}
	}
	// leftovers from a crash mid-write
	tmps, _ := os.ReadDir(filepath.Join(dir, "tmp"))
	for _, t := range tmps {
		_ = os.Remove(filepath.Join(dir, "tmp", t.Name()))
	}
	for _, kind := range []string{"blobs", "manifests"} {
		root := filepath.Join(dir, kind, "sha256")
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || strings.HasSuffix(p, ".type") {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			dg := "sha256:" + d.Name()
			if !reDigest.MatchString(dg) {
				return nil
			}
			s.idx[dg] = &object{digest: dg, manifest: kind == "manifests", size: info.Size(),
				stored: info.ModTime(), lastUsed: info.ModTime(), repos: map[string]struct{}{}}
			s.used += info.Size()
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *Store) path(manifest bool, digest string) string {
	kind := "blobs"
	if manifest {
		kind = "manifests"
	}
	return filepath.Join(s.dir, kind, "sha256", strings.TrimPrefix(digest, "sha256:"))
}

// Used returns the bytes stored.
func (s *Store) Used() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.used
}

// Count returns the number of stored objects.
func (s *Store) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.idx)
}

// touch marks an object used and associates it with a repository.
func (s *Store) touch(digest, repo string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o, ok := s.idx[digest]; ok {
		o.lastUsed = s.now()
		if repo != "" {
			o.repos[repo] = struct{}{}
		}
	}
}

// OpenBlob opens a cached blob for reading; release must be called when done
// (an open blob is never evicted). ok=false if not cached.
func (s *Store) OpenBlob(digest, repo string) (f *os.File, size int64, release func(), ok bool) {
	if !reDigest.MatchString(digest) {
		return nil, 0, nil, false
	}
	s.mu.Lock()
	o, known := s.idx[digest]
	if !known || o.manifest {
		s.mu.Unlock()
		return nil, 0, nil, false
	}
	s.inUse[digest]++
	s.mu.Unlock()
	rel := func() {
		s.mu.Lock()
		if s.inUse[digest]--; s.inUse[digest] <= 0 {
			delete(s.inUse, digest)
		}
		s.mu.Unlock()
	}
	f, err := os.Open(s.path(false, digest))
	if err != nil {
		rel()
		return nil, 0, nil, false
	}
	s.touch(digest, repo)
	return f, o.size, rel, true
}

// Manifest returns a cached manifest body and media type, verified.
func (s *Store) Manifest(digest, repo string) ([]byte, string, bool) {
	if !reDigest.MatchString(digest) {
		return nil, "", false
	}
	p := s.path(true, digest)
	body, err1 := os.ReadFile(p)
	mt, err2 := os.ReadFile(p + ".type")
	if err1 != nil || err2 != nil || digestOf(body) != digest {
		return nil, "", false
	}
	s.touch(digest, repo)
	return body, strings.TrimSpace(string(mt)), true
}

// PutManifest stores a manifest after verifying its digest.
func (s *Store) PutManifest(digest, mediaType, repo string, body []byte, room func(int64) bool) error {
	if digestOf(body) != digest {
		return errors.New("manifest digest mismatch")
	}
	if room != nil && !room(int64(len(body))) {
		return ErrFull
	}
	p := s.path(true, digest)
	if err := writeAtomic(filepath.Join(s.dir, "tmp"), p+".type", []byte(mediaType)); err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(s.dir, "tmp"), p, body); err != nil {
		return err
	}
	s.add(digest, true, int64(len(body)), repo)
	return nil
}

// ErrFull means the store has no room for an object (hard cap reached).
var ErrFull = errors.New("cache full")

// BlobWriter writes a blob while it is streamed to a client. Commit verifies
// the digest and makes it visible; Abort discards it. If the store refuses the
// object (no room), writes become no-ops and Commit returns ErrFull, but the
// caller's stream is unaffected.
type BlobWriter struct {
	s      *Store
	digest string
	repo   string
	f      *os.File
	h      hash.Hash
	n      int64
	dead   bool
	room   func(int64) bool
}

// NewBlobWriter starts writing digest. room(n) is asked before each chunk
// grows the object (cap enforcement); nil = unlimited.
func (s *Store) NewBlobWriter(digest, repo string, room func(int64) bool) *BlobWriter {
	w := &BlobWriter{s: s, digest: digest, repo: repo, h: sha256.New(), room: room}
	f, err := os.CreateTemp(filepath.Join(s.dir, "tmp"), "blob-")
	if err != nil {
		w.dead = true
		return w
	}
	w.f = f
	return w
}

func (w *BlobWriter) Write(p []byte) (int, error) {
	w.h.Write(p)
	w.n += int64(len(p))
	if w.dead {
		return len(p), nil
	}
	if w.room != nil && !w.room(int64(len(p))) {
		w.abortFile()
		return len(p), nil
	}
	if _, err := w.f.Write(p); err != nil {
		w.abortFile()
	}
	return len(p), nil
}

func (w *BlobWriter) abortFile() {
	w.dead = true
	if w.f != nil {
		name := w.f.Name()
		w.f.Close()
		_ = os.Remove(name)
		w.f = nil
	}
}

// Commit verifies and publishes the blob. A digest mismatch is an error and
// nothing is stored.
func (w *BlobWriter) Commit() error {
	got := "sha256:" + hex.EncodeToString(w.h.Sum(nil))
	if got != w.digest {
		w.abortFile()
		return fmt.Errorf("blob digest mismatch: got %s", got[:19])
	}
	if w.dead {
		return ErrFull
	}
	name := w.f.Name()
	if err := w.f.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, w.s.path(false, w.digest)); err != nil {
		_ = os.Remove(name)
		return err
	}
	w.s.add(w.digest, false, w.n, w.repo)
	return nil
}

// Abort discards a partial blob.
func (w *BlobWriter) Abort() { w.abortFile() }

func (s *Store) add(digest string, manifest bool, size int64, repo string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if o, ok := s.idx[digest]; ok {
		o.lastUsed = now
		if repo != "" {
			o.repos[repo] = struct{}{}
		}
		return
	}
	o := &object{digest: digest, manifest: manifest, size: size, stored: now, lastUsed: now, repos: map[string]struct{}{}}
	if repo != "" {
		o.repos[repo] = struct{}{}
	}
	s.idx[digest] = o
	s.used += size
}

// Remove deletes an object unless it is being read. Returns bytes freed.
func (s *Store) Remove(digest string) int64 {
	s.mu.Lock()
	o, ok := s.idx[digest]
	if !ok || s.inUse[digest] > 0 {
		s.mu.Unlock()
		return 0
	}
	delete(s.idx, digest)
	s.used -= o.size
	s.mu.Unlock()
	p := s.path(o.manifest, digest)
	_ = os.Remove(p)
	if o.manifest {
		_ = os.Remove(p + ".type")
	}
	return o.size
}

// Candidate is an eviction candidate snapshot.
type Candidate struct {
	Digest   string
	Manifest bool
	Size     int64
	Stored   time.Time
	LastUsed time.Time
	Repos    []string
}

// Snapshot returns all objects not currently being read.
func (s *Store) Snapshot() []Candidate {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Candidate, 0, len(s.idx))
	for _, o := range s.idx {
		if s.inUse[o.digest] > 0 {
			continue
		}
		c := Candidate{Digest: o.digest, Manifest: o.manifest, Size: o.size, Stored: o.stored, LastUsed: o.lastUsed}
		for r := range o.repos {
			c.Repos = append(c.Repos, r)
		}
		sort.Strings(c.Repos)
		out = append(out, c)
	}
	return out
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func writeAtomic(tmpDir, dst string, b []byte) error {
	f, err := os.CreateTemp(tmpDir, "obj-")
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		_ = os.Remove(f.Name())
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	if err := os.Rename(f.Name(), dst); err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	return nil
}

var _ io.Writer = (*BlobWriter)(nil)
