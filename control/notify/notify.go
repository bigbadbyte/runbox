// Package notify tells the outside world that runs ended (RFC 009 slice
// 7). Notifier is the port; Webhook, a signed JSON POST, is the default;
// Sender delivers in the background so a slow receiver never holds up a
// run.
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/bigbadbyte/runbox/control/store"
)

// Notifier tells of one ended run.
type Notifier interface {
	Notify(ctx context.Context, m Message) error
}

// Message is an ended run, as sent.
type Message struct {
	Event    string    `json:"event"` // "run.ended"
	ID       string    `json:"id"`
	Workflow string    `json:"workflow"`
	Version  string    `json:"version"`
	State    string    `json:"state"`
	Created  time.Time `json:"created"`
	Finished time.Time `json:"finished"`
	Trigger  string    `json:"trigger,omitempty"` // github.event_name ("": workflow_dispatch)
	RerunOf  string    `json:"rerunOf,omitempty"`
	Jobs     []Job     `json:"jobs"`
}

// Job is a job's end.
type Job struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// Of is r's message.
func Of(r store.Run) Message {
	m := Message{Event: "run.ended", ID: r.ID, Workflow: r.Workflow, Version: r.Version, State: string(r.State),
		Created: r.Created, Finished: r.Finished, Trigger: r.Event, RerunOf: r.RerunOf, Jobs: []Job{}}
	for _, j := range r.Jobs {
		m.Jobs = append(m.Jobs, Job{Name: j.Name, State: string(j.State)})
	}
	return m
}

// SignatureHeader carries "sha256=<hex HMAC-SHA256 of the body>" when the
// webhook has a key (as GitHub's X-Hub-Signature-256).
const SignatureHeader = "X-Runbox-Signature-256"

// Webhook POSTs each message as JSON to URL; with Key, signed. A non-2xx
// reply is an error.
type Webhook struct {
	URL    string
	Key    []byte
	Client *http.Client // nil: one with a 10s timeout
}

var defaultClient = &http.Client{Timeout: 10 * time.Second}

func (w Webhook) Notify(ctx context.Context, m Message) error {
	body, _ := json.Marshal(m) // plain fields always marshal
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "runbox-notify")
	if len(w.Key) > 0 {
		req.Header.Set(SignatureHeader, Sign(w.Key, body))
	}
	c := w.Client
	if c == nil {
		c = defaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("notify: %s: %s", w.URL, resp.Status)
	}
	return nil
}

// Sign is the signature header's value for body.
func Sign(key, body []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}
