package spec

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// cronFields: name, min, max of the five POSIX cron fields GitHub accepts.
var cronFields = [5]struct {
	name     string
	min, max int
	names    []string
}{
	{"minute", 0, 59, nil},
	{"hour", 0, 23, nil},
	{"day of month", 1, 31, nil},
	{"month", 1, 12, []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}},
	{"day of week", 0, 6, []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}},
}

// Cron is a parsed cron line: the allowed values of each field, as bits.
type Cron struct {
	fields [5]uint64
	// anyDOM, anyDOW: that day field starts with "*" (then only the other one
	// restricts days; with both restricted either may match, as in POSIX).
	anyDOM, anyDOW bool
}

// ParseCron parses a 5-field cron line (UTC, as GitHub's schedule).
func ParseCron(s string) (Cron, error) {
	var c Cron
	f := strings.Fields(s)
	if len(f) != 5 {
		return c, fmt.Errorf("want 5 fields (minute hour day-of-month month day-of-week), got %d", len(f))
	}
	for i, field := range f {
		for _, part := range strings.Split(field, ",") {
			bits, ok := cronPart(part, i)
			if !ok {
				return c, fmt.Errorf("bad %s %q", cronFields[i].name, part)
			}
			c.fields[i] |= bits
		}
	}
	c.anyDOM, c.anyDOW = strings.HasPrefix(f[2], "*"), strings.HasPrefix(f[4], "*")
	return c, nil
}

// Matches reports whether the cron fires in t's minute (t in UTC).
func (c Cron) Matches(t time.Time) bool {
	t = t.UTC()
	has := func(i, v int) bool { return c.fields[i]&(1<<uint(v)) != 0 }
	if !has(0, t.Minute()) || !has(1, t.Hour()) || !has(3, int(t.Month())) {
		return false
	}
	dom, dow := has(2, t.Day()), has(4, int(t.Weekday()))
	if c.anyDOM || c.anyDOW {
		return dom && dow
	}
	return dom || dow
}

// checkCron validates a 5-field cron line; it returns "" or the problem.
func checkCron(s string) string {
	if _, err := ParseCron(s); err != nil {
		return err.Error()
	}
	return ""
}

// cronPart parses one comma-separated part: *, N, N-M, each with /step
// (N/step: N to the field's max).
func cronPart(p string, field int) (uint64, bool) {
	rng, stepS, hasStep := strings.Cut(p, "/")
	step := 1
	if hasStep {
		n, err := strconv.Atoi(stepS)
		if err != nil || n < 1 {
			return 0, false
		}
		step = n
	}
	lo, hi, ok := cronRange(rng, field, hasStep)
	if !ok {
		return 0, false
	}
	var bits uint64
	for v := lo; v <= hi; v += step {
		bits |= 1 << uint(v)
	}
	return bits, true
}

// cronRange is a part's range before its step.
func cronRange(rng string, field int, hasStep bool) (int, int, bool) {
	f := cronFields[field]
	if rng == "*" {
		return f.min, f.max, true
	}
	loS, hiS, isRange := strings.Cut(rng, "-")
	lo, ok := cronValue(loS, field)
	if !isRange {
		if hasStep {
			return lo, f.max, ok
		}
		return lo, lo, ok
	}
	hi, ok2 := cronValue(hiS, field)
	return lo, hi, ok && ok2 && lo <= hi
}

func cronValue(s string, field int) (int, bool) {
	f := cronFields[field]
	for i, n := range f.names {
		if strings.EqualFold(s, n) {
			return f.min + i, true
		}
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= f.min && n <= f.max
}
