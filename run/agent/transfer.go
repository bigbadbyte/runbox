package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// Transfers moves caches and artifacts between the job's files and the
// runner's stores (RFC 008, QUESTIONS.md Q41). Paths are absolute, where
// the job runs.
type Transfers interface {
	// Has says whether the runner has the store (StoreCaches,
	// StoreArtifacts); the natives run only over stores that exist.
	Has(store string) bool
	// RestoreCache unpacks the entry of key, else the newest one whose key
	// starts with one of restoreKeys, into paths. It returns the key it
	// restored ("": none matched, not an error).
	RestoreCache(ctx context.Context, key string, restoreKeys, paths []string) (string, error)
	// SaveCache packs paths under key: ErrCacheExists if key is taken,
	// ErrCacheEmpty if none of paths exists.
	SaveCache(ctx context.Context, key string, paths []string) error
	// PutArtifact stores files (relative to root) as the run's artifact
	// name: ErrArtifactExists if the run has one of that name.
	PutArtifact(ctx context.Context, name, root string, files []string) error
	// GetArtifact unpacks the run's artifact name into dir:
	// ErrArtifactNotFound if there is none.
	GetArtifact(ctx context.Context, name, dir string) error
	// ListArtifacts names the run's artifacts.
	ListArtifacts(ctx context.Context) ([]string, error)
}

// The stores a runner may have (Transfers.Has, Input.Stores).
const (
	StoreCaches    = "caches"
	StoreArtifacts = "artifacts"
)

// Errors of Transfers.
var (
	ErrCacheExists      = errors.New("the cache key is already saved")
	ErrCacheEmpty       = errors.New("none of the cache paths exists")
	ErrArtifactExists   = errors.New("an artifact with this name already exists on the workflow run")
	ErrArtifactNotFound = errors.New("artifact not found")
)

// Transfer operations of a request event.
const (
	OpCacheRestore  = "cache-restore"
	OpCacheSave     = "cache-save"
	OpArtifactPut   = "artifact-put"
	OpArtifactGet   = "artifact-get"
	OpArtifactsList = "artifact-list"
)

// TransferRequest is the body of a request event: the agent asks its
// runner to move files (Remote) and waits for the Reply on its stdin.
type TransferRequest struct {
	ID          int      `json:"id"`
	Op          string   `json:"op"`
	Key         string   `json:"key,omitempty"`
	RestoreKeys []string `json:"restoreKeys,omitempty"`
	Paths       []string `json:"paths,omitempty"` // cache paths; OpArtifactGet: the one directory
	Name        string   `json:"name,omitempty"`  // an artifact's
	Root        string   `json:"root,omitempty"`  // OpArtifactPut: Files are relative to it
	Files       []string `json:"files,omitempty"`
}

// Reply answers a TransferRequest: one JSON value on the agent's stdin.
type Reply struct {
	ID    int      `json:"id"`
	Key   string   `json:"key,omitempty"`   // OpCacheRestore: the key restored
	Names []string `json:"names,omitempty"` // OpArtifactsList
	Error string   `json:"error,omitempty"` // the request failed
	Code  string   `json:"code,omitempty"`  // which of the Transfers errors it was
}

// errCodes name the Transfers errors on the wire.
var errCodes = map[string]error{"exists": ErrCacheExists, "empty": ErrCacheEmpty,
	"artifact-exists": ErrArtifactExists, "artifact-not-found": ErrArtifactNotFound}

// serveOp runs one operation of a request, filling rep.
type serveOp func(ctx context.Context, t Transfers, req TransferRequest, rep *Reply) error

// serveOps are the operations Serve knows (add one: an op and its entry).
var serveOps = map[string]serveOp{
	OpCacheRestore: func(ctx context.Context, t Transfers, req TransferRequest, rep *Reply) (err error) {
		rep.Key, err = t.RestoreCache(ctx, req.Key, req.RestoreKeys, req.Paths)
		return err
	},
	OpCacheSave: func(ctx context.Context, t Transfers, req TransferRequest, _ *Reply) error {
		return t.SaveCache(ctx, req.Key, req.Paths)
	},
	OpArtifactPut: func(ctx context.Context, t Transfers, req TransferRequest, _ *Reply) error {
		return t.PutArtifact(ctx, req.Name, req.Root, req.Files)
	},
	OpArtifactGet: func(ctx context.Context, t Transfers, req TransferRequest, _ *Reply) error {
		if len(req.Paths) != 1 {
			return errors.New("artifact-get: want one directory")
		}
		return t.GetArtifact(ctx, req.Name, req.Paths[0])
	},
	OpArtifactsList: func(ctx context.Context, t Transfers, _ TransferRequest, rep *Reply) (err error) {
		rep.Names, err = t.ListArtifacts(ctx)
		return err
	},
}

// Serve runs req on t (the runner's side of Remote).
func Serve(ctx context.Context, t Transfers, req TransferRequest) Reply {
	rep := Reply{ID: req.ID}
	op, ok := serveOps[req.Op]
	var err error
	switch {
	case t == nil:
		err = errors.New("the runner has no stores")
	case !ok:
		err = fmt.Errorf("unknown request %q", req.Op)
	default:
		err = op(ctx, t, req, &rep)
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
	stores  []string
	mu      sync.Mutex
	n       int
}

// NewRemote asks through sink and reads the replies from dec; the runner
// has stores (Input.Stores).
func NewRemote(sink Sink, dec *json.Decoder, stores []string) *Remote {
	return &Remote{sink: sink, replies: dec, stores: stores}
}

// Has implements Transfers.
func (t *Remote) Has(store string) bool { return slices.Contains(t.stores, store) }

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

// PutArtifact implements Transfers.
func (t *Remote) PutArtifact(_ context.Context, name, root string, files []string) error {
	_, err := t.call(TransferRequest{Op: OpArtifactPut, Name: name, Root: root, Files: files})
	return err
}

// GetArtifact implements Transfers.
func (t *Remote) GetArtifact(_ context.Context, name, dir string) error {
	_, err := t.call(TransferRequest{Op: OpArtifactGet, Name: name, Paths: []string{dir}})
	return err
}

// ListArtifacts implements Transfers.
func (t *Remote) ListArtifacts(context.Context) ([]string, error) {
	rep, err := t.call(TransferRequest{Op: OpArtifactsList})
	return rep.Names, err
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
