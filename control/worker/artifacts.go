package worker

import (
	"context"
	"fmt"
	"io"

	"github.com/bigbadbyte/runbox/control/sched"
	rstore "github.com/bigbadbyte/runbox/run/store"
)

// Artifacts keep the held run's artifacts (RFC 008); every call needs the
// run's current lease. ledger.Artifacts implements it in process,
// control/client over the API.
type Artifacts interface {
	PutArtifact(ctx context.Context, l sched.Lease, name string, r io.Reader) error
	LeaseArtifact(ctx context.Context, l sched.Lease, name string) (io.ReadCloser, error)
	LeaseArtifacts(ctx context.Context, l sched.Lease) ([]string, error)
}

// leaseArtifacts are a run store's artifacts through the run's lease: the
// runner sees only its own run's (another run is rstore.ErrNotFound).
type leaseArtifacts struct {
	a Artifacts
	l sched.Lease
}

var _ rstore.Artifacts = leaseArtifacts{}

func (s leaseArtifacts) own(run string) error {
	if run != s.l.ID {
		return fmt.Errorf("%w: run %s is not the held run", rstore.ErrNotFound, run)
	}
	return nil
}

func (s leaseArtifacts) Put(ctx context.Context, run, name string, r io.Reader) error {
	if err := s.own(run); err != nil {
		return err
	}
	return s.a.PutArtifact(ctx, s.l, name, r)
}

func (s leaseArtifacts) Get(ctx context.Context, run, name string) (io.ReadCloser, error) {
	if err := s.own(run); err != nil {
		return nil, err
	}
	return s.a.LeaseArtifact(ctx, s.l, name)
}

func (s leaseArtifacts) List(ctx context.Context, run string) ([]string, error) {
	if err := s.own(run); err != nil {
		return nil, err
	}
	return s.a.LeaseArtifacts(ctx, s.l)
}
