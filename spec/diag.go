// Package spec reads runbox workflows: GitHub Actions workflow syntax plus
// typed runbox extensions (RFC 003). Parse keeps a position on everything
// and reports every problem as a Diagnostic; expressions are parsed and
// type-checked (spec/expr). Step kinds and triggers come from registries.
package spec

import (
	"fmt"
	"sort"
	"strings"
)

// Severity of a diagnostic.
type Severity uint8

// Severities.
const (
	Warning Severity = iota
	Error
)

func (s Severity) String() string {
	if s == Error {
		return "error"
	}
	return "warning"
}

// Pos is a 1-based line and column (0: unknown).
type Pos struct{ Line, Col int }

// Diagnostic is one problem found in a document.
type Diagnostic struct {
	File     string
	Pos      Pos
	Severity Severity
	Msg      string
}

func (d Diagnostic) String() string {
	return fmt.Sprintf("%s:%d:%d: %s: %s", d.File, d.Pos.Line, d.Pos.Col, d.Severity, d.Msg)
}

// Diagnostics is a list of diagnostics.
type Diagnostics []Diagnostic

// HasErrors reports whether any diagnostic is an error.
func (ds Diagnostics) HasErrors() bool {
	for _, d := range ds {
		if d.Severity == Error {
			return true
		}
	}
	return false
}

// Errors returns only the errors.
func (ds Diagnostics) Errors() Diagnostics {
	var out Diagnostics
	for _, d := range ds {
		if d.Severity == Error {
			out = append(out, d)
		}
	}
	return out
}

func (ds Diagnostics) String() string {
	lines := make([]string, len(ds))
	for i, d := range ds {
		lines[i] = d.String()
	}
	return strings.Join(lines, "\n")
}

// sorted orders by position, then severity (errors first), then message.
func (ds Diagnostics) sorted() Diagnostics {
	sort.SliceStable(ds, func(i, j int) bool {
		a, b := ds[i], ds[j]
		if a.Pos.Line != b.Pos.Line {
			return a.Pos.Line < b.Pos.Line
		}
		if a.Pos.Col != b.Pos.Col {
			return a.Pos.Col < b.Pos.Col
		}
		if a.Severity != b.Severity {
			return a.Severity > b.Severity
		}
		return a.Msg < b.Msg
	})
	return ds
}

// Reporter collects diagnostics. Step kinds and triggers report through it.
type Reporter interface {
	Errorf(p Pos, format string, a ...any)
	Warnf(p Pos, format string, a ...any)
}

type collector struct {
	file   string
	strict bool // warnings about ignored GitHub keys become errors
	diags  Diagnostics
}

func (c *collector) Errorf(p Pos, format string, a ...any) {
	c.diags = append(c.diags, Diagnostic{File: c.file, Pos: p, Severity: Error, Msg: fmt.Sprintf(format, a...)})
}

func (c *collector) Warnf(p Pos, format string, a ...any) {
	c.diags = append(c.diags, Diagnostic{File: c.file, Pos: p, Severity: Warning, Msg: fmt.Sprintf(format, a...)})
}

// ignoredf reports a GitHub key runbox accepts but does not act on: a
// warning, or an error in strict mode.
func (c *collector) ignoredf(p Pos, format string, a ...any) {
	if c.strict {
		c.Errorf(p, format+" (strict mode: remove it)", a...)
		return
	}
	c.Warnf(p, format, a...)
}
