// Package hostsvc talks to the host services over their unix control
// sockets: the registry cache (rfc GHA-006) and the runner DNS forwarder (rfc
// GHA-018), served by package services (`sandbox-adapter-gha dns` /
// `registry-cache`, own units) or by gha-scaleset's gha-dns /
// gha-registry-cache. The adapter daemon only talks to them; it never serves
// them in its own process. The clients are ported from
// gha-scaleset 0.23.0 (internal/regcache, internal/dnsfwd, internal/rebind);
// that control API is unchanged since 0.21.1.
package hostsvc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// sock is an HTTP client on a unix socket. host names the service in
// request URLs and what in errors.
type sock struct {
	hc         *http.Client
	host, what string
}

func newSock(path, host, what string, timeout time.Duration) sock {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}}
	return sock{hc: &http.Client{Transport: tr, Timeout: timeout}, host: host, what: what}
}

// do sends body (JSON; nil = none) and fails on a non-2xx answer.
func (s sock) do(ctx context.Context, method, path string, body any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+s.host+path, rd)
	if err != nil {
		return err
	}
	resp, err := s.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s %s %s: %d %s", s.what, method, path, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

// Loop runs a function now and then every Every (or on Kick) until ctx
// ends. Down is called when it starts failing, Up when it works again
// (gha-scaleset logs only state changes); either may be nil.
type Loop struct {
	Every time.Duration
	Kick  <-chan struct{}
	Down  func(error)
	Up    func()
}

// Run runs fn in the loop.
func (l Loop) Run(ctx context.Context, fn func(context.Context) error) {
	t := time.NewTicker(l.Every)
	defer t.Stop()
	ok := true
	for {
		err := fn(ctx)
		switch {
		case err != nil && ok && ctx.Err() == nil:
			ok = false
			if l.Down != nil {
				l.Down(err)
			}
		case err == nil && !ok:
			ok = true
			if l.Up != nil {
				l.Up()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-l.Kick:
		}
	}
}
