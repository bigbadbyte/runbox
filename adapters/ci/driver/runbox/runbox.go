// Package runbox is the CI driver for runbox's own control plane (RFC 005
// slice 5b, QUESTIONS.md Q28): the host daemon scales sandboxes for runs
// queued on a runbox server. The pool's token (scope pools:run) registers
// a single-use runner per sandbox; the sandbox runs
// `runbox worker -once`, which leases one run with that runner's token.
package runbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/client"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
)

// Name of this driver in config (driver: runbox).
const Name = "runbox"

// Contract is the runner-image contract label value this driver needs: the
// image runs `runbox worker -once -runner <r>` with the registration's env.
const Contract = "runbox/v1"

// The env a runner sandbox gets (Registration.Env).
const (
	EnvServer = "RUNBOX_SERVER"
	EnvToken  = "RUNBOX_TOKEN"
	EnvName   = "RUNBOX_NAME"
)

func init() { ci.Register(driver{}) }

type driver struct{}

func (driver) Name() string { return Name }

// Init is a runbox/v1 image's runner: one run, then the sandbox ends.
var Init = []string{"/usr/local/bin/runbox", "worker", "-once", "-runner", "local", "-workdir", "/tmp"}

func (driver) Image() ci.ImageContract { return ci.ImageContract{Contract: Contract, Init: Init} }

// Open checks the server accepts the pool token (it reads the pool status);
// it registers nothing.
func (driver) Open(ctx context.Context, spec ci.PoolSpec) (ci.Pool, error) {
	if spec.Credentials.Token == "" {
		return nil, errors.New("runbox: token required (scope pools:run)")
	}
	p := &Pool{spec: spec, client: &client.Client{Base: spec.URL, Token: spec.Credentials.Token}}
	if _, err := p.status(ctx); err != nil {
		return nil, fmt.Errorf("runbox: %s: %w", spec.URL, err)
	}
	return p, nil
}

// Pool is one profile's pool of runners on a runbox server.
type Pool struct {
	spec   ci.PoolSpec
	client *client.Client
	// Poll is how often Run reads the pool status (0: 5s).
	Poll time.Duration

	mu      sync.Mutex
	started map[string]bool // runner names reported Started
}

// Info implements ci.Pool.
func (p *Pool) Info() ci.PoolInfo {
	return ci.PoolInfo{Driver: Name, Name: p.spec.Name, Labels: p.spec.Labels}
}

// offer is what each of the pool's runners serves: its labels, within its
// sandbox's limits (runs needing more never go to this pool).
func (p *Pool) offer(name string) sched.Offer {
	c := p.spec.Capacity
	return sched.Offer{Worker: name, Labels: p.spec.Labels, Capacity: sched.Resources{CPUs: c.CPUs, MemoryMB: c.MemoryMB, DiskMB: c.DiskMB}}
}

func (p *Pool) status(ctx context.Context) (api.PoolStatus, error) {
	return p.client.PoolStatus(ctx, p.offer(""))
}

// Run reports the pool's demand and its runners' runs every Poll until ctx
// ends; a runner whose run ended is reported Completed and revoked.
func (p *Pool) Run(ctx context.Context, h ci.Handler) error {
	poll := p.Poll
	if poll <= 0 {
		poll = 5 * time.Second
	}
	for {
		if err := p.tick(ctx, h); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(poll):
		}
	}
}

// tick reads the status once and delivers it as one event.
func (p *Pool) tick(ctx context.Context, h ci.Handler) error {
	st, err := p.status(ctx)
	if err != nil {
		return err
	}
	ev, done := p.event(st)
	if err := h.HandleEvent(ctx, ev); err != nil {
		return err
	}
	// The runs ended: revoke their runners even if ctx ended meanwhile.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	for _, r := range done {
		if err := p.client.Revoke(rctx, r.ID); err != nil {
			return err
		}
		p.mu.Lock()
		delete(p.started, r.Name)
		p.mu.Unlock()
	}
	return nil
}

// event turns a status into an event; done are the runners it completes.
func (p *Pool) event(st api.PoolStatus) (ci.Event, []api.PoolRunner) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started == nil {
		p.started = map[string]bool{}
	}
	ev := ci.Event{Demand: st.Demand}
	var done []api.PoolRunner
	for _, r := range st.Runners {
		if r.Run == "" {
			continue
		}
		rj := ci.RunnerJob{Runner: r.Name, Job: ci.Job{ID: r.Run, Name: r.Workflow, RunID: r.Run}}
		if !p.started[r.Name] {
			p.started[r.Name] = true
			ev.Started = append(ev.Started, rj)
		}
		if store.State(r.State).Final() {
			rj.Result = result(r.State)
			ev.Completed = append(ev.Completed, rj)
			done = append(done, r)
		}
	}
	return ev, done
}

// result is a run's final state in the CI vocabulary.
func result(state string) string {
	switch store.State(state) {
	case store.Succeeded:
		return "success"
	case store.Failed:
		return "failure"
	}
	return strings.ReplaceAll(state, "-", "_")
}

// Accept implements ci.Pool: runners lease runs themselves.
func (p *Pool) Accept(context.Context, []string) error { return nil }

// Register registers a single-use runner; its sandbox gets the server URL,
// the runner's own token and name.
func (p *Pool) Register(ctx context.Context, name string) (ci.Registration, error) {
	reg, err := p.client.Register(ctx, p.offer(name))
	if err != nil {
		return ci.Registration{}, err
	}
	return ci.Registration{ID: reg.ID, Env: map[string]string{EnvServer: p.spec.URL, EnvToken: reg.Token, EnvName: name}}, nil
}

// Revoke implements ci.Pool.
func (p *Pool) Revoke(ctx context.Context, id string) error { return p.client.Revoke(ctx, id) }

// Delete revokes all of the pool's runners.
func (p *Pool) Delete(ctx context.Context) error {
	st, err := p.status(ctx)
	if err != nil {
		return err
	}
	for _, r := range st.Runners {
		if err := p.client.Revoke(ctx, r.ID); err != nil {
			return err
		}
	}
	return nil
}
