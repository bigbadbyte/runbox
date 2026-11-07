package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type fakeGW struct {
	mu    sync.Mutex
	calls []string
	creds map[string]string // registry -> user
	tok   string
}

func (f *fakeGW) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	if r.Header.Get("X-Runner-Token") != f.tok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/_gha/creds":
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		f.creds[hostOf(b["registry"])] = b["username"] // the real registry cache normalizes too
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/_gha/creds/"):
		delete(f.creds, strings.TrimPrefix(r.URL.Path, "/_gha/creds/"))
	}
	w.WriteHeader(http.StatusNoContent)
}

func setup(t *testing.T, gwURL, tok string) string {
	t.Helper()
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("GHA_CREDSTORE", "")
	t.Setenv("GHA_REGISTRY_CACHE_URL", "")
	t.Setenv("GHA_REGISTRY_CACHE_TOKEN", "")
	if gwURL != "" {
		d := filepath.Join(h, ".config", "gha")
		_ = os.MkdirAll(d, 0o700)
		_ = os.WriteFile(filepath.Join(d, "registry-cache.env"), []byte("GHA_REGISTRY_CACHE_URL="+gwURL+"\nGHA_REGISTRY_CACHE_TOKEN="+tok+"\n"), 0o600)
	}
	return h
}

func TestStoreGetEraseRelays(t *testing.T) {
	gw := &fakeGW{creds: map[string]string{}, tok: "runnerTOKEN1234567890"}
	srv := httptest.NewServer(gw)
	defer srv.Close()
	h := setup(t, srv.URL, gw.tok)

	in := `{"ServerURL":"https://ghcr.io","Username":"bot","Secret":"s3cret"}`
	if err := run("store", []byte(in), io.Discard); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run("get", []byte("https://ghcr.io"), &out); err != nil {
		t.Fatal(err)
	}
	var e entry
	_ = json.Unmarshal(out.Bytes(), &e)
	if e.Username != "bot" || e.Secret != "s3cret" {
		t.Fatalf("get: %+v", e)
	}
	if gw.creds["ghcr.io"] != "bot" {
		t.Fatalf("not relayed: %v (calls %v)", gw.creds, gw.calls)
	}
	out.Reset()
	if err := run("list", nil, &out); err != nil || !strings.Contains(out.String(), `"https://ghcr.io":"bot"`) {
		t.Fatalf("list: %q %v", out.String(), err)
	}
	if err := run("erase", []byte("https://ghcr.io"), io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := run("get", []byte("https://ghcr.io"), io.Discard); !errors.Is(err, errNotFound) {
		t.Fatalf("after erase: %v", err)
	}
	if len(gw.creds) != 0 || gw.calls[len(gw.calls)-1] != "DELETE /_gha/creds/ghcr.io" {
		t.Fatalf("erase not relayed: %v", gw.calls)
	}
	st, _ := os.Stat(filepath.Join(h, ".docker", "gha-credstore.json"))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("store file mode %v", st.Mode().Perm())
	}
	log, _ := os.ReadFile(filepath.Join(h, ".docker", "gha-credstore.log"))
	if strings.Contains(string(log), "s3cret") {
		t.Fatal("secret in helper log")
	}
}

func TestNoCacheIsPlainStore(t *testing.T) {
	setup(t, "", "")
	if err := run("store", []byte(`{"ServerURL":"docker.io","Username":"u","Secret":"p"}`), io.Discard); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run("get", []byte("docker.io"), &out); err != nil || !strings.Contains(out.String(), `"Username":"u"`) {
		t.Fatalf("plain store: %q %v", out.String(), err)
	}
}

func TestCacheDownNeverFailsLogin(t *testing.T) {
	h := setup(t, "http://127.0.0.1:1", "tokenTOKENtokenTOKEN")
	if err := run("store", []byte(`{"ServerURL":"ghcr.io","Username":"u","Secret":"p"}`), io.Discard); err != nil {
		t.Fatalf("login must succeed with the registry cache down: %v", err)
	}
	log, _ := os.ReadFile(filepath.Join(h, ".docker", "gha-credstore.log"))
	if !strings.Contains(string(log), "relay POST /_gha/creds failed") {
		t.Fatalf("failure not logged: %s", log)
	}
}

func TestBadInput(t *testing.T) {
	setup(t, "", "")
	if err := run("store", []byte("nope"), io.Discard); err == nil {
		t.Fatal("bad input accepted")
	}
	if err := run("frobnicate", nil, io.Discard); err == nil {
		t.Fatal("unknown command accepted")
	}
}
