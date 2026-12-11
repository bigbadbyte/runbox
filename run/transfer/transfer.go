// Package transfer implements the agent's Transfers port over the run's
// stores (RFC 008, QUESTIONS.md Q41): a Packer turns the job's paths into
// a stream and back where the job runs (Local: this process; a runner's
// own Packer: inside its box), and run/store keeps the streams. The store
// never sees the job's filesystem.
package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/pack"
	"github.com/bigbadbyte/runbox/run/store"
)

// Packer packs paths where the job runs (pack.ErrEmpty: none exists) and
// unpacks a stream into them.
type Packer interface {
	Pack(ctx context.Context, w io.Writer, paths []string) error
	Unpack(ctx context.Context, r io.Reader, paths []string) error
}

// Local packs in this process (run/pack): the job runs on this host.
type Local struct{}

// Pack implements Packer.
func (Local) Pack(_ context.Context, w io.Writer, paths []string) error { return pack.Pack(w, paths) }

// Unpack implements Packer.
func (Local) Unpack(_ context.Context, r io.Reader, paths []string) error {
	return pack.Unpack(r, paths)
}

// Stores implements agent.Transfers.
type Stores struct {
	Caches store.Caches
	Packer Packer
}

var _ agent.Transfers = Stores{}

// RestoreCache implements agent.Transfers.
func (s Stores) RestoreCache(ctx context.Context, key string, restoreKeys, paths []string) (string, error) {
	rc, got, err := s.Caches.Restore(ctx, key, restoreKeys)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer rc.Close()
	if err := s.Packer.Unpack(ctx, rc, paths); err != nil {
		return "", fmt.Errorf("unpack %s: %w", got, err)
	}
	return got, nil
}

// SaveCache implements agent.Transfers: the stream goes to the store as it
// is packed; a failed pack leaves nothing saved.
func (s Stores) SaveCache(ctx context.Context, key string, paths []string) error {
	pr, pw := io.Pipe()
	packed := make(chan error, 1)
	go func() {
		err := s.Packer.Pack(ctx, pw, paths)
		pw.CloseWithError(err) //nolint:errcheck // always nil
		packed <- err
	}()
	err := s.Caches.Save(ctx, key, pr)
	pr.CloseWithError(errors.New("transfer: the store stopped reading")) //nolint:errcheck // always nil
	perr := <-packed
	switch {
	case errors.Is(perr, pack.ErrEmpty):
		return agent.ErrCacheEmpty
	case errors.Is(err, store.ErrExists):
		return fmt.Errorf("%w: %v", agent.ErrCacheExists, err)
	case err != nil:
		return err
	case perr != nil:
		return fmt.Errorf("pack: %w", perr)
	}
	return nil
}
