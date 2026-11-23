package sandbox

import (
	"bytes"
	"context"
)

// Result is the collected outcome of Run.
type Result struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// RunOptions tunes Run.
type RunOptions struct {
	// MergeStderr sends stderr to Stdout (for backends without FeatureStderr).
	MergeStderr bool
}

// Run starts p in sb, waits for it and collects its output. p.Stdout and
// p.Stderr are replaced by buffers.
func Run(ctx context.Context, sb Sandbox, p ProcessSpec, opts RunOptions) (Result, error) {
	var stdout, stderr bytes.Buffer
	p.Stdout = &stdout
	p.Stderr = &stderr
	if opts.MergeStderr {
		p.Stderr = nil
	}
	proc, err := sb.Exec(ctx, p)
	if err != nil {
		return Result{}, err
	}
	st, err := proc.Wait(ctx)
	if err != nil {
		return Result{}, err
	}
	return Result{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: st.Code}, nil
}
