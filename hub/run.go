package hub

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/bigbadbyte/runbox"
)

// Exec implements Executor. The sandbox counts as in use from the call
// until the process's Wait returns; idle time starts after that.
func (h *Hub) Exec(ctx context.Context, client string, hd Handle, p sandbox.ProcessSpec) (sandbox.Process, error) {
	e, err := h.lookup(client, hd)
	if err != nil {
		return nil, err
	}
	if e.res.Mode != ModeExec {
		return nil, fmt.Errorf("%w: %s runs in %s mode", ErrWrongMode, hd, e.res.Mode)
	}
	h.use(e, +1)
	proc, err := e.sb.Exec(ctx, p)
	if err != nil {
		h.use(e, -1)
		return nil, err
	}
	return &trackedProcess{Process: proc, done: func() { h.use(e, -1) }}, nil
}

// ReadFile implements Reader.
func (h *Hub) ReadFile(ctx context.Context, client string, hd Handle, path string) ([]byte, error) {
	e, err := h.lookup(client, hd)
	if err != nil {
		return nil, err
	}
	fr, ok := e.sb.(sandbox.FileReader)
	if !ok {
		return nil, fmt.Errorf("%w: backend %s can't read files", sandbox.ErrUnsupported, e.res.Backend)
	}
	return fr.ReadFile(ctx, path)
}

// InitPid implements Pider.
func (h *Hub) InitPid(ctx context.Context, client string, hd Handle) (int, error) {
	e, err := h.lookup(client, hd)
	if err != nil {
		return 0, err
	}
	p, ok := e.sb.(sandbox.Pider)
	if !ok {
		return 0, fmt.Errorf("%w: backend %s can't report init pids", sandbox.ErrUnsupported, e.res.Backend)
	}
	return p.InitPid(ctx)
}

// use marks e as used now and adjusts its in-flight exec count.
func (h *Hub) use(e *entry, delta int) {
	h.mu.Lock()
	e.active += delta
	e.lastUsed = h.now()
	h.mu.Unlock()
}

// trackedProcess ends the exec's "in use" mark when Wait returns.
type trackedProcess struct {
	sandbox.Process
	once sync.Once
	done func()
}

func (p *trackedProcess) Wait(ctx context.Context) (sandbox.ExitStatus, error) {
	st, err := p.Process.Wait(ctx)
	p.once.Do(p.done)
	return st, err
}

func (p *trackedProcess) Signal(sig os.Signal) error { return p.Process.Signal(sig) }

// Sweep enforces lifetimes once: sandboxes past lifetime.max, and idle
// ones (no exec in flight) past lifetime.idle, are removed with an event.
// Failed removals are retried once their backoff has passed.
// Start runs it every SweepEvery; tests call it directly.
func (h *Hub) Sweep(ctx context.Context) {
	now := h.now()
	type expired struct {
		e    *entry
		kind EventKind
		why  string
	}
	var due []expired
	h.mu.Lock()
	for _, e := range h.box {
		if e.state == StateRemoving && !e.inFlight && !now.Before(e.retryAt) {
			due = append(due, expired{e: e}) // retry; the first kind and detail are kept
		}
		if e.state != StateRunning {
			continue
		}
		if kind, why := h.expiryLocked(e, now); kind != "" {
			due = append(due, expired{e, kind, why})
		}
	}
	h.mu.Unlock()
	for _, d := range due {
		_ = h.remove(ctx, d.e, d.kind, d.why) // a failure is in the event's Detail
	}
}

// expiryLocked says why running e is due for removal, if it is: past
// lifetime.max, its network's sandbox gone (NetworkOf; no idle limit then),
// or idle past lifetime.idle.
func (h *Hub) expiryLocked(e *entry, now time.Time) (EventKind, string) {
	if m := e.res.Max; m > 0 && now.Sub(e.created) >= m {
		return EventMaxExpired, "lifetime.max " + m.String()
	}
	if n := e.res.NetworkOf; n != "" {
		if h.box[e.client+"/"+string(n)] == nil {
			return EventIdleExpired, "network sandbox " + string(n) + " gone"
		}
		return "", ""
	}
	if i := e.res.Idle; i > 0 && e.active == 0 && now.Sub(e.lastUsed) >= i {
		return EventIdleExpired, "lifetime.idle " + i.String()
	}
	return "", ""
}

// watch removes an agent-mode sandbox when its init exits.
func (h *Hub) watch(e *entry) {
	ctx, ok := h.background()
	if !ok {
		return
	}
	go func() {
		defer h.done.Done()
		st, err := e.sb.Wait(ctx)
		if err != nil {
			return // hub closing
		}
		_ = h.remove(context.WithoutCancel(ctx), e, EventExited, fmt.Sprintf("exit code %d", st.Code))
	}()
}

// background returns the hub's context (cancelled by Close) and counts a
// goroutine in h.done; ok is false when the hub is already closed.
func (h *Hub) background() (context.Context, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.shut {
		return nil, false
	}
	h.done.Add(1)
	return h.ctx, true
}

// sweepLoop runs Sweep until the hub closes.
func (h *Hub) sweepLoop() {
	ctx, ok := h.background()
	if !ok {
		return
	}
	every := h.cfg.SweepEvery
	if every <= 0 {
		every = DefaultSweepEvery
	}
	go func() {
		defer h.done.Done()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				h.Sweep(ctx)
			}
		}
	}()
}

// Events implements Observer.
func (h *Hub) Events(ctx context.Context, client string) (<-chan Event, error) {
	if _, err := h.client(client); err != nil {
		return nil, err
	}
	ch := make(chan Event, eventBuffer)
	h.mu.Lock()
	if h.shut {
		h.mu.Unlock()
		return nil, ErrClosed
	}
	if h.subs[client] == nil {
		h.subs[client] = map[chan Event]struct{}{}
	}
	h.subs[client][ch] = struct{}{}
	h.mu.Unlock()
	go func() {
		select {
		case <-ctx.Done():
		case <-h.ctx.Done():
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.subs[client][ch]; ok {
			delete(h.subs[client], ch)
			close(ch)
		}
	}()
	return ch, nil
}

const eventBuffer = 64

// emit sends ev to the client's subscribers without blocking.
func (h *Hub) emit(client string, ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[client] {
		select {
		case ch <- ev:
		default:
		}
	}
}
