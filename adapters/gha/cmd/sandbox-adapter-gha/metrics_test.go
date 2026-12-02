package main

import (
	"context"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

// With metrics.listen set, the endpoint serves the scaler's series and turns
// ready after adoption; a taken address fails the start.
func TestRunServesMetrics(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	bg := context.Background()
	if err := run(bg, []string{"-config", writeConfigExtra(t, "", "metrics: {listen: '"+addr+"'}\n")}, &strings.Builder{},
		testDeps(newEngine())); err == nil || !strings.Contains(err.Error(), "metrics") {
		t.Fatalf("taken address: %v", err)
	}
	_ = ln.Close()
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error)
	cfg := writeConfigExtra(t, "", "metrics: {listen: '"+addr+"'}\n")
	e := newEngine()
	e.PutImage(config.DefaultRunnerImage, sandboxtest.Image{ID: "1", Labels: map[string]string{app.LabelOCIVersion: "0.21.1"}})
	logs := &lockedBuf{}
	dp := testDeps(e)
	dp.log = slog.New(slog.NewTextHandler(logs, nil))
	go func() { done <- run(ctx, []string{"-config", cfg}, &strings.Builder{}, dp) }()
	want := []string{`gha_scaleset_runners_started_total{driver="github",profile="root",scale_set="acme"}`,
		`gha_scaleset_runtime_info{confinement="userns",driver="github",profile="root",runtime="sysbox-runc",scale_set="acme"} 1`,
		`gha_scaleset_host_allocatable{resource="cpus"} `}
	ok, body := false, ""
	for range 400 {
		body = get(addr, "/metrics")
		if ok = get(addr, "/readyz") == "ready\n" && containsAll(body, want) && strings.Contains(logs.String(), "imageVersion=0.21.1"); ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatalf("never saw %q and ready:\n%s", want, body)
	}
}

// lockedBuf is a log sink safe for concurrent writers.
type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func containsAll(s string, subs []string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}
