package spec

import (
	"strconv"
	"strings"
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

// checkCron validates a 5-field cron line; it returns "" or the problem.
func checkCron(s string) string {
	f := strings.Fields(s)
	if len(f) != 5 {
		return "want 5 fields (minute hour day-of-month month day-of-week), got " + strconv.Itoa(len(f))
	}
	for i, field := range f {
		for _, part := range strings.Split(field, ",") {
			if !cronPart(part, i) {
				return "bad " + cronFields[i].name + " " + strconv.Quote(part)
			}
		}
	}
	return ""
}

// cronPart checks one comma-separated part: *, N, N-M, each with /step.
func cronPart(p string, field int) bool {
	rng, step, hasStep := strings.Cut(p, "/")
	if hasStep {
		if n, err := strconv.Atoi(step); err != nil || n < 1 {
			return false
		}
	}
	if rng == "*" {
		return true
	}
	lo, hi, isRange := strings.Cut(rng, "-")
	a, ok := cronValue(lo, field)
	if !isRange {
		return ok
	}
	b, ok2 := cronValue(hi, field)
	return ok && ok2 && a <= b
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
