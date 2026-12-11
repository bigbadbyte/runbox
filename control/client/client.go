// Package client calls the control plane's /api/v1 (RFC 005): the CLI's
// `runbox submit|runs|logs|cancel` and other Go callers use it.
package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/bigbadbyte/runbox/control/api"
)

// Client is an API client.
type Client struct {
	Base  string // e.g. http://127.0.0.1:8740
	Token string
	HTTP  *http.Client // nil: http.DefaultClient
}

// Error is an error reply of the API. It unwraps to the error its code
// names (api.Codes), so errors.Is(err, sched.ErrStale) works as in process.
type Error struct {
	Status  int
	Code    string
	Message string
	Details []string
}

func (e *Error) Unwrap() error {
	for _, c := range api.Codes {
		if c.Code == e.Code {
			return c.Err
		}
	}
	return nil
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("%d: %s", e.Status, e.Message)
	if len(e.Details) > 0 {
		msg += "\n" + strings.Join(e.Details, "\n")
	}
	return msg
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

// do sends "METHOD path" with an optional JSON body and returns the
// response; error statuses become *Error.
func (c *Client) do(ctx context.Context, call string, body any) (*http.Response, error) {
	if body == nil {
		return c.send(ctx, call, "", nil)
	}
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return c.send(ctx, call, "application/json", bytes.NewReader(b))
}

// send sends "METHOD path" with an optional body of type ct.
func (c *Client) send(ctx context.Context, call, ct string, rd io.Reader) (*http.Response, error) {
	method, path, _ := strings.Cut(call, " ")
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.Base, "/")+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		var e api.Error
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&e)
		if e.Error == "" {
			e.Error = http.StatusText(resp.StatusCode)
		}
		return nil, &Error{Status: resp.StatusCode, Code: e.Code, Message: e.Error, Details: e.Details}
	}
	return resp, nil
}

func (c *Client) json(ctx context.Context, call string, body, out any) error {
	resp, err := c.do(ctx, call, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(out)
}

// Submit submits a run.
func (c *Client) Submit(ctx context.Context, req api.SubmitRequest) (api.RunJSON, error) {
	var out api.RunJSON
	return out, c.json(ctx, "POST /api/v1/runs", req, &out)
}

// Runs lists runs (zero values: all), newest first.
func (c *Client) Runs(ctx context.Context, workflow, state string, limit int) ([]api.RunJSON, error) {
	q := url.Values{}
	for k, v := range map[string]string{"workflow": workflow, "state": state} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out api.RunList
	err := c.json(ctx, "GET /api/v1/runs?"+q.Encode(), nil, &out)
	return out.Runs, err
}

// Run gets a run.
func (c *Client) Run(ctx context.Context, id string) (api.RunJSON, error) {
	var out api.RunJSON
	return out, c.json(ctx, "GET /api/v1/runs/"+url.PathEscape(id), nil, &out)
}

// Cancel cancels a run.
func (c *Client) Cancel(ctx context.Context, id string) (api.RunJSON, error) {
	var out api.RunJSON
	return out, c.json(ctx, "POST /api/v1/runs/"+url.PathEscape(id)+"/cancel", nil, &out)
}

// Approve lets a run waiting for its environments' reviewers go on.
func (c *Client) Approve(ctx context.Context, id string) (api.RunJSON, error) {
	var out api.RunJSON
	return out, c.json(ctx, "POST /api/v1/runs/"+url.PathEscape(id)+"/approve", nil, &out)
}

// Reject fails a run waiting for its environments' reviewers.
func (c *Client) Reject(ctx context.Context, id string) (api.RunJSON, error) {
	var out api.RunJSON
	return out, c.json(ctx, "POST /api/v1/runs/"+url.PathEscape(id)+"/reject", nil, &out)
}

// Rerun queues a finished run again as a new run; failed: only its jobs
// that didn't succeed (and the jobs they need).
func (c *Client) Rerun(ctx context.Context, id string, failed bool) (api.RunJSON, error) {
	var out api.RunJSON
	return out, c.json(ctx, "POST /api/v1/runs/"+url.PathEscape(id)+"/rerun", api.RerunRequest{Failed: failed}, &out)
}

// Events reads a page of a run's events after a sequence number.
func (c *Client) Events(ctx context.Context, id string, after int64) (api.EventList, error) {
	var out api.EventList
	return out, c.json(ctx, fmt.Sprintf("GET /api/v1/runs/%s/events?after=%d", url.PathEscape(id), after), nil, &out)
}

// Follow streams a run's events after a sequence number to fn until the run
// ends (the server closes the stream) or ctx is done. It returns the last
// sequence number seen, to resume from.
func (c *Client) Follow(ctx context.Context, id string, after int64, fn func(api.EventJSON)) (int64, error) {
	resp, err := c.do(ctx, fmt.Sprintf("GET /api/v1/runs/%s/stream?after=%d", url.PathEscape(id), after), nil)
	if err != nil {
		return after, err
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 4<<20) // a log line may be long
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var e api.EventJSON
		if err := json.Unmarshal([]byte(data), &e); err != nil {
			return after, fmt.Errorf("stream: %w", err)
		}
		after = e.Seq
		fn(e)
	}
	if ctx.Err() != nil {
		return after, ctx.Err()
	}
	return after, sc.Err()
}
