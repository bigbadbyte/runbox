// Package expr implements the GitHub Actions expression language
// (`${{ ... }}`): lexer, parser, static type check and evaluation. Functions
// and contexts come from registries (Funcs, Contexts), so a new function or
// context is a registration, not an edit (RFC 003).
package expr

import (
	"fmt"
	"strconv"
	"strings"
)

// tokKind is a lexical token kind.
type tokKind uint8

const (
	tEOF tokKind = iota
	tNull
	tBool
	tNumber
	tString
	tIdent
	tDot
	tStar
	tComma
	tLParen
	tRParen
	tLBracket
	tRBracket
	tNot
	tLt
	tLe
	tGt
	tGe
	tEq
	tNe
	tAnd
	tOr
)

type token struct {
	kind tokKind
	pos  int // byte offset in the source
	text string
	val  any // literal value (bool, float64, string)
}

// Error is a positioned error: Pos is the byte offset in the expression.
type Error struct {
	Pos int
	Msg string
}

func (e *Error) Error() string { return fmt.Sprintf("col %d: %s", e.Pos+1, e.Msg) }

func errAt(pos int, format string, a ...any) *Error {
	return &Error{Pos: pos, Msg: fmt.Sprintf(format, a...)}
}

// punct maps one- and two-character operators to kinds (longest first).
var punct = []struct {
	s string
	k tokKind
}{
	{"<=", tLe}, {">=", tGe}, {"==", tEq}, {"!=", tNe}, {"&&", tAnd}, {"||", tOr},
	{"<", tLt}, {">", tGt}, {"!", tNot}, {".", tDot}, {"*", tStar}, {",", tComma},
	{"(", tLParen}, {")", tRParen}, {"[", tLBracket}, {"]", tRBracket},
}

func lex(src string) ([]token, error) {
	var out []token
	for i := 0; i < len(src); {
		if c := src[i]; c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			i++
			continue
		}
		t, n, err := scan(src, i)
		if err != nil {
			return nil, err
		}
		out, i = append(out, t), n
	}
	return append(out, token{kind: tEOF, pos: len(src)}), nil
}

// scan reads the token at i and returns the offset after it.
func scan(src string, i int) (token, int, error) {
	c := src[i]
	switch {
	case c == '\'':
		return lexString(src, i)
	case isDigit(c) || (c == '-' || c == '.') && i+1 < len(src) && isDigit(src[i+1]):
		return lexNumber(src, i)
	case isIdentStart(c):
		t, n := lexIdent(src, i)
		return t, n, nil
	}
	t, ok := lexPunct(src, i)
	if !ok {
		return token{}, 0, errAt(i, "unexpected character %q", c)
	}
	return t, i + len(t.text), nil
}

func lexPunct(src string, i int) (token, bool) {
	for _, p := range punct {
		if strings.HasPrefix(src[i:], p.s) {
			return token{kind: p.k, pos: i, text: p.s}, true
		}
	}
	return token{}, false
}

func lexString(src string, i int) (token, int, error) {
	var b strings.Builder
	for j := i + 1; j < len(src); j++ {
		if src[j] != '\'' {
			b.WriteByte(src[j])
			continue
		}
		if j+1 < len(src) && src[j+1] == '\'' {
			b.WriteByte('\'')
			j++
			continue
		}
		return token{kind: tString, pos: i, text: src[i : j+1], val: b.String()}, j + 1, nil
	}
	return token{}, 0, errAt(i, "unterminated string")
}

func lexNumber(src string, i int) (token, int, error) {
	j := i + 1
	for j < len(src) && (isIdentPart(src[j]) || src[j] == '.' ||
		(src[j] == '-' || src[j] == '+') && (src[j-1] == 'e' || src[j-1] == 'E')) {
		j++
	}
	text := src[i:j]
	v, ok := parseNumber(text)
	if !ok {
		return token{}, 0, errAt(i, "invalid number %q", text)
	}
	return token{kind: tNumber, pos: i, text: text, val: v}, j, nil
}

// parseNumber reads a GitHub number literal: decimal, exponent or 0x hex.
func parseNumber(s string) (float64, bool) {
	neg := strings.HasPrefix(s, "-")
	body := strings.TrimPrefix(s, "-")
	if h, ok := strings.CutPrefix(strings.ToLower(body), "0x"); ok {
		n, err := strconv.ParseUint(h, 16, 64)
		if err != nil {
			return 0, false
		}
		if neg {
			return -float64(n), true
		}
		return float64(n), true
	}
	if strings.Trim(body, "0123456789.eE+-") != "" { // no inf, nan, _ or other strconv extras
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}

func lexIdent(src string, i int) (token, int) {
	j := i + 1
	for j < len(src) && isIdentPart(src[j]) {
		j++
	}
	text := src[i:j]
	switch text {
	case "null":
		return token{kind: tNull, pos: i, text: text}, j
	case "true", "false":
		return token{kind: tBool, pos: i, text: text, val: text == "true"}, j
	}
	return token{kind: tIdent, pos: i, text: text}, j
}

func isDigit(c byte) bool      { return c >= '0' && c <= '9' }
func isIdentStart(c byte) bool { return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isIdentPart(c byte) bool  { return isIdentStart(c) || isDigit(c) || c == '-' }
