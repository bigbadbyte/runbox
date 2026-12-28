package scaler

import (
	"context"
	"fmt"
	"strings"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"github.com/bigbadbyte/runbox/hub"
)

// Adopt takes over the runners a previous process left running (the hub's
// own Adopt found them). They count as busy: the scaler can't tell whether
// a job runs, so it never removes them for being idle and never revokes
// them; they go when their runner exits or JobTimeout after adoption (as
// in gha-scaleset). The job store gives back their job. Call it after the
// hub started.
func (s *Scaler) Adopt(ctx context.Context) (int, error) {
	infos, err := s.sb.List(ctx, s.o.Client)
	if err != nil {
		return 0, fmt.Errorf("list runners: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, i := range infos {
		name := i.Resolved.Name
		if i.Resolved.Profile != s.o.Profile || !strings.HasPrefix(name, s.o.NamePrefix) || s.runners[name] != nil {
			continue
		}
		tok := s.adoptCache(ctx, name, i.Resolved.Labels)
		r := &runner{name: name, handle: i.Handle, backend: i.Resolved.Backend, container: i.ID, cacheToken: tok, started: s.o.Now(),
			busy: true, since: s.o.Now(), booted: true,
			image: s.imageOf(ctx, i.Resolved.Image)}
		r.job = s.storedJob(name, r.backend)
		s.runners[name] = r
		n++
	}
	if n > 0 {
		s.changed()
	}
	keep := make(map[string]bool, len(s.runners))
	for name := range s.runners {
		keep[name] = true
	}
	s.o.Jobs.prune(keep)
	return n, nil
}

// Watch follows the hub's events until ctx ends: a runner whose sandbox
// the hub removed (its init exited, lifetime.max, eviction) is forgotten.
// Subscribe before serving so no exit is missed; Sync covers dropped events.
func (s *Scaler) Watch(ctx context.Context) error {
	ch, err := s.sb.Events(ctx, s.o.Client)
	if err != nil {
		return fmt.Errorf("hub events: %w", err)
	}
	go func() {
		for ev := range ch {
			s.handleHubEvent(ctx, ev)
		}
	}()
	return nil
}

func (s *Scaler) handleHubEvent(ctx context.Context, ev hub.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.runners {
		if r.handle == ev.Handle && ev.Kind == hub.EventRemoveFailed {
			// the hub keeps the sandbox and retries; the runner keeps its slots
			s.log.Warn("runner removal failed; the hub retries", "runner", r.name, "detail", ev.Detail)
			return
		}
		if r.handle == ev.Handle {
			r.why, r.reason = fmt.Sprintf("%s: %s", ev.Kind, ev.Detail), hubReason(ev.Kind)
			s.goneLocked(ctx, r)
			return
		}
	}
}

// hubReason labels a removal the hub made.
func hubReason(k hub.EventKind) string {
	switch k {
	case hub.EventExited:
		return ReasonExited
	case hub.EventMaxExpired, hub.EventIdleExpired:
		return ReasonTimeout
	}
	return ReasonOther
}

// Sync forgets runners the hub no longer has (events are dropped for slow
// readers). Call it with Tick. It lists under the lock: a runner started
// after an earlier list would look gone (RFC 013).
func (s *Scaler) Sync(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	infos, err := s.sb.List(ctx, s.o.Client)
	if err != nil {
		return fmt.Errorf("list runners: %w", err)
	}
	live := make(map[hub.Handle]bool, len(infos))
	for _, i := range infos {
		live[i.Handle] = true
	}
	s.learnIDsLocked(infos)
	for _, r := range s.runners {
		if !live[r.handle] {
			r.why, r.reason = "gone from the hub", ReasonOther
			s.goneLocked(ctx, r)
		}
	}
	return nil
}

// KillBusyOnExit is Options.KillBusyOnExit.
func (s *Scaler) KillBusyOnExit() bool { return s.o.KillBusyOnExit }

// Shutdown removes runners that never took a job, so their registrations
// don't linger. Busy runners, and idle ones younger than AssignGrace, are
// left for the next process to adopt (the hub's Close leaves sandboxes
// running). killBusy removes every runner.
func (s *Scaler) Shutdown(ctx context.Context, killBusy bool) {
	s.quitOnce.Do(func() { close(s.quit) }) // waits for job results end (volumes.go)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.online = false
	s.withdraw()
	now := s.o.Now()
	for name, r := range s.runners {
		switch {
		case killBusy || r.pending:
		case r.busy:
			s.log.Info("leaving busy runner running across restart", "runner", name)
			continue
		case now.Sub(r.started) < s.o.AssignGrace:
			s.log.Info("leaving young runner running across restart (job may be in flight)", "runner", name)
			continue
		}
		s.retireLocked(ctx, name, "shutdown", ReasonShutdown)
	}
}

var _ ci.Handler = (*Scaler)(nil)
