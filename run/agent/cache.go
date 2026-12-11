package agent

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/bigbadbyte/runbox/run/internal/eval"
	"github.com/bigbadbyte/runbox/run/pack"
	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// hashFiles is hashFiles() over the workspace.
func (j *jobRun) hashFiles(patterns []string) (string, error) {
	return pack.HashFiles(j.cfg.Workdir, patterns)
}

// cachePaths resolves cache paths: ~ is HOME, relative paths are under
// the workspace. Patterns (globs, ! exclusions) are not supported.
func (j *jobRun) cachePaths(paths []string) ([]string, error) {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if isPattern(p) {
			return nil, fmt.Errorf("cache path %q: patterns are not supported", p)
		}
		abs, err := j.absPath(p)
		if err != nil {
			return nil, fmt.Errorf("cache path %w", err)
		}
		out = append(out, abs)
	}
	return out, nil
}

// absPath makes p absolute: ~ is HOME (the job's, else the box's),
// relative paths are under the workspace.
func (j *jobRun) absPath(p string) (string, error) {
	home := j.env["HOME"]
	if home == "" {
		home = j.cfg.BaseEnv["HOME"]
	}
	switch {
	case p == "~" || strings.HasPrefix(p, "~/"):
		if home == "" {
			return "", fmt.Errorf("%q: HOME is not set", p)
		}
		p = filepath.Join(home, p[1:])
	case !filepath.IsAbs(p):
		p = filepath.Join(j.cfg.Workdir, p)
	}
	return filepath.Clean(p), nil
}

func isPattern(p string) bool { return strings.ContainsAny(p, "*?[") || strings.HasPrefix(p, "!") }

// jobCache is one entry of the job's caches:, evaluated at restore.
type jobCache struct {
	key      string
	paths    []string
	restored string // the key restored ("": a miss)
}

// restoreCaches restores the job's caches: before its steps. A cache
// that can't be restored is a warning, as with actions/cache.
func (j *jobRun) restoreCaches(ctx context.Context) error {
	if len(j.req.Job.Ext.Caches) == 0 {
		return nil
	}
	if !j.has(StoreCaches) {
		return errors.New("caches: this runner has no cache store")
	}
	env := j.top.exprEnv(nil, "")
	for i, c := range j.req.Job.Ext.Caches {
		jc, restoreKeys, err := j.evalCache(c, env)
		if err != nil {
			return fmt.Errorf("caches[%d]: %w", i, err)
		}
		jc.restored, err = j.cfg.Transfers.RestoreCache(ctx, jc.key, restoreKeys, jc.paths)
		switch {
		case err != nil:
			j.annotate(0, "warning", fmt.Sprintf("caches[%d]: restore: %v", i, err))
		case jc.restored == "":
			j.jobLog("Cache not found for input keys: " + strings.Join(append([]string{jc.key}, restoreKeys...), ", "))
		default:
			j.jobLog("Cache restored from key: " + jc.restored)
		}
		j.caches = append(j.caches, jc)
	}
	return nil
}

func (j *jobRun) evalCache(c *spec.Cache, env *expr.Env) (*jobCache, []string, error) {
	key, err := eval.String(c.Key, env)
	if err != nil || key == "" {
		return nil, nil, errors.Join(errors.New("needs a key"), err)
	}
	paths, err := evalStrings(c.Paths, env)
	if err != nil {
		return nil, nil, err
	}
	resolved, err := j.cachePaths(paths)
	if err != nil {
		return nil, nil, err
	}
	restoreKeys, err := evalStrings(c.RestoreKeys, env)
	return &jobCache{key: key, paths: resolved}, restoreKeys, err
}

func evalStrings(ss []spec.String, env *expr.Env) ([]string, error) {
	out := make([]string, 0, len(ss))
	for _, s := range ss {
		v, err := eval.String(s, env)
		if err != nil {
			return nil, err
		}
		if v != "" {
			out = append(out, v)
		}
	}
	return out, nil
}

// saveCaches saves the job's caches: after a successful job, except
// those restored by their own key. Failures are warnings.
func (j *jobRun) saveCaches(ctx context.Context) {
	for i, c := range j.caches {
		if c.restored == c.key {
			j.jobLog(fmt.Sprintf("Cache hit occurred on the primary key %s, not saving cache.", c.key))
			continue
		}
		if msg := saveMessage(j.cfg.Transfers.SaveCache(ctx, c.key, c.paths), c.key); msg.level != "" {
			j.annotate(0, msg.level, fmt.Sprintf("caches[%d]: %s", i, msg.text))
		} else {
			j.jobLog(msg.text)
		}
	}
}

// message is a line to log (level "") or an annotation.
type message struct{ level, text string }

// saveMessage reports a cache save as actions/cache does.
func saveMessage(err error, key string) message {
	switch {
	case err == nil:
		return message{"", "Cache saved with key: " + key}
	case errors.Is(err, ErrCacheExists):
		return message{"", fmt.Sprintf("Failed to save: Unable to reserve cache with key %s, another job may be creating this cache.", key)}
	case errors.Is(err, ErrCacheEmpty):
		return message{"warning", "Path Validation Error: Path(s) specified in the action for caching do(es) not exist, hence no cache is being saved."}
	}
	return message{"warning", "Failed to save: " + err.Error()}
}

// has says whether the runner has store.
func (j *jobRun) has(store string) bool { return j.cfg.Transfers != nil && j.cfg.Transfers.Has(store) }

// jobLog logs a line of the job's own (no step).
func (j *jobRun) jobLog(text string) {
	j.send(Event{Type: EvLog, Stream: "stdout", Text: j.masker.Apply(text)})
}
