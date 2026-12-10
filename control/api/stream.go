package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/bigbadbyte/runbox/control/store"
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

// finalGrace is how many polls a stream of a final run waits for the run's
// closing "state" event (writers set the state, then log it).
const finalGrace = 20

// pump writes events until the run is final and its closing "state" event
// is sent (or finalGrace polls passed); store errors end the stream (the
// client reconnects with Last-Event-ID).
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
	end := ending{grace: finalGrace}
	for {
		run, err := s.Store.GetRun(ctx, id)
		if err != nil {
			return
		}
		evs, err := s.Store.Events(ctx, id, after, 0)
		if err != nil {
			return
		}
		for _, e := range eventList(evs, after).Events {
			if !send(w, e) {
				return
			}
			after = e.Seq
			end.saw(e)
		}
		flush()
		if end.done(run.State) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(poll):
		}
	}
}

func send(w http.ResponseWriter, e EventJSON) bool {
	data, _ := json.Marshal(e)
	_, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.Seq, e.Type, data)
	return err == nil
}

// ending tracks when a stream may close.
type ending struct {
	closed bool // the run's closing "state" event was sent
	grace  int
}

// saw notes e if it logs the run (not a job) reaching a final state.
func (n *ending) saw(e EventJSON) {
	if e.Type != "state" || e.Job != "" {
		return
	}
	var d struct{ State store.State }
	n.closed = n.closed || json.Unmarshal(e.Data, &d) == nil && d.State.Final()
}

// done reports whether the stream ends after this poll.
func (n *ending) done(st store.State) bool {
	if !st.Final() {
		return false
	}
	if n.closed || n.grace == 0 {
		return true
	}
	n.grace--
	return false
}
