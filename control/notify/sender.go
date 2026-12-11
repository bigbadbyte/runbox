package notify

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/bigbadbyte/runbox/control/store"
)

// Sender delivers messages through N in the background, in order, trying
// each up to Tries times. When its queue is full a message is dropped
// (and reported): a run never waits for a notification.
type Sender struct {
	N       Notifier
	Tries   int           // 0: 3
	Backoff time.Duration // first wait between tries, doubled each time (0: 1s)
	Queue   int           // 0: 256
	Report  func(error)   // nil: dropped

	once sync.Once
	ch   chan Message
}

// ErrQueueFull: a message was dropped.
var ErrQueueFull = errors.New("notify: queue full, message dropped")

func (s *Sender) init() {
	s.once.Do(func() {
		size := s.Queue
		if size <= 0 {
			size = 256
		}
		s.ch = make(chan Message, size)
	})
}

// Ended queues r's message (a store.OnEnd hook).
func (s *Sender) Ended(r store.Run) {
	s.init()
	select {
	case s.ch <- Of(r):
	default:
		s.report(fmt.Errorf("%w: run %s", ErrQueueFull, r.ID))
	}
}

// Run delivers until ctx ends; then it sends what is queued (each with
// one try) for up to grace and returns.
func (s *Sender) Run(ctx context.Context, grace time.Duration) {
	s.init()
	for {
		select {
		case m := <-s.ch:
			s.deliver(ctx, m, s.tries())
		case <-ctx.Done():
			s.drain(grace)
			return
		}
	}
}

func (s *Sender) drain(grace time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	for {
		select {
		case m := <-s.ch:
			s.deliver(ctx, m, 1)
		default:
			return
		}
	}
}

func (s *Sender) tries() int {
	if s.Tries > 0 {
		return s.Tries
	}
	return 3
}

func (s *Sender) deliver(ctx context.Context, m Message, tries int) {
	wait := s.Backoff
	if wait <= 0 {
		wait = time.Second
	}
	var err error
	for i := 0; i < tries; i++ {
		if err = s.N.Notify(ctx, m); err == nil {
			return
		}
		if i+1 < tries {
			select {
			case <-ctx.Done():
				i = tries
			case <-time.After(wait):
				wait *= 2
			}
		}
	}
	s.report(fmt.Errorf("notify: run %s: %w", m.ID, err))
}

func (s *Sender) report(err error) {
	if s.Report != nil {
		s.Report(err)
	}
}
