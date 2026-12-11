package agent

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/bigbadbyte/runbox/run/internal/eval"
	"github.com/bigbadbyte/runbox/spec"
)

// runScript runs a `run:` step: the script (its ${{ }} evaluated) in a
// temporary file started by the step's shell, then the file commands.
func runScript(ctx context.Context, r *stepRun) (int, error) {
	env := r.exprEnv()
	script, err := eval.String(*r.step.Run, env)
	if err != nil {
		return 0, fmt.Errorf("run: %w", err)
	}
	shellName, err := eval.String(r.defaultsRun(r.step.Shell, func(d *spec.Defaults) spec.String { return d.Shell }), env)
	if err != nil {
		return 0, fmt.Errorf("shell: %w", err)
	}
	sh, err := shellFor(shellName)
	if err != nil {
		return 0, err
	}
	dir, err := eval.String(r.defaultsRun(r.step.WorkingDirectory, func(d *spec.Defaults) spec.String { return d.WorkingDirectory }), env)
	if err != nil {
		return 0, fmt.Errorf("working-directory: %w", err)
	}
	h := r.j.cfg.Host
	path, err := h.TempFile("runbox-step-*" + sh.Ext)
	if err != nil {
		return 0, err
	}
	defer h.Remove(path) //nolint:errcheck // best effort
	if err := h.WriteFile(path, []byte(script)); err != nil {
		return 0, err
	}
	if err := r.openFiles(); err != nil {
		return 0, err
	}
	defer r.closeFiles()
	code, err := r.exec(ctx, Proc{Args: sh.args(path), Dir: r.j.workdir(dir)})
	if ferr := r.applyFiles(); ferr != nil && err == nil {
		err = ferr
	}
	return code, err
}

// exec starts p with the step's environment and its output split in
// lines: stdout lines may be workflow commands; the rest are logged.
func (r *stepRun) exec(ctx context.Context, p Proc) (int, error) {
	p.Env = envList(r.procEnv())
	var mu sync.Mutex // one line at a time: commands change the masker
	out := &lineWriter{fn: func(l string) {
		mu.Lock()
		defer mu.Unlock()
		if !r.handleLine(l) {
			r.log("stdout", l)
		}
	}}
	errw := &lineWriter{fn: func(l string) {
		mu.Lock()
		defer mu.Unlock()
		r.log("stderr", l)
	}}
	p.Stdout, p.Stderr = out, errw
	proc, err := r.j.cfg.Host.Start(ctx, p)
	if err != nil {
		return 0, &startError{p.Args[0], err}
	}
	code, err := proc.Wait()
	out.Flush()
	errw.Flush()
	return code, err
}

// procEnv is the environment of the step's processes.
func (r *stepRun) procEnv() map[string]string {
	env := r.j.processEnv(merged(r.f.githubEnv(), r.f.env, r.env, r.extra))
	for k, v := range r.files {
		env[k] = v
	}
	return env
}

// startError: a process could not be started.
type startError struct {
	name string
	err  error
}

func (e *startError) Error() string { return fmt.Sprintf("start %s: %v", e.name, e.err) }
func (e *startError) Unwrap() error { return e.err }

// openFiles creates the file command files (GITHUB_* and RUNBOX_* name
// the same file).
func (r *stepRun) openFiles() error {
	r.files = map[string]string{}
	for _, fc := range fileCommands {
		p, err := r.j.cfg.Host.TempFile("runbox-" + strings.ToLower(fc.runbox) + "-*")
		if err != nil {
			r.closeFiles()
			return err
		}
		r.files[fc.github], r.files[fc.runbox] = p, p
	}
	return nil
}

func (r *stepRun) closeFiles() {
	for _, fc := range fileCommands {
		if p, ok := r.files[fc.github]; ok {
			r.j.cfg.Host.Remove(p) //nolint:errcheck // best effort
		}
	}
}

// fileApplier applies one file command's content after a step.
type fileApplier func(r *stepRun, content string) error

// fileAppliers is keyed by the GITHUB_* name (add a command: add an entry).
var fileAppliers = map[string]fileApplier{
	"GITHUB_OUTPUT":       applyOutput,
	"GITHUB_ENV":          applyEnv,
	"GITHUB_PATH":         applyPath,
	"GITHUB_STEP_SUMMARY": applySummary,
	"GITHUB_STATE":        applyState,
}

// applyFiles reads the file commands the step wrote.
func (r *stepRun) applyFiles() error {
	for _, fc := range fileCommands {
		apply, ok := fileAppliers[fc.github]
		if !ok {
			continue
		}
		b, err := r.j.cfg.Host.ReadFile(r.files[fc.github])
		if err != nil {
			return fmt.Errorf("%s: %w", fc.github, err)
		}
		if len(b) == 0 {
			continue
		}
		if err := apply(r, string(b)); err != nil {
			return fmt.Errorf("%s: %w", fc.github, err)
		}
	}
	return nil
}

func applyOutput(r *stepRun, s string) error {
	kv, err := ParseKeyValues(s)
	if err != nil {
		return err
	}
	for _, k := range sortedKeys(kv) {
		r.setOutput(k, kv[k])
	}
	return nil
}

// setOutput sets steps.<id>.outputs.<k>; a job's step reports it.
func (r *stepRun) setOutput(k, v string) {
	if id := r.step.ID.Value; id != "" {
		r.f.stepState(id)["outputs"].(map[string]any)[k] = v
	}
	if r.f.outer == nil {
		r.send(Event{Type: EvOutput, Key: k, Value: r.masker.Apply(v)})
	}
}

func applyEnv(r *stepRun, s string) error {
	kv, err := ParseKeyValues(s)
	if err != nil {
		return err
	}
	for k, v := range kv {
		r.j.env[k] = v
	}
	return nil
}

func applyPath(r *stepRun, s string) error {
	p := ParsePath(s)
	for i, k := 0, len(p)-1; i < k; i, k = i+1, k-1 {
		p[i], p[k] = p[k], p[i]
	}
	r.j.paths = append(p, r.j.paths...)
	return nil
}

func applySummary(r *stepRun, s string) error {
	r.send(Event{Type: EvSummary, Text: r.masker.Apply(s)})
	return nil
}

// lineWriter calls fn per line written (without the newline; a trailing
// \r is dropped). Flush sends a last unterminated line.
type lineWriter struct {
	fn  func(string)
	buf bytes.Buffer
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	for {
		i := bytes.IndexByte(w.buf.Bytes(), '\n')
		if i < 0 {
			return len(p), nil
		}
		line := string(w.buf.Next(i + 1))
		w.fn(strings.TrimRight(line, "\r\n"))
	}
}

// Flush sends what is left.
func (w *lineWriter) Flush() {
	if w.buf.Len() > 0 {
		w.fn(strings.TrimRight(w.buf.String(), "\r"))
		w.buf.Reset()
	}
}
