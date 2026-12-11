package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Transfers moves caches between the job's files and the runner's stores
// (RFC 008, QUESTIONS.md Q41). Paths are absolute, where the job runs.
type Transfers interface {
	// RestoreCache unpacks the entry of key, else the newest one whose key
	// starts with one of restoreKeys, into paths. It returns the key it
	// restored ("": none matched, not an error).
	RestoreCache(ctx context.Context, key string, restoreKeys, paths []string) (string, error)
	// SaveCache packs paths under key: ErrCacheExists if key is taken,
	// ErrCacheEmpty if none of paths exists.
	SaveCache(ctx context.Context, key string, paths []string) error
}

// Errors of Transfers.
var (
	ErrCacheExists = errors.New("the cache key is already saved")
	ErrCacheEmpty  = errors.New("none of the cache paths exists")
)

// Transfer operations of a request event.
const (
	OpCacheRestore = "cache-restore"
	OpCacheSave    = "cache-save"
)

// TransferRequest is the body of a request event: the agent asks its
// runner to move files (Remote) and waits for the Reply on its stdin.
type TransferRequest struct {
	ID          int      `json:"id"`
	Op          string   `json:"op"`
	Key         string   `json:"key,omitempty"`
	RestoreKeys []string `json:"restoreKeys,omitempty"`
	Paths       []string `json:"paths,omitempty"`
}

// Reply answers a TransferRequest: one JSON value on the agent's stdin.
type Reply struct {
	ID    int    `json:"id"`
	Key   string `json:"key,omitempty"`   // OpCacheRestore: the key restored
	Error string `json:"error,omitempty"` // the request failed
	Code  string `json:"code,omitempty"`  // which of the Transfers errors it was
}

// errCodes name the Transfers errors on the wire.
var errCodes = map[string]error{"exists": ErrCacheExists, "empty": ErrCacheEmpty}

// Serve runs req on t (the runner's side of Remote).
func Serve(ctx context.Context, t Transfers, req TransferRequest) Reply {
	rep := Reply{ID: req.ID}
	var err error
	switch {
	case t == nil:
		err = errors.New("the runner has no stores")
	case req.Op == OpCacheRestore:
		rep.Key, err = t.RestoreCache(ctx, req.Key, req.RestoreKeys, req.Paths)
	case req.Op == OpCacheSave:
		err = t.SaveCache(ctx, req.Key, req.Paths)
	default:
		err = fmt.Errorf("unknown request %q", req.Op)
	}
	if err != nil {
		rep.Error = err.Error()
		for code, e := range errCodes {
			if errors.Is(err, e) {
				rep.Code = code
			}
		}
	}
	return rep
}

// Remote is the Transfers of an agent whose runner does the moving: each
// call sends a request event and reads the Reply from replies (the
// agent's stdin after the Input). Calls are serialised.
type Remote struct {
	sink    Sink
	replies *json.Decoder
	mu      sync.Mutex
	n       int
}

// NewRemote asks through sink and reads the replies from dec.
func NewRemote(sink Sink, dec *json.Decoder) *Remote { return &Remote{sink: sink, replies: dec} }

// RestoreCache implements Transfers.
func (t *Remote) RestoreCache(_ context.Context, key string, restoreKeys, paths []string) (string, error) {
	rep, err := t.call(TransferRequest{Op: OpCacheRestore, Key: key, RestoreKeys: restoreKeys, Paths: paths})
	return rep.Key, err
}

// SaveCache implements Transfers.
func (t *Remote) SaveCache(_ context.Context, key string, paths []string) error {
	_, err := t.call(TransferRequest{Op: OpCacheSave, Key: key, Paths: paths})
	return err
}

func (t *Remote) call(req TransferRequest) (Reply, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.n++
	req.ID = t.n
	if err := t.sink.Send(Event{Type: EvRequest, Time: time.Now().UTC(), Request: &req}); err != nil {
		return Reply{}, err
	}
	var rep Reply
	if err := t.replies.Decode(&rep); err != nil {
		return Reply{}, fmt.Errorf("agent: reply to %s: %w", req.Op, err)
	}
	if rep.ID != req.ID {
		return Reply{}, fmt.Errorf("agent: reply %d to request %d", rep.ID, req.ID)
	}
	if rep.Error != "" {
		if e, ok := errCodes[rep.Code]; ok {
			return rep, fmt.Errorf("%w (%s)", e, rep.Error)
		}
		return rep, errors.New(rep.Error)
	}
	return rep, nil
}
