package env

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var bg = context.Background()

func TestAllows(t *testing.T) {
	r := Rules{Branches: []string{"main", "release/*", "v*"}}
	for ref, want := range map[string]bool{
		"refs/heads/main": true, "refs/heads/release/1": true, "refs/heads/dev": false,
		"refs/tags/v1.0": true, "": false, "refs/pull/1/merge": false,
	} {
		if got := r.Allows(ref); got != want {
			t.Errorf("%q: %v", ref, got)
		}
	}
	if !(Rules{}).Allows("") {
		t.Fatal("no branches: any ref")
	}
}

func TestReviewer(t *testing.T) {
	r := Rules{Reviewers: []string{"ops"}}
	if !r.NeedsReview() || (Rules{}).NeedsReview() {
		t.Fatal("NeedsReview")
	}
	if !r.Reviewer("ops", false) || r.Reviewer("dev", false) || !r.Reviewer("dev", true) {
		t.Fatal("Reviewer")
	}
}

func TestFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "envs.json")
	f := File{Path: path}
	if _, err := f.Get(bg, "prod"); err == nil {
		t.Fatal("missing file")
	}
	_ = os.WriteFile(path, []byte(`{"prod": {"branches": ["main"], "reviewers": ["ops"]}}`), 0o600)
	r, err := f.Get(bg, "prod")
	if err != nil || r.Branches[0] != "main" || r.Reviewers[0] != "ops" {
		t.Fatal(r, err)
	}
	if r, _ := f.Get(bg, "other"); r.NeedsReview() || len(r.Branches) != 0 {
		t.Fatal("unknown environment has rules")
	}
	_ = os.WriteFile(path, []byte(`{"prod": {"wait": "1m"}}`), 0o600)
	if _, err := f.Get(bg, "prod"); err == nil || !strings.Contains(err.Error(), "environments file") {
		t.Fatal(err)
	}
}

func TestStatic(t *testing.T) {
	s := Static{"prod": {Reviewers: []string{"ops"}}}
	if r, _ := s.Get(bg, "prod"); !r.NeedsReview() {
		t.Fatal(r)
	}
}
