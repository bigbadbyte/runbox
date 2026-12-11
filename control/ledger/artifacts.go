package ledger

import (
	"context"
	"io"

	"github.com/bigbadbyte/runbox/control/sched"
	rstore "github.com/bigbadbyte/runbox/run/store"
)

// Artifacts are the held run's artifacts in process: every call needs the
// run's current lease, as the API's worker artifact endpoints do.
type Artifacts struct {
	Queue *sched.Queue
	Store rstore.Artifacts
}

// PutArtifact stores r as the leased run's artifact name.
func (a Artifacts) PutArtifact(ctx context.Context, l sched.Lease, name string, r io.Reader) error {
	if err := a.Queue.Holds(l); err != nil {
		return err
	}
	return a.Store.Put(ctx, l.ID, name, r)
}

// LeaseArtifact opens the leased run's artifact name.
func (a Artifacts) LeaseArtifact(ctx context.Context, l sched.Lease, name string) (io.ReadCloser, error) {
	if err := a.Queue.Holds(l); err != nil {
		return nil, err
	}
	return a.Store.Get(ctx, l.ID, name)
}

// LeaseArtifacts names the leased run's artifacts.
func (a Artifacts) LeaseArtifacts(ctx context.Context, l sched.Lease) ([]string, error) {
	if err := a.Queue.Holds(l); err != nil {
		return nil, err
	}
	return a.Store.List(ctx, l.ID)
}
