package api

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/store"
)

// sse reads a stream's "id event" pairs until it closes.
func sse(t *testing.T, srv *httptest.Server, path, lastID string) (int, []string) {
	t.Helper()
	req, _ := http.NewRequest("GET", srv.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+readTok)
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return resp.StatusCode, nil
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatal(ct)
	}
	var out []string
	var id string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), ": ")
		switch k {
		case "id":
			id = v
		case "event":
			out = append(out, id+" "+v)
		case "data":
			if !strings.HasPrefix(v, `{"seq":`+id) {
				t.Errorf("data %s", v)
			}
		}
	}
	return 200, out
}

func streamFixture(t *testing.T) (*fixture, *httptest.Server) {
	t.Helper()
	f := newFixture(t)
	f.srv.StreamPoll = time.Millisecond
	srv := httptest.NewServer(f.srv.Handler())
	t.Cleanup(srv.Close)
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	return f, srv
}

// A stream follows the run until it ends, then closes.
func TestStream(t *testing.T) {
	f, srv := streamFixture(t)
	go func() {
		time.Sleep(20 * time.Millisecond)
		_, _ = f.srv.Store.AppendEvents(context.Background(), "run1", store.Event{Type: "log"})
		time.Sleep(20 * time.Millisecond)
		_, _ = f.srv.cancelRun(context.Background(), "run1")
	}()
	code, got := sse(t, srv, "/api/v1/runs/run1/stream", "")
	if code != 200 || strings.Join(got, ",") != "1 state,2 log,3 state" {
		t.Fatal(code, got)
	}
	if _, got = sse(t, srv, "/api/v1/runs/run1/stream?after=1", ""); strings.Join(got, ",") != "2 log,3 state" {
		t.Fatal(got)
	}
	if _, got = sse(t, srv, "/api/v1/runs/run1/stream?after=1", "2"); strings.Join(got, ",") != "3 state" {
		t.Fatal("Last-Event-ID wins:", got)
	}
}

func TestStreamErrors(t *testing.T) {
	_, srv := streamFixture(t)
	for _, c := range []struct {
		path, last string
		want       int
	}{
		{"/api/v1/runs/zz/stream", "", 404},
		{"/api/v1/runs/run1/stream?after=x", "", 400},
		{"/api/v1/runs/run1/stream", "-1", 400},
	} {
		if code, _ := sse(t, srv, c.path, c.last); code != c.want {
			t.Errorf("%s %q: %d", c.path, c.last, code)
		}
	}
}

// The client leaving ends the stream.
func TestStreamClientGone(t *testing.T) {
	_, srv := streamFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/v1/runs/run1/stream", nil)
	req.Header.Set("Authorization", "Bearer "+readTok)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 10)
	_, _ = io.ReadFull(resp.Body, buf)
	cancel()
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}

// brokenEvents fails Events (or GetRun after the first call).
type brokenEvents struct {
	store.Store
	gets int
	get  bool
}

func (s *brokenEvents) GetRun(ctx context.Context, id string) (store.Run, error) {
	s.gets++
	if s.get && s.gets > 1 {
		return store.Run{}, errors.New("gone")
	}
	return s.Store.GetRun(ctx, id)
}

func (s *brokenEvents) Events(context.Context, string, int64, int) ([]store.Event, error) {
	return nil, errors.New("gone")
}

// A store error ends the stream (the client may reconnect).
func TestStreamStoreErrors(t *testing.T) {
	for _, get := range []bool{false, true} {
		f, _ := streamFixture(t)
		f.srv.Store = &brokenEvents{Store: f.srv.Store, get: get}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/v1/runs/run1/stream", nil)
		req.Header.Set("Authorization", "Bearer "+readTok)
		f.srv.Handler().ServeHTTP(rec, req)
		if rec.Code != 200 || rec.Body.Len() != 0 {
			t.Fatal(get, rec.Code, rec.Body)
		}
	}
	var w struct{ http.ResponseWriter } // no Flusher
	(&Server{Store: store.NewMemory(), StreamPoll: time.Millisecond}).pump(context.Background(), w, "none", 0)
}

// A final run whose closing "state" event never comes: the stream waits
// finalGrace polls, then closes.
func TestStreamFinalWithoutEvent(t *testing.T) {
	f, srv := streamFixture(t)
	_ = f.srv.Store.CreateRun(context.Background(), store.Run{ID: "old", State: store.Succeeded})
	_, _ = f.srv.Store.AppendEvents(context.Background(), "old", store.Event{Type: "state", Job: "a", Data: []byte(`{"state":"succeeded"}`)})
	start := time.Now()
	if code, got := sse(t, srv, "/api/v1/runs/old/stream", ""); code != 200 || strings.Join(got, ",") != "1 state" {
		t.Fatal(code, got)
	}
	if time.Since(start) < finalGrace*time.Millisecond {
		t.Fatal("closed without the grace")
	}
}
