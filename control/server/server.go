// Package server puts the control plane together (RFC 005 design 1): the
// store, the queue rebuilt from it, the /api/v1 handler and in-process
// workers, behind one HTTP server that shuts down with its context.
package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/env"
	"github.com/bigbadbyte/runbox/control/kv"
	"github.com/bigbadbyte/runbox/control/ledger"
	"github.com/bigbadbyte/runbox/control/notify"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/control/trigger"
	"github.com/bigbadbyte/runbox/control/worker"
	rstore "github.com/bigbadbyte/runbox/run/store"
)

// Config is a server.
type Config struct {
	Store store.Store
	Queue *sched.Queue
	Auth  api.Auth
	// Runners keeps pools' runner registrations (nil: kept in memory); their
	// tokens authenticate after Auth's.
	Runners api.Runners
	// Tokens are the API tokens the admin endpoints list, issue and revoke
	// (nil: those answer 404 no-store); put it in Auth too.
	Tokens  api.TokenStore
	Workers []*worker.Worker // in-process workers (their Queue and Ledger are set here)
	// Vars and Secrets keep the runs' variables and secrets (nil: none, and
	// their endpoints answer 404 no-store).
	Vars, Secrets kv.Store
	// Workflows is the workflow registry (nil: Store, when it is one). With
	// one, its workflows' on.schedule fires (checked every CronEvery; 0: 10s).
	Workflows store.Workflows
	CronEvery time.Duration
	// Hooks are the forge webhooks (nil: /api/v1/hooks answers 404).
	Hooks trigger.Hooks
	// Environments are the deployment environments' rules (nil: none
	// protected; RFC 007).
	Environments env.Environments
	// Notifier is told of each run that ends, in the background (nil: no
	// one); its failures go to Report.
	Notifier notify.Notifier
	// Artifacts keep the runs' artifacts (nil: none).
	Artifacts rstore.Artifacts
	// TLS: both or neither (plain HTTP; keep it on loopback).
	CertFile, KeyFile string
	Report            func(error) // worker errors (nil: dropped)
}

// registry is cfg's workflow registry: Workflows, else the store if it
// keeps workflows too (store.Memory and sqlite do).
func registry(cfg Config) store.Workflows {
	if cfg.Workflows != nil {
		return cfg.Workflows
	}
	reg, _ := cfg.Store.(store.Workflows)
	return reg
}

// startTriggers runs on.schedule (Cron) and on.workflow_run (chain) for
// the registered workflows, if there is a registry.
func startTriggers(ctx context.Context, wg *sync.WaitGroup, a *api.Server, chain *trigger.Chain, cfg Config) {
	if a.Workflows == nil {
		return
	}
	c := &trigger.Cron{Registry: a.Workflows, Submit: a, Every: cfg.CronEvery, Report: cfg.Report}
	chain.Submit = a
	wg.Add(2)
	go func() { defer wg.Done(); c.Run(ctx) }()
	go func() { defer wg.Done(); chain.Run(ctx) }()
}

// Recover queues the store's unfinished runs again, oldest first, as a
// restarted server must (the queue is memory only); runs waiting for
// approval stay unqueued until approved. Runs that their
// concurrency group cancels on the way are cancelled in the store.
func Recover(ctx context.Context, st store.Store, q *sched.Queue) error {
	var runs []store.Run
	for _, s := range []store.State{store.Queued, store.Assigned, store.Running} {
		rs, err := st.ListRuns(ctx, store.Filter{State: s})
		if err != nil {
			return err
		}
		runs = append(runs, rs...)
	}
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].Created.Before(runs[j].Created) })
	for _, r := range runs {
		cancelled, err := q.Enqueue(sched.Item{ID: r.ID, Priority: r.Priority, Group: r.Group, CancelInProgress: r.CancelInProgress,
			Labels: r.Labels, Untrusted: r.Untrusted, Needs: r.Needs})
		if err != nil {
			return err
		}
		for _, id := range cancelled {
			if err := cancel(ctx, st, id); err != nil {
				return err
			}
		}
	}
	return nil
}

func cancel(ctx context.Context, st store.Store, id string) error {
	now := time.Now()
	_, err := st.UpdateRun(ctx, id, func(r *store.Run) error {
		r.State, r.Finished = store.Cancelled, now
		for i := range r.Jobs {
			if !r.Jobs[i].State.Final() {
				r.Jobs[i].State, r.Jobs[i].Finished = store.Cancelled, now
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	_, err = st.AppendEvents(ctx, id, store.Event{At: now, Type: "state", Data: []byte(`{"state":"cancelled"}`)})
	return err
}

// Serve recovers the queue, starts the workers and serves the API on ln
// until ctx is done; then it stops accepting, lets requests finish (up to
// 10s) and waits for the workers (their runs stop; their leases lapse).
func Serve(ctx context.Context, ln net.Listener, cfg Config) error {
	if err := Recover(ctx, cfg.Store, cfg.Queue); err != nil {
		if ctx.Err() != nil {
			return nil // stopped while starting
		}
		return err
	}
	if (cfg.CertFile == "") != (cfg.KeyFile == "") {
		return errors.New("server: TLS needs both a certificate and a key")
	}
	if cfg.Runners == nil {
		cfg.Runners = &api.MemRunners{}
	}
	var wg sync.WaitGroup
	wctx, stopWorkers := context.WithCancel(ctx)
	defer func() { stopWorkers(); wg.Wait() }()
	if cfg.Notifier != nil {
		s := &notify.Sender{N: cfg.Notifier, Report: cfg.Report}
		cfg.Store = store.OnEnd(cfg.Store, s.Ended)
		wg.Add(1)
		go func() { defer wg.Done(); s.Run(wctx, 5*time.Second) }()
	}
	reg := registry(cfg)
	chain := &trigger.Chain{Registry: reg, Report: cfg.Report}
	if reg != nil {
		cfg.Store = store.OnEnd(cfg.Store, chain.Ended)
	}
	a := &api.Server{Store: cfg.Store, Queue: cfg.Queue, Auth: api.Chain{cfg.Auth, cfg.Runners},
		Runners: cfg.Runners, Vars: cfg.Vars, Secrets: cfg.Secrets, Workflows: reg, Hooks: cfg.Hooks,
		Artifacts: cfg.Artifacts, Tokens: cfg.Tokens, Environments: cfg.Environments}
	srv := &http.Server{Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second}
	startTriggers(wctx, &wg, a, chain, cfg)
	for _, w := range cfg.Workers {
		loc := ledger.Local{Store: cfg.Store, Queue: cfg.Queue, Vars: cfg.Vars, Secrets: cfg.Secrets}
		w.Queue, w.Ledger = loc, loc
		if cfg.Artifacts != nil {
			w.Artifacts = ledger.Artifacts{Queue: cfg.Queue, Store: cfg.Artifacts}
		}
		wg.Add(1)
		go func() { defer wg.Done(); w.Serve(wctx, cfg.Report) }()
	}
	errc := make(chan error, 1)
	go func() {
		if cfg.CertFile != "" {
			errc <- srv.ServeTLS(ln, cfg.CertFile, cfg.KeyFile)
			return
		}
		errc <- srv.Serve(ln)
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(sctx) // streams still open after 10s are cut
	<-errc
	return nil
}
