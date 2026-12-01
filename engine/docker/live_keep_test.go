package docker

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
)

// liveKeepPrefix names the live test's kept image and volumes.
const liveKeepPrefix = LivePrefix + "keep"

// A kept sandbox's root filesystem and named volume reach the next sandbox
// with the key; Reset drops both. User labels don't leak into the kept
// image.
func TestLiveKeep(t *testing.T) {
	b := liveBackendKeep(t, t.TempDir(), liveKeepPrefix)
	ctx := context.Background()
	k := sandbox.Keep{Key: "k", Volumes: []sandbox.KeepVolume{{Name: "data", Target: "/data"}}}
	t.Cleanup(func() { _ = b.Reset(context.Background(), "live", k) })
	spec := func(name string) sandbox.Spec {
		return sandbox.Spec{Owner: "live", Name: name, Keep: k, Labels: map[string]string{"run": name}}
	}
	sb, err := b.Create(ctx, spec("keep1"))
	if err != nil {
		t.Fatal(err)
	}
	liveRun(t, sb, "echo root > /kept && echo vol > /data/kept")
	if err := sb.Stop(ctx, time.Second); err != nil { // as the hub removes: stop, then remove
		t.Fatal(err)
	}
	if err := sb.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	sb, err = b.Create(ctx, spec("keep2"))
	if err != nil {
		t.Fatal(err)
	}
	if out := liveRun(t, sb, "cat /kept /data/kept"); out != "root\nvol\n" {
		t.Fatalf("kept state: %q", out)
	}
	infos, err := b.List(ctx, "live")
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range infos {
		if i.Name == "keep2" && i.Labels["run"] != "keep2" {
			t.Errorf("labels %v", i.Labels)
		}
	}
	if err := sb.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.Reset(ctx, "live", k); err != nil {
		t.Fatal(err)
	}
	sb, err = b.Create(ctx, spec("keep3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Remove(context.Background()) })
	if out := liveRun(t, sb, "cat /kept /data/kept 2>/dev/null; echo end"); strings.TrimSpace(out) != "end" {
		t.Fatalf("state after reset: %q", out)
	}
}
