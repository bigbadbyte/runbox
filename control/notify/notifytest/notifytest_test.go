package notifytest

import (
	"context"
	"errors"
	"runtime"
	"testing"

	"github.com/bigbadbyte/runbox/control/notify"
)

type recorder struct{ failed bool }

func (r *recorder) Helper()      {}
func (r *recorder) Fatal(...any) { r.failed = true; runtime.Goexit() }

func fails(f func(T)) bool {
	r := &recorder{}
	done := make(chan struct{})
	go func() { defer close(done); f(r) }()
	<-done
	return r.failed
}

type fake func(notify.Message) error

func (f fake) Notify(_ context.Context, m notify.Message) error { return f(m) }

func TestContractOnFake(t *testing.T) {
	Contract(t, func(t *testing.T, refuse bool) (notify.Notifier, Received) {
		var got []notify.Message
		return fake(func(m notify.Message) error {
			if refuse {
				return errors.New("refused")
			}
			got = append(got, m)
			return nil
		}), func() []notify.Message { return got }
	})
}

// The checks catch notifiers that fail, lie or garble.
func TestChecksCatchFaults(t *testing.T) {
	ok := fake(func(notify.Message) error { return nil })
	broken := fake(func(notify.Message) error { return errors.New("x") })
	garble := func(f func(*notify.Message)) Received {
		return func() []notify.Message {
			m := Sample
			m.Jobs = append([]notify.Job(nil), m.Jobs...)
			f(&m)
			return []notify.Message{m}
		}
	}
	for name, f := range map[string]func(T){
		"error":     func(t T) { Delivers(t, broken, nil) },
		"none":      func(t T) { Delivers(t, ok, func() []notify.Message { return nil }) },
		"state":     func(t T) { Delivers(t, ok, garble(func(m *notify.Message) { m.State = "x" })) },
		"job":       func(t T) { Delivers(t, ok, garble(func(m *notify.Message) { m.Jobs[0].State = "x" })) },
		"jobs":      func(t T) { Delivers(t, ok, garble(func(m *notify.Message) { m.Jobs = nil })) },
		"finished":  func(t T) { Delivers(t, ok, garble(func(m *notify.Message) { m.Finished = m.Created })) },
		"lies sent": func(t T) { Refused(t, ok) },
	} {
		if !fails(f) {
			t.Errorf("%s: not caught", name)
		}
	}
}
