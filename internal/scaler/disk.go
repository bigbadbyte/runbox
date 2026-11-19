package scaler

import "context"

// RunnerDisk provisions per-runner disk images.
type RunnerDisk interface {
	Prepare(name string) (dockerDir, workDir string, err error)
	Release(name string) error
}

// Refresher, if a RunnerDisk implements it, is offered every finished runner
// after its container is confirmed gone and before Release (its data is
// quiescent): a cloned volume may promote it to the next base (rfc GHA-032).
type Refresher interface {
	Finished(ctx context.Context, name string, job JobInfo)
}
