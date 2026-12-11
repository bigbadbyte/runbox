package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/notify"
	"github.com/bigbadbyte/runbox/control/store"
)

// syncBuf is a goroutine-safe buffer that calls onServe when the server
// says it serves.
type syncBuf struct {
	mu      sync.Mutex
	b       bytes.Buffer
	onServe func(addr string)
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, addr, ok := strings.Cut(string(p), "serving on "); ok && s.onServe != nil {
		go s.onServe(strings.Fields(addr)[0])
	}
	return s.b.Write(p)
}

func (s *syncBuf) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func tokensFile(t *testing.T) (string, string) {
	t.Helper()
	var out bytes.Buffer
	if code := Root().Run(context.Background(), []string{"server", "token", "me", "runs:read", "runs:write"},
		IO{Stdout: &out, Stderr: io.Discard}); code != ExitOK {
		t.Fatal(code)
	}
	tok, line, _ := strings.Cut(strings.TrimSpace(out.String()), "\n")
	path := t.TempDir() + "/tokens"
	if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return tok, path
}

// `runbox server start -runner local` runs a submitted workflow.
func TestServerStart(t *testing.T) {
	tok, tokens := tokensFile(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var state string
	var noRun api.Error
	signed := make(chan bool, 1)
	notified := make(chan bool, 1)
	errb := &syncBuf{onServe: func(addr string) {
		defer cancel()
		state = submitAndWait(t, "http://"+addr, tok)
		_ = httpJSON("GET http://"+addr+"/api/v1/runs/x/artifacts", tok, nil, &noRun)
		select { // stopping the server first would cancel the delivery
		case ok := <-signed:
			notified <- ok
		case <-time.After(30 * time.Second):
		}
	}}
	logs := t.TempDir()
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		signed <- r.Header.Get(notify.SignatureHeader) == notify.Sign([]byte("k"), body)
	}))
	defer hook.Close()
	key := t.TempDir() + "/notify.key"
	_ = os.WriteFile(key, []byte("k\n"), 0o600)
	code := Root().Run(ctx, []string{"server", "start", "-listen", "127.0.0.1:0", "-tokens", tokens, "-runner", "local",
		"-workdir", t.TempDir(), "-run-timeout", "1m", "-hooks", hooksFile(t), "-logs", logs, "-artifacts", t.TempDir(), "-oidc", oidcFile(t),
		"-notify-url", hook.URL, "-notify-key", key, "-environments", envsFile(t), "-native=false"}, IO{Stdout: io.Discard, Stderr: errb})
	if code != ExitOK || state != "succeeded" || !strings.Contains(errb.String(), "1 workers") {
		t.Fatal(code, state, errb.String())
	}
	if noRun.Code != "not-found" {
		t.Fatal("-artifacts: an unknown run's artifacts:", noRun)
	}
	select {
	case ok := <-notified:
		if !ok {
			t.Fatal("notification not signed")
		}
	default:
		t.Fatal("no notification (delivery failed?):", errb.String())
	}
	if runs, _ := os.ReadDir(logs); len(runs) != 1 {
		t.Fatal("no log files:", runs)
	}
}

func oidcFile(t *testing.T) string {
	p := t.TempDir() + "/oidc.json"
	_ = os.WriteFile(p, []byte(`{"issuer": "https://id.example", "audience": "runbox",
		"rules": [{"claim": "groups", "value": "ci", "scopes": ["runs:read"]}]}`), 0o600)
	return p
}

func envsFile(t *testing.T) string {
	p := t.TempDir() + "/envs.json"
	_ = os.WriteFile(p, []byte(`{"prod": {"branches": ["main"], "reviewers": ["ops"]}}`), 0o600)
	return p
}

func hooksFile(t *testing.T) string {
	p := t.TempDir() + "/hooks.json"
	_ = os.WriteFile(p, []byte(`{"gh": {"forge": "github", "secret": "s"}}`), 0o600)
	return p
}

func submitAndWait(t *testing.T, base, tok string) string {
	body, _ := json.Marshal(api.SubmitRequest{Workflow: "ci", Source: good})
	var run api.RunJSON
	if err := httpJSON("POST "+base+"/api/v1/runs", tok, body, &run); err != nil {
		t.Error(err)
		return ""
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if err := httpJSON("GET "+base+"/api/v1/runs/"+run.ID, tok, nil, &run); err != nil || store.State(run.State).Final() {
			break
		}
	}
	return run.State
}

