package hubrun

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// healthOptions are the services.<key>.options honoured (Docker's
// --health-* flags); any other option is refused.
var healthOptions = map[string]func(h *Health, v string) error{
	"--health-cmd":          func(h *Health, v string) error { h.Cmd = v; return nil },
	"--health-interval":     func(h *Health, v string) error { return duration(&h.Interval, v) },
	"--health-timeout":      func(h *Health, v string) error { return duration(&h.Timeout, v) },
	"--health-start-period": func(h *Health, v string) error { return duration(&h.StartPeriod, v) },
	"--health-retries": func(h *Health, v string) error {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return fmt.Errorf("%q is not a positive number", v)
		}
		h.Retries = n
		return nil
	},
}

// Docker's health defaults.
const (
	defaultInterval = 30 * time.Second
	defaultTimeout  = 30 * time.Second
	defaultRetries  = 3
)

// parseHealth reads the --health-* options ("--flag value" or
// "--flag=value"), with Docker's defaults for what is unset.
func parseHealth(opts string) (Health, error) {
	h := Health{Interval: defaultInterval, Timeout: defaultTimeout, Retries: defaultRetries}
	words, err := splitWords(opts)
	if err != nil {
		return h, err
	}
	for i := 0; i < len(words); i++ {
		flag, val, inline := strings.Cut(words[i], "=")
		set, ok := healthOptions[flag]
		if !ok {
			return h, fmt.Errorf("%w: %q (only --health-* options)", ErrUnsupported, flag)
		}
		if !inline {
			if i++; i == len(words) {
				return h, fmt.Errorf("%s: no value", flag)
			}
			val = words[i]
		}
		if err := set(&h, val); err != nil {
			return h, fmt.Errorf("%s: %w", flag, err)
		}
	}
	return h, nil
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
