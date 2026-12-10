package logs

import (
	"fmt"
	"io"
	"sync"

	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
)

// Console writes step logs and job results as text; safe for concurrent jobs.
// Quiet keeps only annotations and results.
type Console struct {
	mu    sync.Mutex
	w     io.Writer
	quiet bool
}

// NewConsole returns a Console writing to w.
func NewConsole(w io.Writer, quiet bool) *Console { return &Console{w: w, quiet: quiet} }

func (p *Console) Event(inst string, e agent.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e.JobAttempt > 1 {
		inst = fmt.Sprintf("%s#%d", inst, e.JobAttempt)
	}
	switch {
	case e.Type == agent.EvStepStart && !p.quiet:
		fmt.Fprintf(p.w, "[%s] ▶ %s\n", inst, e.Name)
	case e.Type == agent.EvLog && !p.quiet:
		fmt.Fprintf(p.w, "[%s]   %s\n", inst, e.Text)
	case e.Type == agent.EvAnnot:
		fmt.Fprintf(p.w, "[%s] %s: %s\n", inst, e.Level, e.Text)
	case e.Type == agent.EvStepEnd && e.Conclusion != agent.Success && !p.quiet:
		fmt.Fprintf(p.w, "[%s] ◀ %s%s\n", inst, e.Conclusion, attempt(e.Attempt))
	}
}

// attempt is " (attempt n)" for a retried step, else "".
func attempt(n int) string {
	if n > 1 {
		return fmt.Sprintf(" (attempt %d)", n)
	}
	return ""
}

func (p *Console) Report(r *exec.Report) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, j := range r.Jobs {
		line := fmt.Sprintf("%-10s %s", j.Result, j.ID)
		if j.Err != nil {
			line += ": " + j.Err.Error()
		}
		fmt.Fprintln(p.w, line)
		for _, in := range j.Instances {
			if in.Err != nil {
				fmt.Fprintf(p.w, "  %s: %v\n", in.Name, in.Err)
			}
		}
	}
	fmt.Fprintf(p.w, "workflow: %s\n", r.Result)
}
