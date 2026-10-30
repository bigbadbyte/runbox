package github

import (
	"testing"
	"time"

	"github.com/actions/scaleset"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/ci"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
)

func TestRegistered(t *testing.T) {
	d, err := ci.Get(Name)
	if err != nil {
		t.Fatal(err)
	}
	if d.Image().Contract != Contract {
		t.Fatalf("contract %q", d.Image().Contract)
	}
}

// The config's driver list and the registry must agree (every listed driver is
// compiled in; nothing registered is unreachable from config).
func TestConfigDriversMatchRegistry(t *testing.T) {
	reg := ci.Names()
	if len(reg) != len(config.Drivers) {
		t.Fatalf("registry %v vs config %v", reg, config.Drivers)
	}
	for i := range reg {
		if reg[i] != config.Drivers[i] {
			t.Fatalf("registry %v vs config %v", reg, config.Drivers)
		}
	}
}

func TestToEvent(t *testing.T) {
	if ev := ToEvent(nil); ev.Demand != -1 || len(ev.Started) != 0 {
		t.Fatalf("nil message: %+v", ev)
	}
	q := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	base := scaleset.JobMessageBase{JobID: "j1", JobDisplayName: "build", OwnerName: "bigbadbyte", RepositoryName: "lib-devops",
		JobWorkflowRef: "bigbadbyte/lib-devops/.github/workflows/ci.yml@refs/heads/main", QueueTime: q, RunnerAssignTime: q.Add(time.Minute), RunnerRequestID: 42}
	msg := &scaleset.RunnerScaleSetMessage{
		Statistics:           &scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: 3},
		JobAvailableMessages: []*scaleset.JobAvailable{{JobMessageBase: base}},
		JobStartedMessages:   []*scaleset.JobStarted{{RunnerName: "r1", JobMessageBase: base}},
		JobCompletedMessages: []*scaleset.JobCompleted{{RunnerName: "r1", Result: "Succeeded", JobMessageBase: base}},
	}
	ev := ToEvent(msg)
	if ev.Demand != 3 || len(ev.Available) != 1 || ev.Available[0].Ref != "42" {
		t.Fatalf("demand/available: %+v", ev)
	}
	s := ev.Started[0]
	if s.Runner != "r1" || s.Job.Owner != "bigbadbyte" || s.Job.Repository != "lib-devops" || s.Job.WorkflowRef != base.JobWorkflowRef ||
		s.Job.Name != "build" || !s.Job.QueuedAt.Equal(q) || s.Job.AssignedAt.Sub(s.Job.QueuedAt) != time.Minute {
		t.Fatalf("started: %+v", s)
	}
	if c := ev.Completed[0]; c.Result != "succeeded" {
		t.Fatalf("result should be lower-cased: %+v", c)
	}
}

func TestMissingLabels(t *testing.T) {
	if m := MissingLabels([]string{"self-hosted", "Linux", "X64", "bbb-ci"}, []string{"bbb-ci", "self-hosted", "linux", "x64"}); len(m) != 0 {
		t.Fatalf("case-insensitive match failed: %v", m)
	}
	if m := MissingLabels([]string{"bbb-ci"}, []string{"bbb-ci", "self-hosted"}); len(m) != 1 || m[0] != "self-hosted" {
		t.Fatalf("missing: %v", m)
	}
}
