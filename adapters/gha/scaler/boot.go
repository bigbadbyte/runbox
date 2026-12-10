package scaler

import (
	"bufio"
	"bytes"
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/bigbadbyte/runbox/hub"
)

// FileReader reads a file from a runner's sandbox (hub.Reader). The start
// timeout needs it; a Sandboxes without it can't tell a runner booted.
type FileReader interface {
	ReadFile(ctx context.Context, client string, h hub.Handle, path string) ([]byte, error)
}

// PhasesFile is where the runner image writes "<mark> <unix seconds>"
// lines (gha-scaleset's image contract; RFC 002: a CI profile's own, set
// once at startup).
var PhasesFile = "/run/gha-phases"

// readTimeout bounds one phases-file read (gha-scaleset's).
const readTimeout = 5 * time.Second

// checkBooted (start timeout on) reads the phases file of runners that
// haven't reported runner_start yet and marks them booted once they have
// (gha-scaleset checkBooted). The reads happen outside the lock.
func (s *Scaler) checkBooted(ctx context.Context) {
	if s.live().StartTimeout <= 0 || s.files == nil {
		return
	}
	s.mu.Lock()
	var pending []*runner
	for _, r := range s.runners {
		if !r.booted && !r.busy && !r.pending {
			pending = append(pending, r)
		}
	}
	s.mu.Unlock()
	for _, r := range pending {
		rctx, cancel := context.WithTimeout(ctx, readTimeout)
		b, err := s.files.ReadFile(rctx, s.o.Client, r.handle, PhasesFile)
		cancel()
		if err == nil && runnerStarted(b) {
			s.mu.Lock()
			r.booted = true
			s.mu.Unlock()
		}
	}
}

// runnerStarted: the phases file has a valid runner_start mark.
func runnerStarted(b []byte) bool {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 || f[0] != "runner_start" {
			continue
		}
		if sec, err := strconv.ParseFloat(f[1], 64); err == nil && sec > 0 {
			return true
		}
	}
	return false
}

// enforceStartLocked replaces runners that haven't booted StartTimeout
// after creation (stuck image pull, registration or dockerd); GitHub then
// hands a waiting job to the replacement. Adopted and busy runners count
// as booted.
func (s *Scaler) enforceStartLocked(ctx context.Context) {
	to := s.live().StartTimeout
	if to <= 0 {
		return
	}
	now := s.o.Now()
	for name, r := range s.runners {
		if !r.booted && !r.busy && !r.pending && now.Sub(r.started) > to {
			s.log.Warn("runner timed out", "runner", name, "timeout", "start")
			s.retireLocked(ctx, name, "start timeout", ReasonStartTimeout)
		}
	}
}
