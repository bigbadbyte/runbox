package exec

import "sort"

// Result is a job's (or an instance's) conclusion, as GitHub names it in
// needs.<id>.result.
type Result string

// Results.
const (
	Success   Result = "success"
	Failure   Result = "failure"
	Cancelled Result = "cancelled"
	Skipped   Result = "skipped"
)

// InstanceReport is one matrix instance of a job.
type InstanceReport struct {
	Name    string
	Result  Result
	Outputs map[string]string
	Err     error // why it failed, if the runner or an expression said so
}

// JobReport is one job of the plan.
type JobReport struct {
	ID        string
	Result    Result
	Outputs   map[string]string // merged over the instances
	Instances []InstanceReport
	Err       error // a job-level error: its if:, its matrix
}

// Report is the whole run.
type Report struct {
	Result Result
	Jobs   []*JobReport // plan order
}

// Job returns a job's report, or nil.
func (r *Report) Job(id string) *JobReport {
	for _, j := range r.Jobs {
		if j.ID == id {
			return j
		}
	}
	return nil
}

// overall: failure if any job failed, else cancelled if any was, else success.
func overall(jobs []*JobReport) Result {
	out := Success
	for _, j := range jobs {
		switch {
		case j.Result == Failure:
			return Failure
		case j.Result == Cancelled:
			out = Cancelled
		}
	}
	return out
}

// conclude folds instance results: any failure fails the job, then any
// cancellation cancels it; no instances (or all skipped) is skipped.
func conclude(insts []InstanceReport) Result {
	out := Skipped
	for _, in := range insts {
		switch in.Result {
		case Failure:
			return Failure
		case Cancelled:
			out = Cancelled
		case Success:
			if out == Skipped {
				out = Success
			}
		}
	}
	return out
}

// mergeOutputs: instances in order; a later non-empty value wins (GitHub
// keeps the last value written by any matrix instance).
func mergeOutputs(insts []InstanceReport) map[string]string {
	out := map[string]string{}
	for _, in := range insts {
		keys := make([]string, 0, len(in.Outputs))
		for k := range in.Outputs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if v := in.Outputs[k]; v != "" || out[k] == "" {
				out[k] = v
			}
		}
	}
	return out
}
