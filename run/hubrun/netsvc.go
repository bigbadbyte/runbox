package hubrun

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/hub"
)

// NetworkServices is the default Services: each service is a sibling
// sandbox of the job's profile that runs its image's own init and joins
// the job sandbox's network (hub start.networkOf), so the job reaches it
// on 127.0.0.1 and by its key (hub start.hosts on the job). The profile
// must allow the service images (override "image").
type NetworkServices struct {
	Hub     Sandboxes
	Client  string
	Profile string
}

var _ Services = NetworkServices{}

// Start implements Services: one at a time, each healthy before the next.
func (n NetworkServices) Start(ctx context.Context, job hub.Handle, name string, svcs []Service) ([]Started, error) {
	var out []Started
	for i, s := range svcs {
		j := hub.Job{APIVersion: hub.APIVersion, Kind: hub.KindJob, Mode: hub.ModeExec, Profile: n.Profile,
			Name: serviceName(name, i, s.Key), Agent: hub.Agent{Env: s.Env},
			Start: hub.StartPart{Image: s.Image, Service: true, NetworkOf: string(job), Mounts: s.Mounts,
				ImageAuth: s.Auth, Resources: s.Resources}}
		h, _, err := n.Hub.Create(ctx, n.Client, j)
		if err != nil {
			return out, fmt.Errorf("service %s: %w", s.Key, err)
		}
		out = append(out, Started{Key: s.Key, Handle: h, Ports: s.Ports})
		if err := n.wait(ctx, h, s.Health); err != nil {
			return out, fmt.Errorf("service %s: %w", s.Key, err)
		}
	}
	return out, nil
}

// Stop implements Services.
func (n NetworkServices) Stop(ctx context.Context, started []Started) {
	for _, s := range started {
		_ = n.Hub.Delete(ctx, n.Client, s.Handle) // the hub retries removals, and sweeps services of a gone job
	}
}

// serviceName is "<name>-svc-<key>", or "<name>-svc-<i>" when the key
// doesn't fit a hub name (≤ 31 chars of [A-Za-z0-9_-]).
func serviceName(name string, i int, key string) string {
	if n := name + "-svc-" + key; len(n) <= 31 && !strings.Contains(key, ".") {
		return n
	}
	return name + "-svc-" + strconv.Itoa(i)
}

// ErrUnhealthy: a service's health command kept failing.
var ErrUnhealthy = errors.New("hubrun: service unhealthy")

// wait runs the health command until it succeeds: failures during the
// start period don't count; then Retries failures in a row end it.
func (n NetworkServices) wait(ctx context.Context, h hub.Handle, hc Health) error {
	if hc.Cmd == "" {
		return nil
	}
	start, fails := time.Now(), 0
	for {
		code, err := n.probe(ctx, h, hc)
		if err == nil && code == 0 {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Since(start) >= hc.StartPeriod {
			if fails++; fails >= hc.Retries {
				return fmt.Errorf("%w: %q failed %d times (exit %d, %v)", ErrUnhealthy, hc.Cmd, fails, code, err)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(hc.Interval):
		}
	}
}

// probe runs the health command once, within its timeout.
func (n NetworkServices) probe(ctx context.Context, h hub.Handle, hc Health) (int, error) {
	pctx, cancel := context.WithTimeout(ctx, hc.Timeout)
	defer cancel()
	p, err := n.Hub.Exec(pctx, n.Client, h, sandbox.ProcessSpec{Args: []string{"sh", "-c", hc.Cmd}})
	if err != nil {
		return -1, err
	}
	st, err := p.Wait(pctx)
	return st.Code, err
}
