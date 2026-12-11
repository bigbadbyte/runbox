package notify_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/notify"
	"github.com/bigbadbyte/runbox/control/notify/notifytest"
	"github.com/bigbadbyte/runbox/control/store"
)

var bg = context.Background()

// receiver is a webhook end that checks the signature with key.
func receiver(t *testing.T, key string, refuse bool) (string, notifytest.Received) {
	var mu sync.Mutex
	var got []notify.Message
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sig := r.Header.Get(notify.SignatureHeader)
		if refuse || (key != "" && sig != notify.Sign([]byte(key), body)) || (key == "" && sig != "") ||
			r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var m notify.Message
		_ = json.Unmarshal(body, &m)
		mu.Lock()
		got = append(got, m)
		mu.Unlock()
	}))
	t.Cleanup(hs.Close)
	return hs.URL, func() []notify.Message { mu.Lock(); defer mu.Unlock(); return append([]notify.Message(nil), got...) }
}

func TestWebhookContract(t *testing.T) {
	notifytest.Contract(t, func(t *testing.T, refuse bool) (notify.Notifier, notifytest.Received) {
		url, got := receiver(t, "k", refuse)
		return notify.Webhook{URL: url, Key: []byte("k")}, got
	})
	notifytest.Contract(t, func(t *testing.T, refuse bool) (notify.Notifier, notifytest.Received) {
		url, got := receiver(t, "", refuse)
		return notify.Webhook{URL: url}, got
	})
}

func TestWebhookErrors(t *testing.T) {
	if err := (notify.Webhook{URL: "::"}).Notify(bg, notifytest.Sample); err == nil {
		t.Fatal("bad URL")
	}
	if err := (notify.Webhook{URL: "http://127.0.0.1:1"}).Notify(bg, notifytest.Sample); err == nil {
		t.Fatal("nobody listening")
	}
	url, _ := receiver(t, "other", false)
	if err := (notify.Webhook{URL: url, Key: []byte("k")}).Notify(bg, notifytest.Sample); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatal("bad signature accepted:", err)
	}
}

func TestOf(t *testing.T) {
	r := store.Run{ID: "r1", Workflow: "ci", Version: "v1", State: store.Failed, Created: notifytest.Sample.Created,
		Finished: notifytest.Sample.Finished, Event: "push", RerunOf: "r0", Jobs: []store.Job{{Name: "build", State: store.Failed}}}
	var got []notify.Message
	notifytest.Delivers(t, fake(func(m notify.Message) error { got = append(got, m); return nil }), func() []notify.Message { return got })
	if m := notify.Of(r); m.ID != "r1" || m.Jobs[0].State != "failed" || m.Trigger != "push" || m.Event != "run.ended" {
		t.Fatalf("%+v", m)
	}
	if m := notify.Of(store.Run{}); m.Jobs == nil {
		t.Fatal("jobs must be a list")
	}
}

type fake func(notify.Message) error

func (f fake) Notify(_ context.Context, m notify.Message) error { return f(m) }

// The sender delivers in order, retries, reports what it gives up on and
// drops what doesn't fit its queue.
func TestSender(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	fails := map[string]int{"r2": 1, "r3": 9}
	n := fake(func(m notify.Message) error {
		mu.Lock()
		defer mu.Unlock()
		if fails[m.ID] > 0 {
			fails[m.ID]--
			return errors.New("down")
		}
		sent = append(sent, m.ID)
		return nil
	})
	var reports []string
	s := &notify.Sender{N: n, Tries: 2, Backoff: time.Millisecond, Queue: 3, Report: func(err error) {
		mu.Lock()
		reports = append(reports, err.Error())
		mu.Unlock()
	}}
	for _, id := range []string{"r1", "r2", "r3", "r4"} {
		s.Ended(store.Run{ID: id})
	}
	ctx, cancel := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { s.Run(ctx, time.Second); close(done) }()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		mu.Lock()
		n, r := len(sent), len(reports)
		mu.Unlock()
		if n == 2 && r == 2 {
			break
		}
	}
	cancel()
	<-done
	if strings.Join(sent, ",") != "r1,r2" || len(reports) != 2 || !strings.Contains(reports[0], "r4") || !strings.Contains(reports[1], "run r3: down") {
		t.Fatal(sent, reports)
	}
}

// Stopping sends what is queued, once each, within the grace.
func TestSenderDrain(t *testing.T) {
	var sent []string
	s := &notify.Sender{N: fake(func(m notify.Message) error { sent = append(sent, m.ID); return nil })}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	s.Ended(store.Run{ID: "a"})
	s.Ended(store.Run{ID: "b"})
	s.Run(ctx, time.Second)
	if strings.Join(sent, ",") != "a,b" {
		t.Fatal(sent)
	}
	silent := &notify.Sender{N: fake(func(notify.Message) error { return errors.New("x") }), Tries: 1}
	silent.Ended(store.Run{ID: "c"})
	silent.Run(ctx, time.Second) // no Report: dropped quietly
}

// A stop during a back-off ends the tries.
func TestSenderStopsWaiting(t *testing.T) {
	var reports []error
	tried := make(chan struct{}, 9)
	s := &notify.Sender{N: fake(func(notify.Message) error { tried <- struct{}{}; return errors.New("down") }), Backoff: time.Hour,
		Report: func(err error) { reports = append(reports, err) }}
	s.Ended(store.Run{ID: "r1"})
	ctx, cancel := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { s.Run(ctx, time.Second); close(done) }()
	<-tried
	cancel()
	<-done
	if len(reports) != 1 {
		t.Fatal(reports)
	}
}
