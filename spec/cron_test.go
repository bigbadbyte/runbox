package spec

import (
	"testing"
	"time"
)

func at(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestCronMatches(t *testing.T) {
	for _, c := range []struct {
		cron, at string
		want     bool
	}{
		{"* * * * *", "2026-12-11 10:07", true},
		{"*/15 * * * *", "2026-12-11 10:30", true},
		{"*/15 * * * *", "2026-12-11 10:31", false},
		{"5-10/2 * * * *", "2026-12-11 10:09", true},
		{"5-10/2 * * * *", "2026-12-11 10:08", false},
		{"0 9 * * mon-fri", "2026-12-11 09:00", true}, // a Friday
		{"0 9 * * mon-fri", "2026-12-12 09:00", false},
		{"0 0 1 jan *", "2027-01-01 00:00", true},
		{"0 0 1 jan *", "2027-02-01 00:00", false},
		{"0 0 13 * fri", "2026-12-11 00:00", true},  // dom and dow both set: either matches
		{"0 0 13 * fri", "2026-12-13 00:00", true},  // (POSIX)
		{"0 0 13 * fri", "2026-12-14 00:00", false}, // neither
		{"0 0 */2 * *", "2026-12-03 00:00", true},   // dow "*": dom alone decides
		{"0 0 */2 * *", "2026-12-04 00:00", false},
		{"0 0 * * 0", "2026-12-13 00:00", true}, // Sunday
	} {
		cr, err := ParseCron(c.cron)
		if err != nil {
			t.Fatal(c.cron, err)
		}
		if got := cr.Matches(at(c.at)); got != c.want {
			t.Errorf("%s at %s: %v", c.cron, c.at, got)
		}
	}
	if _, err := ParseCron("* * *"); err == nil {
		t.Fatal("bad cron parsed")
	}
	cr, _ := ParseCron("0 * * * *")
	if !cr.Matches(at("2026-12-11 10:00").Add(42 * time.Second).In(time.FixedZone("x", 3600))) {
		t.Fatal("seconds and zone: the minute in UTC decides")
	}
}
