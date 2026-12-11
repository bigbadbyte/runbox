package agent

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/bigbadbyte/runbox/run/pack"
)

// The artifact actions' inputs (v4).
var (
	uploadInputs = []string{"name", "path", "if-no-files-found", "retention-days", "compression-level", "overwrite",
		"include-hidden-files"}
	downloadInputs = []string{"name", "artifact-ids", "path", "pattern", "merge-multiple", "github-token", "repository", "run-id"}
)

func init() {
	registerNative("actions/upload-artifact", native{inputs: uploadInputs, accepts: uploadAccepts, run: runUpload})
	registerNative("actions/download-artifact", native{inputs: downloadInputs, accepts: downloadAccepts, run: runDownload})
}

// uploadAccepts: the runner has an artifact store and the step doesn't
// ask to replace an artifact (the store keeps a name once).
func uploadAccepts(r *stepRun, with map[string]string) bool {
	return r.j.has(StoreArtifacts) && !inputBool(with, "overwrite")
}

// downloadAccepts: the runner has an artifact store and the step asks
// for this run's artifacts by name or pattern (no token, other run, ids
// or brace pattern).
func downloadAccepts(r *stepRun, with map[string]string) bool {
	if !r.j.has(StoreArtifacts) {
		return false
	}
	for _, k := range []string{"github-token", "artifact-ids"} {
		if v, _ := lookupFold(with, k); v != "" {
			return false
		}
	}
	if id, _ := lookupFold(with, "run-id"); id != "" && id != r.github("run_id") {
		return false
	}
	p, _ := lookupFold(with, "pattern")
	return !strings.ContainsAny(p, "{}")
}

// noFiles are the if-no-files-found choices: the annotation level of the
// message ("": a log line; "error" fails the step).
var noFiles = map[string]string{"warn": "warning", "error": "error", "ignore": ""}

// badArtifactChars are the characters actions/artifact refuses in a name.
const badArtifactChars = "\":<>|*?\r\n\\/"

// uploadOptions checks the inputs the native upload does not act on, as
// the action does (retention and compression are the store's).
func uploadOptions(with map[string]string) error {
	if v, _ := lookupFold(with, "retention-days"); v != "" {
		if _, err := strconv.Atoi(v); err != nil {
			return errors.New("Invalid retention-days")
		}
	}
	if v, _ := lookupFold(with, "compression-level"); v != "" {
		if n, err := strconv.Atoi(v); err != nil || n < 0 || n > 9 {
			return errors.New("Invalid compression-level. Valid values are 0-9")
		}
	}
	return nil
}

// runUpload finds the files as the action does and stores them.
func runUpload(ctx context.Context, r *stepRun, with map[string]string) (int, error) {
	name, _ := lookupFold(with, "name")
	if name == "" {
		name = "artifact"
	}
	if i := strings.IndexAny(name, badArtifactChars); i >= 0 {
		return 1, fmt.Errorf("The artifact name is not valid: %s. Contains the following character: %q", name, name[i:i+1])
	}
	mode, _ := lookupFold(with, "if-no-files-found")
	if mode == "" {
		mode = "warn"
	}
	level, ok := noFiles[mode]
	if !ok {
		return 1, fmt.Errorf("Unrecognized if-no-files-found input. Provided: %s. Available options: warn,error,ignore", mode)
	}
	if err := uploadOptions(with); err != nil {
		return 1, err
	}
	raw, _ := lookupFold(with, "path")
	root, files, err := r.searchArtifact(raw, inputBool(with, "include-hidden-files"))
	if err != nil {
		return 1, err
	}
	r.log("stdout", "runbox: actions/upload-artifact runs natively over the runner's artifact store")
	if len(files) == 0 {
		return noFilesFound(r, level, raw)
	}
	r.log("stdout", fmt.Sprintf("With the provided path, there will be %d file%s uploaded", len(files), plural(len(files))))
	if err := r.j.cfg.Transfers.PutArtifact(ctx, name, root, files); err != nil {
		return 1, fmt.Errorf("Failed to upload artifact %s: %w", name, err)
	}
	r.log("stdout", fmt.Sprintf("Artifact %s has been successfully uploaded!", name))
	return 0, nil
}

