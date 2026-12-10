package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// streamPoll is how often a stream looks for new events (Server.StreamPoll
// overrides it).
const streamPoll = 500 * time.Millisecond

// stream sends a run's events as Server-Sent Events (one "id: <seq>",
// "event: <type>", "data: <EventJSON>" block each) from ?after or the
// Last-Event-ID header (a reconnecting client resumes there), until the run
// has ended and every event is sent, or the client leaves.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) error {
	after, err := intParam(r, "after")
	if err != nil {
		return err
	}
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		if after, err = strconv.ParseInt(v, 10, 64); err != nil || after < 0 {
			return &badRequest{msg: "Last-Event-ID: want a non-negative integer"}
		}
	}
	id := r.PathValue("id")
	if _, err := s.Store.GetRun(r.Context(), id); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	s.pump(r.Context(), w, id, after)
	return nil
}

// pump writes events until the run is final and drained; store errors end
// the stream (the client reconnects with Last-Event-ID).
func (s *Server) pump(ctx context.Context, w http.ResponseWriter, id string, after int64) {
	poll := s.StreamPoll
	if poll <= 0 {
		poll = streamPoll
	}
	flush := func() {
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	flush()
	for {
		run, err := s.Store.GetRun(ctx, id) // read before the events: a final run's events are all stored
		if err != nil {
			return
		}
		evs, err := s.Store.Events(ctx, id, after, 0)
		if err != nil {
			return
		}
		for _, e := range eventList(evs, after).Events {
			data, _ := json.Marshal(e)
			if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.Seq, e.Type, data); err != nil {
				return
			}
			after = e.Seq
		}
		flush()
		if run.State.Final() {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(poll):
		}
	}
}
