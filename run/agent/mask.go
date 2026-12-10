// Package agent runs the steps of one job inside its sandbox (RFC 004
// design 3): `if:` with the step status functions, env layering, GitHub's
// file commands (GITHUB_OUTPUT, GITHUB_ENV, GITHUB_PATH,
// GITHUB_STEP_SUMMARY; RUNBOX_* aliases), workflow commands on stdout
// (::add-mask::, annotations), secret masking, timeout-minutes, retry and
// continue-on-error. It reports through a Sink (protocol agent/v1) and
// starts processes through a Starter, so the same code runs in the box
// (cmd/runbox-agent) and in tests.
package agent

import (
	"encoding/base64"
	"sort"
	"strings"
	"sync"
)

// Mask is what replaces a secret in logs.
const Mask = "***"

// minMask: shorter values are not masked (masking "a" would ruin logs).
const minMask = 3

// Masker hides secrets in text. Safe for concurrent use.
type Masker struct {
	mu     sync.RWMutex
	values map[string]bool
	sorted []string // longest first, so a secret containing another wins
}

// NewMasker returns a masker for these secrets.
func NewMasker(secrets ...string) *Masker {
	m := &Masker{values: map[string]bool{}}
	for _, s := range secrets {
		m.Add(s)
	}
	return m
}

// Add registers a secret: the value, each of its lines (a multi-line
// secret is often printed line by line) and its base64 forms.
func (m *Masker) Add(secret string) {
	forms := []string{secret}
	if strings.Contains(secret, "\n") {
		for _, l := range strings.Split(secret, "\n") {
			forms = append(forms, strings.TrimRight(l, "\r"))
		}
	}
	forms = append(forms, base64Forms(secret)...)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range forms {
		if len(strings.TrimSpace(f)) >= minMask && !m.values[f] {
			m.values[f] = true
			m.sorted = append(m.sorted, f)
		}
	}
	sort.SliceStable(m.sorted, func(i, j int) bool { return len(m.sorted[i]) > len(m.sorted[j]) })
}

// base64Forms are the base64 texts of the secret at byte offsets 0, 1 and
// 2 of a longer encoded blob, cut to the characters only the secret's bytes
// decide (standard and URL alphabets).
func base64Forms(secret string) []string {
	out := []string{base64.StdEncoding.EncodeToString([]byte(secret)), base64.URLEncoding.EncodeToString([]byte(secret))}
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		for shift := 0; shift < 3; shift++ {
			b := append(make([]byte, shift), secret...)
			s := enc.EncodeToString(b)
			start, end := (shift*8+5)/6, (len(b)*8)/6
			if end > start {
				out = append(out, s[start:end])
			}
		}
	}
	return out
}

// Apply returns s with every registered value replaced by Mask.
func (m *Masker) Apply(s string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, v := range m.sorted {
		if strings.Contains(s, v) {
			s = strings.ReplaceAll(s, v, Mask)
		}
	}
	return s
}
