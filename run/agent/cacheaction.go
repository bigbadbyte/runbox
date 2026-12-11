package agent

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// cacheInputs are actions/cache's inputs (v4).
var cacheInputs = []string{"path", "key", "restore-keys", "upload-chunk-size", "enableCrossOsArchive", "fail-on-cache-miss",
	"lookup-only", "save-always"}

func init() {
	registerNative("actions/cache", native{inputs: cacheInputs, accepts: cacheAccepts, run: runCache})
}

// cacheAccepts: the runner has a cache store, and the step asks for what
// the native cache does (plain paths; no lookup-only).
func cacheAccepts(r *stepRun, with map[string]string) bool {
	if r.j.cfg.Transfers == nil || inputBool(with, "lookup-only") {
		return false
	}
	for _, p := range inputList(with, "path") {
		if isPattern(p) {
			return false
		}
	}
	return true
}

// runCache restores the cache and queues its save (post-if: success()).
func runCache(ctx context.Context, r *stepRun, with map[string]string) (int, error) {
	key, _ := lookupFold(with, "key")
	if key == "" {
		return 1, fmt.Errorf("Input required and not supplied: key")
	}
	raw := inputList(with, "path")
	if len(raw) == 0 {
		return 1, fmt.Errorf("Input required and not supplied: path")
	}
	paths, err := r.j.cachePaths(raw)
	if err != nil {
		return 1, err
	}
	restoreKeys := inputList(with, "restore-keys")
	r.log("stdout", "runbox: actions/cache runs natively over the runner's cache store")
	restored, err := r.j.cfg.Transfers.RestoreCache(ctx, key, restoreKeys, paths)
	switch {
	case err != nil:
		r.warn("Failed to restore: %v", err)
	case restored == "" && inputBool(with, "fail-on-cache-miss"):
		return 1, fmt.Errorf("Failed to restore cache entry. Exiting as fail-on-cache-miss is set. Input key: %s", key)
	case restored == "":
		r.log("stdout", "Cache not found for input keys: "+strings.Join(append([]string{key}, restoreKeys...), ", "))
	default:
		r.setOutput("cache-hit", strconv.FormatBool(restored == key))
		r.log("stdout", "Cache restored from key: "+restored)
	}
	r.j.posts = append(r.j.posts, hook{phase: PhasePost, index: r.topIndex(), step: r.step, env: merged(r.f.env, r.env),
		cond: successCond, run: func(ctx context.Context, pr *stepRun, _ *action) (int, error) {
			if restored == key {
				pr.log("stdout", fmt.Sprintf("Cache hit occurred on the primary key %s, not saving cache.", key))
				return 0, nil
			}
			msg := saveMessage(pr.j.cfg.Transfers.SaveCache(ctx, key, paths), key)
			if msg.level != "" {
				pr.warn("%s", msg.text)
			} else {
				pr.log("stdout", msg.text)
			}
			return 0, nil
		}})
	return 0, nil
}

var successCond = func() *spec.String {
	e, _ := expr.Parse("success()")
	return &spec.String{Value: "success()", Expr: &expr.Template{Parts: []expr.Part{{Expr: e, Src: "success()"}}}}
}()

var bangRE = regexp.MustCompile(`^!\s+`)

// inputList splits a multi-line input as actions/cache does: lines,
// "! x" made "!x", trimmed, empty ones dropped.
func inputList(with map[string]string, k string) []string {
	v, _ := lookupFold(with, k)
	var out []string
	for _, l := range strings.Split(v, "\n") {
		if l = strings.TrimSpace(bangRE.ReplaceAllString(l, "!")); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// inputBool is a boolean input (YAML 1.2 core: true/True/TRUE).
func inputBool(with map[string]string, k string) bool {
	v, _ := lookupFold(with, k)
	return v == "true" || v == "True" || v == "TRUE"
}
