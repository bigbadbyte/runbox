package agent

import (
	"context"
	"os"
	"strings"
	"testing"
)

func artifactStore(names ...string) *fakeCaches {
	c := newCaches()
	c.arts = &fakeArtifacts{files: map[string][]string{}}
	for _, n := range names {
		c.arts.names = append(c.arts.names, n)
		c.arts.files[n] = nil
	}
	return c
}

func artifactJob(uses, with string) string {
	return `on: push
jobs:
  a:
    runs-on: x
    outputs: {p: "${{ steps.s.outputs.download-path }}"}
    steps:
      - id: s
        uses: ` + uses + `
        with: ` + with + `
`
}

func artifactRun(t *testing.T, ws, src string, c *fakeCaches) (Result, *recorder) {
	t.Helper()
	cfg := Config{Workdir: ws, BaseEnv: map[string]string{"HOME": "/home/u"}}
	if c != nil {
		cfg.Transfers = c
	}
	return runWorkflow(t, context.Background(), src, newHost(), cfg)
}

func uploadTree(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	for _, f := range []string{"out/a.txt", "out/sub/b.txt", "out/.hidden", "out/c.log"} {
		if err := os.MkdirAll(ws+"/"+f[:strings.LastIndex(f, "/")], 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ws+"/"+f, []byte(f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}

func TestNativeUpload(t *testing.T) {
	ws := uploadTree(t)
	for name, tc := range map[string]struct{ with, art, files, log string }{
		"default name": {`{path: out}`, "artifact", "a.txt,c.log,sub/b.txt", "there will be 3 files uploaded"},
		"exclude":      {`{name: x, path: "out\n!out/*.log"}`, "x", "a.txt,sub/b.txt", "there will be 2 files uploaded"},
		"hidden":       {`{name: h, path: out, include-hidden-files: true}`, "h", ".hidden,a.txt,c.log,sub/b.txt", ""},
		"one file":     {`{name: o, path: out/a.txt, retention-days: 3, compression-level: 0}`, "o", "a.txt", "there will be 1 file uploaded"},
	} {
		c := artifactStore()
		res, rec := artifactRun(t, ws, artifactJob("actions/upload-artifact@v4", tc.with), c)
		got := strings.Join(c.arts.files[tc.art][min(1, len(c.arts.files[tc.art])):], ",")
		if res.Conclusion != Success || got != tc.files || !strings.Contains(rec.logs(1), tc.log) {
			t.Errorf("%s: %+v %q\n%s%s", name, res, got, rec.logs(1), annots(rec))
		}
	}
}

func TestNativeUploadNoFiles(t *testing.T) {
	ws := t.TempDir()
	for mode, want := range map[string]Result{"warn": {Conclusion: Success}, "ignore": {Conclusion: Success},
		"error": {Conclusion: Failure, ExitCode: 1}} {
		res, rec := artifactRun(t, ws, artifactJob("actions/upload-artifact@v4", `{path: none, if-no-files-found: `+mode+`}`), artifactStore())
		all := annots(rec) + rec.logs(1)
		if res.Conclusion != want.Conclusion || !strings.Contains(all, "No files were found with the provided path: none.") {
			t.Errorf("%s: %+v %s", mode, res, all)
		}
	}
}

func TestNativeUploadErrors(t *testing.T) {
	ws := uploadTree(t)
	for name, with := range map[string]string{
		"bad mode":    `{path: out, if-no-files-found: maybe}`,
		"bad name":    `{name: "a/b", path: out}`,
		"retention":   `{path: out, retention-days: x}`,
		"compression": `{path: out, compression-level: 10}`,
		"no path":     `{name: x}`,
		"exists":      `{name: taken, path: out}`,
	} {
		res, rec := artifactRun(t, ws, artifactJob("actions/upload-artifact@v4", with), artifactStore("taken"))
		if res.Conclusion != Failure || annots(rec) == "" {
			t.Errorf("%s: %+v", name, res)
		}
	}
	j := newJobRun(Config{Workdir: "/w"}, Request{})
	r := &stepRun{j: j}
	if _, _, err := r.searchArtifact("~/x", false); err == nil {
		t.Fatal("no HOME")
	}
}

func TestNativeDownload(t *testing.T) {
	for name, tc := range map[string]struct{ with, gets, out string }{
		"name":    {`{name: a, path: "~/dl"}`, "a>/home/u/dl", "/home/u/dl"},
		"all":     {`{}`, "a>/w/a,b-1>/w/b-1,b-2>/w/b-2", "/w"},
		"pattern": {`{pattern: "b-*", path: d}`, "b-1>/w/d/b-1,b-2>/w/d/b-2", "/w/d"},
		"merge":   {`{pattern: "b-*", merge-multiple: true, run-id: "${{ github.run_id }}"}`, "b-1>/w,b-2>/w", "/w"},
		"none":    {`{pattern: "z*"}`, "", "/w"},
	} {
		c := artifactStore("a", "b-1", "b-2")
		res, rec := artifactRun(t, "/w", artifactJob("actions/download-artifact@v4", tc.with), c)
		if got := strings.Join(c.arts.gets, ","); res.Conclusion != Success || got != tc.gets || res.Outputs["p"] != tc.out {
			t.Errorf("%s: %+v %q\n%s%s", name, res, got, rec.logs(1), annots(rec))
		}
	}
}

func TestNativeDownloadErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		with string
		err  error
		want string
	}{
		"missing":     {`{name: nope}`, nil, "Artifact 'nope' not found"},
		"store":       {`{name: a}`, errBoom, "boom"},
		"list":        {`{}`, errBoom, "boom"},
		"bad pattern": {`{pattern: "["}`, nil, "pattern"},
		"no home":     {`{path: "~/x"}`, nil, "HOME"},
	} {
		c := artifactStore("a")
		c.arts.err = tc.err
		cfg := Config{Workdir: "/w", Transfers: c}
		res, rec := runWorkflow(t, context.Background(), artifactJob("actions/download-artifact@v4", tc.with), newHost(), cfg)
		if res.Conclusion != Failure || !strings.Contains(annots(rec), tc.want) {
			t.Errorf("%s: %+v %s", name, res, annots(rec))
		}
	}
	c := artifactStore("a")
	c.arts.files = map[string][]string{}
	res, rec := artifactRun(t, "/w", artifactJob("actions/download-artifact@v4", `{}`), c)
	if res.Conclusion != Failure || annots(rec) == "" {
		t.Fatal("get after list", res)
	}
}

// TestArtifactRealAction: without a store, or asking for what the store
// can't do, the real action runs (here: no action source, so it fails).
func TestArtifactRealAction(t *testing.T) {
	noArts := newCaches()
	for name, tc := range map[string]struct {
		uses, with string
		c          *fakeCaches
	}{
		"no transfers": {"actions/upload-artifact@v4", `{path: x}`, nil},
		"no store":     {"actions/upload-artifact@v4", `{path: x}`, noArts},
		"overwrite":    {"actions/upload-artifact@v4", `{path: x, overwrite: true}`, artifactStore()},
		"dl no store":  {"actions/download-artifact@v4", `{}`, noArts},
		"token":        {"actions/download-artifact@v4", `{github-token: t}`, artifactStore()},
		"ids":          {"actions/download-artifact@v4", `{artifact-ids: "1"}`, artifactStore()},
		"other run":    {"actions/download-artifact@v4", `{run-id: "7"}`, artifactStore()},
		"brace":        {"actions/download-artifact@v4", `{pattern: "{a,b}"}`, artifactStore()},
	} {
		res, rec := artifactRun(t, "/w", artifactJob(tc.uses, tc.with), tc.c)
		if res.Conclusion != Failure || strings.Contains(rec.logs(1), "natively") {
			t.Errorf("%s: %+v %s", name, res, rec.logs(1))
		}
	}
}

func TestCachesNeedCacheStore(t *testing.T) {
	c := artifactStore()
	c.noCaches = true
	res, rec := cacheRun(t, cachesJob, c, nil)
	if res.Conclusion != Failure || !strings.Contains(annots(rec), "no cache store") {
		t.Fatal(res, annots(rec))
	}
}
