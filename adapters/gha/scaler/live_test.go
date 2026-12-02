package scaler

import (
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
)

// Update changes the next decisions; invalid values keep the old ones.
func TestUpdateLive(t *testing.T) {
	f := newFixture(t, nil)
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 5})
	if n := f.sc.Target(); n != 3 {
		t.Fatalf("max 3: target %d", n)
	}
	if err := f.sc.Update(Live{MinRunners: 1, MaxRunners: 10, Fits: func() int { return 4 }}); err != nil {
		t.Fatal(err)
	}
	if n := f.sc.Target(); n != 6 {
		t.Fatalf("min 1 + 5 jobs: target %d", n)
	}
	if st := f.sc.Stats(); st.Min != 1 || st.Max != 10 {
		t.Fatalf("stats %+v", st)
	}
	if c := f.sc.Capacity(); c < 6 {
		t.Fatalf("fits now on: %d", c)
	}
	if err := f.sc.Update(Live{MinRunners: 4, MaxRunners: 2}); err == nil {
		t.Fatal("min > max accepted")
	}
	if err := f.sc.Update(Live{MaxRunners: 2, StartTimeout: time.Minute}); err != nil {
		t.Fatalf("fake hub reads files: %v", err)
	}
	f.sc.files = nil
	if err := f.sc.Update(Live{MaxRunners: 2, StartTimeout: time.Minute}); err == nil {
		t.Fatal("start timeout without a file reader accepted")
	}
	if n := f.sc.live().MaxRunners; n != 2 {
		t.Fatalf("kept: max %d", n)
	}
}