func httpJSON(call, tok string, body []byte, out any) error {
	method, url, _ := strings.Cut(call, " ")
	req, _ := http.NewRequest(method, url, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(out)
}

func TestServerStartErrors(t *testing.T) {
	_, tokens := tokensFile(t)
	bad := t.TempDir() + "/bad"
	_ = os.WriteFile(bad, []byte("x y z\n"), 0o600)
	for name, c := range map[string]struct {
		args []string
		code int
		want string
	}{
		"no tokens":    {nil, ExitUsage, "usage"},
		"extra":        {[]string{"-tokens", tokens, "x"}, ExitUsage, "usage"},
		"run timeout":  {[]string{"-tokens", tokens, "-run-timeout", "-1s"}, ExitUsage, "usage"},
		"bad flag":     {[]string{"-bogus"}, ExitUsage, ""},
		"help":         {[]string{"-h"}, ExitOK, "-store"},
		"tokens file":  {[]string{"-tokens", "/nonexistent"}, ExitFail, "nonexistent"},
		"tokens parse": {[]string{"-tokens", bad}, ExitFail, "-tokens: tokens line 1"},
		"store":        {[]string{"-tokens", tokens, "-store", "nope"}, ExitFail, `-store "nope"`},
		"runner":       {[]string{"-tokens", tokens, "-runner", "nope"}, ExitFail, `-runner "nope"`},
		"hooks":        {[]string{"-tokens", tokens, "-hooks", bad}, ExitFail, "-hooks: hooks file"},
		"environments": {[]string{"-tokens", tokens, "-environments", bad}, ExitFail, "-environments: environments file"},
		"notify key":   {[]string{"-tokens", tokens, "-notify-key", bad}, ExitFail, "-notify-key needs -notify-url"},
		"notify url":   {[]string{"-tokens", tokens, "-notify-url", "ftp://x"}, ExitFail, `-notify-url "ftp://x"`},
		"notify file":  {[]string{"-tokens", tokens, "-notify-url", "http://x", "-notify-key", "/nonexistent"}, ExitFail, "-notify-key: "},
		"listen":       {[]string{"-tokens", tokens, "-listen", "256.0.0.1:1"}, ExitFail, "256.0.0.1"},
		"oidc file":    {[]string{"-tokens", tokens, "-oidc", "/nonexistent"}, ExitFail, "nonexistent"},
		"oidc config":  {[]string{"-tokens", tokens, "-oidc", bad}, ExitFail, "-oidc: oidc config"},
	} {
		var errb bytes.Buffer
		code := Root().Run(context.Background(), append([]string{"server", "start"}, c.args...), IO{Stdout: io.Discard, Stderr: &errb})
		if code != c.code || !strings.Contains(errb.String(), c.want) {
			t.Errorf("%s: %d %s", name, code, errb.String())
		}
	}
}

func TestStoreRegistry(t *testing.T) {
	RegisterStore("test-broken", func(context.Context, string) (store.Store, func() error, error) {
		return nil, nil, errors.New("broken")
	})
	if _, _, err := openStore(context.Background(), "test-broken:x"); err == nil || !strings.Contains(err.Error(), "-store test-broken: broken") {
		t.Fatal(err)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("duplicate store accepted")
		}
	}()
	RegisterStore("memory", nil)
}

func TestServerCmdDefaults(t *testing.T) {
	// The zero serverCmd uses os.ReadFile and net.Listen.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	_, tokens := tokensFile(t)
	ctx, cancel := context.WithCancel(context.Background())
	errb := &syncBuf{onServe: func(string) { cancel() }}
	if code := (serverCmd{}).Run(ctx, []string{"-listen", addr, "-tokens", tokens}, IO{Stderr: errb}); code != ExitOK {
		t.Fatal(code, errb.String())
	}
}

func TestTokenCmd(t *testing.T) {
	for _, c := range []struct {
		args []string
		code int
	}{{nil, ExitUsage}, {[]string{"me"}, ExitUsage}, {[]string{"-bogus"}, ExitUsage}, {[]string{"me", "runs:admin"}, ExitFail}} {
		if code := Root().Run(context.Background(), append([]string{"server", "token"}, c.args...),
			IO{Stdout: io.Discard, Stderr: io.Discard}); code != c.code {
			t.Errorf("%v: %d", c.args, code)
		}
	}
}
