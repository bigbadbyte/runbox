package kv

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// KeySize is the length of a File key: 32 bytes (AES-256), 64 hex digits
// in a key file.
const KeySize = 32

// File is a Store in one JSON file, rewritten whole (atomically, mode 0600)
// on every change. With a Key the file is sealed (AES-256-GCM): without the
// key it reveals nothing but its size. QUESTIONS.md Q29.
type File struct {
	Path string
	Key  []byte // nil: plain JSON (variables); KeySize bytes: sealed (secrets)

	mu sync.Mutex
}

// NewKey makes a random key, hex-encoded for a key file.
func NewKey() string {
	b := make([]byte, KeySize)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return hex.EncodeToString(b)
}

// ParseKey reads a key file's text.
func ParseKey(text string) ([]byte, error) {
	k, err := hex.DecodeString(strings.TrimSpace(text))
	if err != nil || len(k) != KeySize {
		return nil, fmt.Errorf("kv: a key is %d hex digits", 2*KeySize)
	}
	return k, nil
}

func (f *File) Set(_ context.Context, name, value string) error {
	if err := CheckName(name); err != nil {
		return err
	}
	return f.update(func(m map[string]string) { m[name] = value })
}

func (f *File) Delete(_ context.Context, name string) error {
	return f.update(func(m map[string]string) { delete(m, name) })
}

func (f *File) Names(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.load()
	return sortedKeys(m), err
}

func (f *File) Get(_ context.Context, names []string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.load()
	if err != nil {
		return nil, err
	}
	return pick(m, names), nil
}

func (f *File) update(fn func(map[string]string)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.load()
	if err != nil {
		return err
	}
	fn(m)
	return f.save(m)
}

// load reads the file; a missing one is empty.
func (f *File) load() (map[string]string, error) {
	m := map[string]string{}
	b, err := os.ReadFile(f.Path)
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	if f.Key != nil {
		if b, err = f.open(b); err != nil {
			return nil, err
		}
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("kv: %s: %w", f.Path, err)
	}
	return m, nil
}

func (f *File) save(m map[string]string) error {
	b, _ := json.Marshal(m) // a map of strings always marshals
	if f.Key != nil {
		var err error
		if b, err = f.seal(b); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(f.Path), ".kv-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), f.Path) // CreateTemp made it 0600
}

func (f *File) aead() (cipher.AEAD, error) {
	if len(f.Key) != KeySize {
		return nil, fmt.Errorf("kv: the key must be %d bytes", KeySize)
	}
	blk, _ := aes.NewCipher(f.Key) // 32 bytes: never fails
	return cipher.NewGCM(blk)
}

// sealedFormat is the sealed file's format, bound to its contents.
var sealedFormat = []byte("runbox-kv/v1")

// seal is nonce || AES-GCM(plain).
func (f *File) seal(plain []byte) ([]byte, error) {
	g, err := f.aead()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	_, _ = rand.Read(nonce)
	return g.Seal(nonce, nonce, plain, sealedFormat), nil
}

func (f *File) open(b []byte) ([]byte, error) {
	g, err := f.aead()
	if err != nil {
		return nil, err
	}
	if len(b) < g.NonceSize() {
		return nil, fmt.Errorf("kv: %s: not a sealed file", f.Path)
	}
	plain, err := g.Open(nil, b[:g.NonceSize()], b[g.NonceSize():], sealedFormat)
	if err != nil {
		return nil, fmt.Errorf("kv: %s: wrong key or damaged file", f.Path)
	}
	return plain, nil
}
