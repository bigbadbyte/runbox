package scaler

import (
	"context"
	"time"

	"github.com/bigbadbyte/runbox/hub"
)

// RunnerInfo is a snapshot of one tracked runner (resource metrics).
type RunnerInfo struct {
	Name string
	// Container is the sandbox's backend id (the runner's container, or a
	// host runner's network holder); "" until the scaler has seen it.
	Container string
	Busy      bool
	Started   time.Time
	Job       JobInfo
	Image     RunnerImage
}

// RunnerHook hears about one runner (Options.BeforeRemove).
type RunnerHook func(RunnerInfo)

// listTimeout bounds the sandbox listing behind RunnerInfos.
const listTimeout = 5 * time.Second

// RunnerInfos returns a snapshot of all tracked runners. Container ids not
// known yet are looked up in the sandbox list first.
func (s *Scaler) RunnerInfos() []RunnerInfo {
	ctx, cancel := context.WithTimeout(context.Background(), listTimeout)
	defer cancel()
	infos, err := s.sb.List(ctx, s.o.Client)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.learnIDsLocked(infos)
	}
	out := make([]RunnerInfo, 0, len(s.runners))
	for _, r := range s.runners {
		out = append(out, r.info())
	}
	return out
}

// learnIDsLocked records the backend ids of tracked runners.
func (s *Scaler) learnIDsLocked(infos []hub.SandboxInfo) {
	ids := make(map[hub.Handle]string, len(infos))
	for _, i := range infos {
		ids[i.Handle] = i.ID
	}
	for _, r := range s.runners {
		if id := ids[r.handle]; r.container == "" && id != "" {
			r.container = id
		}
	}
}

// learnIDs looks up the backend ids of new runners (the hub lists from
// memory). Failures leave them for Sync or the next snapshot.
func (s *Scaler) learnIDs(ctx context.Context) {
	if infos, err := s.sb.List(ctx, s.o.Client); err == nil {
		s.learnIDsLocked(infos)
	}
}

func (r *runner) info() RunnerInfo {
	return RunnerInfo{Name: r.name, Container: r.container, Busy: r.busy, Started: r.started, Job: r.job, Image: r.image}
}

// beforeRemoveLocked calls Options.BeforeRemove once per runner whose
// container is known: before its removal, or when it is already gone.
func (s *Scaler) beforeRemoveLocked(r *runner) {
	if r.finished || r.container == "" || s.o.BeforeRemove == nil {
		return
	}
	r.finished = true
	s.o.BeforeRemove(r.info())
}
