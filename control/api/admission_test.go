package api

import (
	"testing"

	"github.com/bigbadbyte/runbox/control/sched"
)

// big needs 2 cores and 8 GiB in one job and 50 MiB of disk in another; an
// expression needs nothing at admission.
const big = `on: push
jobs:
  a: {runs-on: x, resources: {cpus: 2, memoryMB: 8192}, steps: [{run: "true"}]}
  b: {runs-on: x, resources: {diskMB: 50, cpus: "${{ inputs.n }}"}, steps: [{run: "true"}]}
`

// A run's needs are the most its jobs ask for in literal resources.
func TestRunNeeds(t *testing.T) {
	f := newFixture(t)
	run := f.submit(t, SubmitRequest{Workflow: "big", Source: big})
	if run.Needs == nil || *run.Needs != (sched.Resources{CPUs: 2, MemoryMB: 8192, DiskMB: 50}) {
		t.Fatalf("%+v", run.Needs)
	}
	if small := f.submit(t, SubmitRequest{Workflow: "ci", Source: wf}); small.Needs != nil {
		t.Fatalf("%+v", small.Needs)
	}
}

// A worker leases only runs that fit the capacity it sends.
func TestLeaseCapacity(t *testing.T) {
	f := workFixture(t)
	f.submit(t, SubmitRequest{Workflow: "big", Source: big})
	var reply LeaseReply
	req := LeaseRequest{Worker: "w", Labels: []string{"*"}, Capacity: &sched.Resources{MemoryMB: 4096}}
	if code := f.do(t, workTok, "POST /api/v1/worker/lease", req, &reply); code != 200 || reply.Lease != nil {
		t.Fatal(code, reply)
	}
	req.Capacity = &sched.Resources{CPUs: 4, MemoryMB: 8192}
	if code := f.do(t, workTok, "POST /api/v1/worker/lease", req, &reply); code != 200 || reply.Lease == nil {
		t.Fatal(code, reply)
	}
}

// A pool's demand counts only runs its runners' capacity fits; a runner
// registered with a small capacity can't lease a big run.
func TestPoolCapacity(t *testing.T) {
	f := poolFixture(t)
	f.submit(t, SubmitRequest{Workflow: "big", Source: big})
	if st := f.status(t, "?labels=x&memoryMB=4096"); st.Demand != 0 {
		t.Fatalf("%+v", st)
	}
	if st := f.status(t, "?labels=x&memoryMB=8192&cpus=2.5&diskMB=50"); st.Demand != 1 {
		t.Fatalf("%+v", st)
	}
	for _, q := range []string{"?cpus=x", "?memoryMB=-1"} {
		if code := f.do(t, poolTok, "GET /api/v1/pool/status"+q, nil, nil); code != 400 {
			t.Fatal(q, code)
		}
	}
	var reg Registration
	req := RegisterRequest{Name: "small", Labels: []string{"x"}, Capacity: &sched.Resources{MemoryMB: 1024}}
	if code := f.do(t, poolTok, "POST /api/v1/pool/runners", req, &reg); code != 201 {
		t.Fatal(code)
	}
	var reply LeaseReply
	if code := f.do(t, reg.Token, "POST /api/v1/worker/lease", LeaseRequest{Worker: "small"}, &reply); code != 200 || reply.Lease != nil {
		t.Fatal(code, reply)
	}
}
