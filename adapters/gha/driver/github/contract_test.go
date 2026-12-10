package github

import (
	"testing"

	"github.com/actions/scaleset"
	"github.com/bigbadbyte/runbox/adapters/ci/ci/citest"
)

// The shared pool contract (adapters/ci/ci/citest), for what works without
// a live session: Register needs the scale set Run creates.
func TestPoolContract(t *testing.T) {
	citest.RunChecks(t, func(t *testing.T) citest.Harness {
		f := newFakeGitHub(t)
		return citest.Harness{Pool: openPool(t, f, f.spec()), Driver: Name, AddJob: func(*testing.T) {
			f.do(func() { f.sessionStats = scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: 1} })
		}}
	})
}