func noFilesFound(r *stepRun, level, raw string) (int, error) {
	msg := fmt.Sprintf("No files were found with the provided path: %s. No artifacts will be uploaded.", raw)
	switch level {
	case "error":
		return 1, errors.New(msg)
	case "":
		r.log("stdout", msg)
	default:
		r.warn("%s", msg)
	}
	return 0, nil
}

// searchArtifact resolves the path input's lines (~, relative to the
// workspace, ! exclusions) and finds the files (pack.Search).
func (r *stepRun) searchArtifact(raw string, hidden bool) (string, []string, error) {
	lines := inputList(map[string]string{"path": raw}, "path")
	if len(lines) == 0 {
		return "", nil, errors.New("Input required and not supplied: path")
	}
	pats := make([]string, 0, len(lines))
	for _, l := range lines {
		neg := strings.HasPrefix(l, "!")
		p, err := r.j.absPath(strings.TrimPrefix(l, "!"))
		if err != nil {
			return "", nil, fmt.Errorf("path %w", err)
		}
		if neg {
			p = "!" + p
		}
		pats = append(pats, p)
	}
	return pack.Search(pats, hidden)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// runDownload gets the named artifact, or every one matching pattern
// (each in its own directory unless merge-multiple).
func runDownload(ctx context.Context, r *stepRun, with map[string]string) (int, error) {
	dir, _ := lookupFold(with, "path")
	if dir == "" {
		dir = r.j.cfg.Workdir
	}
	dir, err := r.j.absPath(dir)
	if err != nil {
		return 1, fmt.Errorf("path %w", err)
	}
	r.log("stdout", "runbox: actions/download-artifact runs natively over the runner's artifact store")
	t := r.j.cfg.Transfers
	if name, _ := lookupFold(with, "name"); name != "" {
		r.log("stdout", "Downloading single artifact")
		if err := t.GetArtifact(ctx, name, dir); err != nil {
			if errors.Is(err, ErrArtifactNotFound) {
				return 1, fmt.Errorf("Artifact '%s' not found", name)
			}
			return 1, err
		}
		return downloaded(r, 1, dir)
	}
	names, err := r.matchingArtifacts(ctx, with)
	if err != nil {
		return 1, err
	}
	merge := inputBool(with, "merge-multiple")
	for _, n := range names {
		dest := dir
		if !merge {
			dest = path.Join(dir, n)
		}
		if err := t.GetArtifact(ctx, n, dest); err != nil {
			return 1, err
		}
	}
	return downloaded(r, len(names), dir)
}

// matchingArtifacts lists the run's artifacts, filtered by pattern.
func (r *stepRun) matchingArtifacts(ctx context.Context, with map[string]string) ([]string, error) {
	all, err := r.j.cfg.Transfers.ListArtifacts(ctx)
	if err != nil {
		return nil, err
	}
	pattern, _ := lookupFold(with, "pattern")
	if pattern == "" {
		r.log("stdout", "No input name, artifact-ids or pattern filtered specified, downloading all artifacts")
		if !inputBool(with, "merge-multiple") {
			r.log("stdout", "An extra directory with the artifact name will be created for each download")
		}
		return all, nil
	}
	r.log("stdout", fmt.Sprintf("Filtering artifacts by pattern '%s'", pattern))
	var out []string
	for _, n := range all {
		if ok, err := path.Match(pattern, n); err != nil {
			return nil, fmt.Errorf("pattern %q: %w", pattern, err)
		} else if ok {
			out = append(out, n)
		}
	}
	if len(out) > 0 {
		r.log("stdout", "Preparing to download the following artifacts:")
		for _, n := range out {
			r.log("stdout", "- "+n)
		}
	}
	return out, nil
}

func downloaded(r *stepRun, n int, dir string) (int, error) {
	r.log("stdout", fmt.Sprintf("Total of %d artifact(s) downloaded", n))
	r.setOutput("download-path", dir)
	r.log("stdout", "Download artifact has finished successfully")
	return 0, nil
}
