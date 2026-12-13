package hubrun

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bigbadbyte/runbox/hub"
)

// options are the parsed container or service options.
type options struct {
	Health Health
	Res    hub.Resources
}

// optionSet sets one option from its value.
type optionSet func(o *options, v string) error

// healthOptions are Docker's --health-* flags (services only).
var healthOptions = map[string]optionSet{
	"--health-cmd":          func(o *options, v string) error { o.Health.Cmd = v; return nil },
	"--health-interval":     func(o *options, v string) error { return duration(&o.Health.Interval, v) },
	"--health-timeout":      func(o *options, v string) error { return duration(&o.Health.Timeout, v) },
	"--health-start-period": func(o *options, v string) error { return duration(&o.Health.StartPeriod, v) },
	"--health-retries":      func(o *options, v string) error { return positive(&o.Health.Retries, v) },
}

// resourceOptions are Docker's resource flags, mapped to hub resources
// (bounded by the profile like runbox resources:).
var resourceOptions = map[string]optionSet{
	"--cpus": func(o *options, v string) error {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f <= 0 {
			return fmt.Errorf("%q is not a positive number", v)
		}
		o.Res.CPUs = f
		return nil
	},
	"--memory":     memory,
	"-m":           memory,
	"--pids-limit": func(o *options, v string) error { return positive64(&o.Res.Pids, v) },
}

func positive(n *int, v string) error {
	x, err := strconv.Atoi(v)
	if err != nil || x < 1 {
		return fmt.Errorf("%q is not a positive number", v)
	}
	*n = x
	return nil
}

func positive64(n *int64, v string) error {
	var x int
	if err := positive(&x, v); err != nil {
		return err
	}
	*n = int64(x)
	return nil
}

// memoryUnits are Docker's binary size suffixes.
var memoryUnits = map[byte]float64{'k': 1 << 10, 'm': 1 << 20, 'g': 1 << 30, 't': 1 << 40}

// memory takes Docker's --memory value ("512m", "1.5g", "1GiB", bytes
// without a suffix); it rounds up to whole MiB.
func memory(o *options, v string) error {
	s := strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(v), "b"), "i")
	mul := 1.0
	if n := len(s); n > 0 {
		if m, ok := memoryUnits[s[n-1]]; ok {
			mul, s = m, s[:n-1]
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 {
		return fmt.Errorf("%q is not a memory size (e.g. 512m, 2g)", v)
	}
	o.Res.MemoryMB = int64(math.Ceil(f * mul / (1 << 20)))
	return nil
}

// Docker's health defaults.
const (
	defaultInterval = 30 * time.Second
	defaultTimeout  = 30 * time.Second
	defaultRetries  = 3
)

// parseOptions reads opts ("--flag value" or "--flag=value") with the
// flags of tables, with Docker's health defaults for what is unset. Any
// other flag is refused, naming the ones supported.
func parseOptions(opts string, tables ...map[string]optionSet) (options, error) {
	o := options{Health: Health{Interval: defaultInterval, Timeout: defaultTimeout, Retries: defaultRetries}}
	words, err := splitWords(opts)
	if err != nil {
		return o, err
	}
	known := map[string]optionSet{}
	for _, t := range tables {
		maps.Copy(known, t)
	}
	for i := 0; i < len(words); i++ {
		flag, val, inline := strings.Cut(words[i], "=")
		set, ok := known[flag]
		if !ok {
			return o, fmt.Errorf("%w: %q (supported: %s)", ErrUnsupported, flag, strings.Join(slices.Sorted(maps.Keys(known)), ", "))
		}
		if !inline {
			if i++; i == len(words) {
				return o, fmt.Errorf("%s: no value", flag)
			}
			val = words[i]
		}
		if err := set(&o, val); err != nil {
			return o, fmt.Errorf("%s: %w", flag, err)
		}
	}
	return o, nil
}

func duration(d *time.Duration, v string) error {
	x, err := time.ParseDuration(v)
	if err != nil || x <= 0 {
		return fmt.Errorf("%q is not a positive duration", v)
	}
	*d = x
	return nil
}

var errQuote = errors.New("unterminated quote")

// splitWords splits s at blanks outside single or double quotes, as a
// shell does for plain words (no escapes or expansions).
func splitWords(s string) ([]string, error) {
	var w splitter
	for _, r := range s {
		w.add(r)
	}
	if w.quote != 0 {
		return nil, errQuote
	}
	w.end()
	return w.words, nil
}

type splitter struct {
	words []string
	cur   strings.Builder
	quote rune // the open quote, 0 outside quotes
	word  bool // a word is open (it may be empty: '')
}

func (w *splitter) add(r rune) {
	switch {
	case w.quote != 0 && r == w.quote:
		w.quote = 0
	case w.quote != 0:
		w.cur.WriteRune(r)
	case r == '"' || r == '\'':
		w.quote, w.word = r, true
	case r == ' ' || r == '\t' || r == '\n':
		w.end()
	default:
		w.cur.WriteRune(r)
		w.word = true
	}
}

func (w *splitter) end() {
	if w.word {
		w.words, w.word = append(w.words, w.cur.String()), false
		w.cur.Reset()
	}
}
