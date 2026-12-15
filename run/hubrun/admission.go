package hubrun

import (
	"context"
	"errors"
	"time"

	"github.com/bigbadbyte/runbox/hub"
)

// Waits between admission retries: the hub's RetryAfter, within these.
var (
	minAdmissionWait = 100 * time.Millisecond
	maxAdmissionWait = 5 * time.Second
)

// create creates j's sandbox. A hub with no room now (a full quota or
// admission's "not yet") is asked again until it has room or ctx ends: a
// run's jobs may need more sandboxes at once than the hub allows.
func create(ctx context.Context, s Sandboxes, client string, j hub.Job) (hub.Handle, error) {
	for {
		h, _, err := s.Create(ctx, client, j)
		var ref *hub.Refusal
		if !errors.As(err, &ref) {
			return h, err
		}
		t := time.NewTimer(min(max(ref.RetryAfter, minAdmissionWait), maxAdmissionWait))
		select {
		case <-ctx.Done():
			t.Stop()
			return h, err
		case <-t.C:
		}
	}
}
