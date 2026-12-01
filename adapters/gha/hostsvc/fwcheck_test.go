package hostsvc

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/netfw"
)

// chain is a fake iptables -S whose GHA-CI-IN contents tests change.
type chain struct {
	mu    sync.Mutex
	rules string
	err   error
	reads int
}

func (c *chain) run(args ...string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	return c.rules, c.err
}

func (c *chain) set(rules string) {
	c.mu.Lock()
	c.rules = rules
	c.mu.Unlock()
}

var want = []netfw.Rule{{"-A", netfw.ChainHost, "-d", "10.213.0.1", "-p", "udp", "--dport", "53", "-j", "RETURN"}}

// recorder collects OK results.
type recorder struct {
	mu  sync.Mutex
	oks []bool
}

func (r *recorder) ok(v bool) { r.mu.Lock(); r.oks = append(r.oks, v); r.mu.Unlock() }

func (r *recorder) seen() []bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]bool(nil), r.oks...)
}

func (r *recorder) waitLen(t *testing.T, n int) []bool {
	t.Helper()
	for range 400 {
		if got := r.seen(); len(got) >= n {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("fewer than %d checks: %v", n, r.seen())
	return nil
}

// A removed rule reports false, a restored one true again; rules are
// only read, never written.
func TestFirewallCheckDrift(t *testing.T) {
	c := &chain{rules: "-N GHA-CI-IN\n" + strings.Join(want[0], " ") + "\n"}
	r := &recorder{}
	ctx, cancel := context.WithCancel(bg)
	done := make(chan struct{})
	go func() {
		FirewallCheck{IPT: c.run, Want: want, Every: 5 * time.Millisecond, OK: r.ok, Log: slog.New(slog.DiscardHandler)}.Run(ctx)
		close(done)
	}()
	if got := r.waitLen(t, 1); !got[0] {
		t.Fatalf("installed rule reported missing: %v", got)
	}
	c.set("-N GHA-CI-IN\n")
	for got := r.waitLen(t, 2); got[len(got)-1]; got = r.waitLen(t, len(got)+1) {
	}
	c.set("-N GHA-CI-IN\n" + strings.Join(want[0], " ") + "\n")
	for got := r.waitLen(t, 2); !got[len(got)-1]; got = r.waitLen(t, len(got)+1) {
	}
	cancel()
	<-done
}

// An unreadable chain turns the check off without a result; no rules or
// no metric hook are fine.
func TestFirewallCheckOff(t *testing.T) {
	c := &chain{err: errors.New("permission denied (you must be root)")}
	r := &recorder{}
	FirewallCheck{IPT: c.run, Want: want, Every: time.Millisecond, OK: r.ok, Log: slog.New(slog.DiscardHandler)}.Run(bg)
	if len(r.seen()) != 0 || c.reads != 1 {
		t.Fatalf("results %v reads %d", r.seen(), c.reads)
	}
	FirewallCheck{IPT: c.run, Every: time.Millisecond}.Run(bg) // no rules: returns at once
	c.err = nil
	ctx, cancel := context.WithCancel(bg)
	cancel()
	FirewallCheck{IPT: c.run, Want: want, Every: time.Millisecond, Log: slog.New(slog.DiscardHandler)}.Run(ctx)
}
