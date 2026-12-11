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
// unpacks a stream into them. PackFiles packs an artifact's files
// (relative to root) as one path (pack.PackFiles).
type Packer interface {
	Pack(ctx context.Context, w io.Writer, paths []string) error
	Unpack(ctx context.Context, r io.Reader, paths []string) error
	PackFiles(ctx context.Context, w io.Writer, root string, files []string) error
}

// Local packs in this process (run/pack): the job runs on this host.
type Local struct{}

// Pack implements Packer.
func (Local) Pack(_ context.Context, w io.Writer, paths []string) error { return pack.Pack(w, paths) }

// Unpack implements Packer.
func (Local) Unpack(_ context.Context, r io.Reader, paths []string) error {
	return pack.Unpack(r, paths)
}

// PackFiles implements Packer.
func (Local) PackFiles(_ context.Context, w io.Writer, root string, files []string) error {
	return pack.PackFiles(w, root, files)
}

// Stores implements agent.Transfers. A nil store is one the runner lacks.
type Stores struct {
	Caches    store.Caches
	Artifacts store.Artifacts
	Run       string // the run whose artifacts are put and got
	Packer    Packer
}

var _ agent.Transfers = Stores{}

// Names are the stores s has (agent.Input.Stores).
func (s Stores) Names() []string {
	var out []string
	if s.Caches != nil {
		out = append(out, agent.StoreCaches)
	}
	if s.Artifacts != nil {
		out = append(out, agent.StoreArtifacts)
	}
	return out
}

// Has implements agent.Transfers.
func (s Stores) Has(name string) bool {
	return name == agent.StoreCaches && s.Caches != nil || name == agent.StoreArtifacts && s.Artifacts != nil
}

// RestoreCache implements agent.Transfers.
func (s Stores) RestoreCache(ctx context.Context, key string, restoreKeys, paths []string) (string, error) {
	if s.Caches == nil {
		return "", errNoStore(agent.StoreCaches)
	}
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
	if s.Caches == nil {
		return errNoStore(agent.StoreCaches)
	}
	perr, err := stream(func(w io.Writer) error { return s.Packer.Pack(ctx, w, paths) },
		func(r io.Reader) error { return s.Caches.Save(ctx, key, r) })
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

// stream runs pack into save through a pipe: the store reads as the
// stream is made, and a failed pack fails the save (nothing is kept).
func stream(pack func(io.Writer) error, save func(io.Reader) error) (perr, err error) {
	pr, pw := io.Pipe()
	packed := make(chan error, 1)
	go func() {
		err := pack(pw)
		pw.CloseWithError(err) //nolint:errcheck // always nil
		packed <- err
	}()
	err = save(pr)
	pr.CloseWithError(errors.New("transfer: the store stopped reading")) //nolint:errcheck // always nil
	return <-packed, err
}

func errNoStore(name string) error { return fmt.Errorf("transfer: the runner has no %s store", name) }

// PutArtifact implements agent.Transfers.
func (s Stores) PutArtifact(ctx context.Context, name, root string, files []string) error {
	if s.Artifacts == nil {
		return errNoStore(agent.StoreArtifacts)
	}
	perr, err := stream(func(w io.Writer) error { return s.Packer.PackFiles(ctx, w, root, files) },
		func(r io.Reader) error { return s.Artifacts.Put(ctx, s.Run, name, r) })
	switch {
	case errors.Is(err, store.ErrExists):
		return fmt.Errorf("%w: %v", agent.ErrArtifactExists, err)
	case err != nil:
		return err
	case perr != nil:
		return fmt.Errorf("pack: %w", perr)
	}
	return nil
}

// GetArtifact implements agent.Transfers.
func (s Stores) GetArtifact(ctx context.Context, name, dir string) error {
	if s.Artifacts == nil {
		return errNoStore(agent.StoreArtifacts)
	}
	rc, err := s.Artifacts.Get(ctx, s.Run, name)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w: %s", agent.ErrArtifactNotFound, name)
	}
	if err != nil {
		return err
	}
	defer rc.Close()
	if err := s.Packer.Unpack(ctx, rc, []string{dir}); err != nil {
		return fmt.Errorf("unpack %s: %w", name, err)
	}
	return nil
}

// ListArtifacts implements agent.Transfers.
func (s Stores) ListArtifacts(ctx context.Context) ([]string, error) {
	if s.Artifacts == nil {
		return nil, errNoStore(agent.StoreArtifacts)
	}
	return s.Artifacts.List(ctx, s.Run)
}
