package trigger

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

const (
	pushBody = `{"ref":"refs/heads/main","after":"abc","repository":{"full_name":"o/r"},"sender":{"login":"me"},
"commits":[{"added":["a.go"],"removed":[],"modified":["docs/x.md"]}]}`
	forkPR = `{"action":"opened","repository":{"full_name":"o/r"},
"pull_request":{"head":{"ref":"feat","sha":"def","repo":{"full_name":"evil/r"}},"base":{"ref":"main"}}}`
	ownPR = `{"action":"opened","repository":{"full_name":"o/r"},
"pull_request":{"head":{"ref":"feat","sha":"def","repo":{"full_name":"o/r"}},"base":{"ref":"main"}}}`
	onPR = `on:
  pull_request:
  pull_request_target:
jobs:
  a: {runs-on: x, steps: [{run: "true"}]}
`
)

func sign(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func delivery(event, id, secret, body string) http.Header {
	h := http.Header{}
	h.Set("X-GitHub-Event", event)
	if id != "" {
		h.Set("X-GitHub-Delivery", id)
	}
	h.Set("X-Hub-Signature-256", sign(secret, body))
	return h
}

func hooksFixture(t *testing.T) (Webhooks, *fakeSubmit) {
	t.Helper()
	sub := &fakeSubmit{}
	hooks := StaticHooks{"gh": {Forge: "github", Secret: "s3cret"}, "other": {Forge: "gitea", Secret: "x"},
		"only-pr": {Forge: "github", Secret: "pr-secret", Workflows: []string{"pr"}}}
	return Webhooks{Hooks: hooks, Registry: registry(t, map[string]string{"push": onPush, "pr": onPR, "nightly": hourly}), Submit: sub}, sub
}

// A signed push fires the matching workflow once per delivery.
func TestDeliverPush(t *testing.T) {
	w, sub := hooksFixture(t)
	ids, err := w.Deliver(bg, "github", delivery("push", "d1", "s3cret", pushBody), []byte(pushBody))
	if err != nil || len(ids) != 1 || sub.count() != 1 {
		t.Fatal(ids, err, sub.fires)
	}
	checkPushFire(t, sub.fires[0])
	again, err := w.Deliver(bg, "github", delivery("push", "d1", "s3cret", pushBody), []byte(pushBody))
	if err != nil || len(again) != 1 || again[0] != ids[0] || sub.count() != 1 {
		t.Fatal("redelivery:", again, err)
	}
	noID, _ := w.Deliver(bg, "github", delivery("push", "", "s3cret", pushBody), []byte(pushBody))
	if len(noID) != 1 || noID[0] == ids[0] {
		t.Fatal("no delivery ID:", noID)
	}
}

func checkPushFire(t *testing.T, f Fire) {
	t.Helper()
	gh := f.Payload
	if f.Workflow != "push" || f.Event != "push" || f.Untrusted || gh["sha"] != "abc" || gh["ref"] != "refs/heads/main" ||
		gh["actor"] != "me" || gh["repository"] != "o/r" || gh["event"].(map[string]any)["after"] != "abc" {
		t.Fatalf("%+v", f)
	}
}

// A fork pull request runs pull_request untrusted; pull_request_target
// (the base's workflow) trusted. A hook limited to some workflows fires
// only those.
func TestDeliverPullRequest(t *testing.T) {
	w, sub := hooksFixture(t)
	if _, err := w.Deliver(bg, "github", delivery("pull_request", "d2", "pr-secret", forkPR), []byte(forkPR)); err != nil {
		t.Fatal(err)
	}
	if sub.count() != 2 || sub.fires[0].Event != "pull_request" || !sub.fires[0].Untrusted ||
		sub.fires[1].Event != "pull_request_target" || sub.fires[1].Untrusted || sub.fires[0].Payload["head_ref"] != "feat" {
		t.Fatalf("%+v", sub.fires)
	}
	if _, err := w.Deliver(bg, "github", delivery("pull_request", "d3", "s3cret", ownPR), []byte(ownPR)); err != nil {
		t.Fatal(err)
	}
	if sub.count() != 4 || sub.fires[2].Untrusted {
		t.Fatalf("own PR: %+v", sub.fires[2:])
	}
}

func TestDeliverRefused(t *testing.T) {
	w, sub := hooksFixture(t)
	for name, c := range map[string]struct {
		forge string
		h     http.Header
		body  string
		want  error
	}{
		"unknown forge":  {"nope", delivery("push", "d", "s3cret", pushBody), pushBody, ErrUnknownForge},
		"wrong secret":   {"github", delivery("push", "d", "guess", pushBody), pushBody, ErrSignature},
		"other forge":    {"github", delivery("push", "d", "x", pushBody), pushBody, ErrSignature},
		"altered body":   {"github", delivery("push", "d", "s3cret", pushBody), pushBody + " ", ErrSignature},
		"no signature":   {"github", http.Header{"X-Github-Event": {"push"}}, pushBody, ErrSignature},
		"bad hex":        {"github", http.Header{"X-Hub-Signature-256": {"sha256=zz"}}, pushBody, ErrSignature},
		"bad json":       {"github", delivery("push", "d", "s3cret", "{"), "{", nil},
		"pr without pr":  {"github", delivery("pull_request", "d", "s3cret", "{}"), "{}", nil},
		"ping":           {"github", delivery("ping", "d", "s3cret", "{}"), "{}", errNone},
		"deleted branch": {"github", delivery("push", "d", "s3cret", `{"deleted":true}`), `{"deleted":true}`, errNone},
	} {
		ids, err := w.Deliver(bg, c.forge, c.h, []byte(c.body))
		switch {
		case c.want == errNone:
			if err != nil || len(ids) != 0 {
				t.Errorf("%s: %v %v", name, ids, err)
			}
		case c.want == nil && err == nil, c.want != nil && !errors.Is(err, c.want):
			t.Errorf("%s: %v", name, err)
		}
	}
	if sub.count() != 0 {
		t.Fatal(sub.fires)
	}
}

var errNone = errors.New("no error, nothing fired")

func TestDeliverFaults(t *testing.T) {
	w, _ := hooksFixture(t)
	body := []byte(pushBody)
	w.Submit = &fakeSubmit{err: errors.New("full")}
	if _, err := w.Deliver(bg, "github", delivery("push", "d", "s3cret", pushBody), body); err == nil {
		t.Fatal("submit error dropped")
	}
	w.Registry = failingReg{}
	if _, err := w.Deliver(bg, "github", delivery("push", "d", "s3cret", pushBody), body); err == nil {
		t.Fatal("registry error dropped")
	}
	if _, err := w.Deliver(bg, "github", delivery("pull_request", "d", "pr-secret", ownPR), []byte(ownPR)); err == nil {
		t.Fatal("registry error dropped (named workflows)")
	}
	w.Hooks = HookFile{Path: filepath.Join(t.TempDir(), "none")}
	if _, err := w.Deliver(bg, "github", delivery("push", "d", "s3cret", pushBody), body); err == nil {
		t.Fatal("hooks error dropped")
	}
}

func TestHookFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "hooks.json")
	_ = os.WriteFile(p, []byte(`{"gh": {"forge": "github", "secret": "s", "workflows": ["ci"]}}`), 0o600)
	hs, err := HookFile{Path: p}.Hooks(bg)
	if err != nil || hs["gh"].Secret != "s" || hs["gh"].Workflows[0] != "ci" {
		t.Fatal(hs, err)
	}
	_ = os.WriteFile(p, []byte(`[`), 0o600)
	if _, err := (HookFile{Path: p}).Hooks(bg); err == nil {
		t.Fatal("bad file read")
	}
}
