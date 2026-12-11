package server

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/api/tokentest"
)

func TestTokenFileContract(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tokens")
	_ = os.WriteFile(p, []byte("# API tokens\n"), 0o600)
	tokentest.Contract(t, &TokenFile{Path: p}, "nope")
	b, _ := os.ReadFile(p)
	if !strings.HasPrefix(string(b), "# API tokens\nci ") || strings.Count(string(b), "\n") != 2 {
		t.Fatalf("%q", b)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode())
	}
}

// A file without a final newline gets one before the new line.
func TestTokenFileAppend(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tokens")
	_, line, _ := NewToken("a", []api.Scope{api.ScopeRead})
	_ = os.WriteFile(p, []byte(line), 0o600)
	if _, err := (&TokenFile{Path: p}).Issue(context.Background(), "b", []api.Scope{api.ScopeRead}); err != nil {
		t.Fatal(err)
	}
	if toks, _, err := (&TokenFile{Path: p}).read(); err != nil || len(toks) != 2 {
		t.Fatal(toks, err)
	}
}

func TestTokenFileErrors(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	missing := &TokenFile{Path: filepath.Join(dir, "none", "tokens")}
	if _, err := missing.List(ctx); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := missing.Issue(ctx, "a", []api.Scope{api.ScopeRead}); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if err := missing.Revoke(ctx, "a"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	bad := filepath.Join(dir, "bad")
	_ = os.WriteFile(bad, []byte("x y z\n"), 0o600)
	if _, err := (&TokenFile{Path: bad}).List(ctx); err == nil || !strings.Contains(err.Error(), "tokens line 1") {
		t.Fatal(err)
	}
	r := tokenRequest("rbx_x")
	if _, err := (&TokenFile{Path: bad}).Authenticate(r); !errors.Is(err, api.ErrUnauthenticated) {
		t.Fatal(err)
	}
	if err := (&TokenFile{Path: dir}).write(nil); err == nil {
		t.Fatal("renamed over a directory")
	}
	if err := (&TokenFile{Path: filepath.Join(dir, "gone", "x")}).write(nil); err == nil {
		t.Fatal("no directory")
	}
}

func tokenRequest(tok string) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	return r
}
