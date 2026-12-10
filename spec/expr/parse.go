package expr

// Parse parses one expression (the text inside ${{ }}).
func Parse(src string) (Node, error) {
	ts, err := lex(src)
	if err != nil {
		return nil, err
	}
	p := &parser{ts: ts}
	n, err := p.or()
	if err != nil {
		return nil, err
	}
	if t := p.peek(); t.kind != tEOF {
		return nil, errAt(t.pos, "unexpected %q", t.text)
	}
	return n, nil
}

// maxDepth bounds nesting so hostile input can't exhaust the stack.
const maxDepth = 100

type parser struct {
	ts    []token
	i     int
	depth int
}

func (p *parser) peek() token { return p.ts[p.i] }

func (p *parser) next() token {
	t := p.ts[p.i]
	if t.kind != tEOF {
		p.i++
	}
	return t
}

func (p *parser) expect(k tokKind, what string) (token, error) {
	t := p.next()
	if t.kind != k {
		return t, errAt(t.pos, "expected %s, got %s", what, describe(t))
	}
	return t, nil
}

func describe(t token) string {
	if t.kind == tEOF {
		return "end of expression"
	}
	return "\"" + t.text + "\""
}

// binLevels: binary operator levels, loosest first.
var binLevels = [][]tokKind{{tOr}, {tAnd}, {tEq, tNe}, {tLt, tLe, tGt, tGe}}

var binOp = map[tokKind]Op{tOr: OpOr, tAnd: OpAnd, tEq: OpEq, tNe: OpNe, tLt: OpLt, tLe: OpLe, tGt: OpGt, tGe: OpGe}

func (p *parser) or() (Node, error) { return p.binary(0) }

func (p *parser) binary(level int) (Node, error) {
	if level == len(binLevels) {
		return p.unary()
	}
	l, err := p.binary(level + 1)
	if err != nil {
		return nil, err
	}
	for p.at(binLevels[level]) {
		t := p.next()
		r, err := p.binary(level + 1)
		if err != nil {
			return nil, err
		}
		l = &Binary{At: t.pos, Op: binOp[t.kind], L: l, R: r}
	}
	return l, nil
}

func (p *parser) at(ks []tokKind) bool {
	for _, k := range ks {
		if p.peek().kind == k {
			return true
		}
	}
	return false
}

func (p *parser) unary() (Node, error) {
	if p.peek().kind != tNot {
		return p.postfix()
	}
	t := p.next()
	if err := p.enter(t); err != nil {
		return nil, err
	}
	defer p.leave()
	x, err := p.unary()
	if err != nil {
		return nil, err
	}
	return &Unary{At: t.pos, Op: OpNot, X: x}, nil
}

func (p *parser) enter(t token) error {
	p.depth++
	if p.depth > maxDepth {
		return errAt(t.pos, "expression nested too deeply")
	}
	return nil
}

func (p *parser) leave() { p.depth-- }

func (p *parser) postfix() (Node, error) {
	x, err := p.primary()
	if err != nil {
		return nil, err
	}
	for {
		switch p.peek().kind {
		case tDot:
			x, err = p.dot(x)
		case tLBracket:
			x, err = p.bracket(x)
		default:
			return x, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func (p *parser) dot(x Node) (Node, error) {
	t := p.next()
	n := p.next()
	switch n.kind {
	case tStar:
		return &Star{At: t.pos, X: x}, nil
	case tIdent, tNull, tBool:
		return &Index{At: n.pos, X: x, Key: &Literal{At: n.pos, Val: n.text}}, nil
	}
	return nil, errAt(n.pos, "expected a property name after \".\", got %s", describe(n))
}

func (p *parser) bracket(x Node) (Node, error) {
	t := p.next()
	if p.peek().kind == tStar {
		p.next()
		if _, err := p.expect(tRBracket, "\"]\""); err != nil {
			return nil, err
		}
		return &Star{At: t.pos, X: x}, nil
	}
	k, err := p.nested(t)
	if err != nil {
		return nil, err
	}
	if _, err := p.expect(tRBracket, "\"]\""); err != nil {
		return nil, err
	}
	return &Index{At: t.pos, X: x, Key: k}, nil
}

// nested parses a full sub-expression, bounding the depth.
func (p *parser) nested(t token) (Node, error) {
	if err := p.enter(t); err != nil {
		return nil, err
	}
	defer p.leave()
	return p.or()
}

func (p *parser) primary() (Node, error) {
	t := p.next()
	switch t.kind {
	case tNull, tBool, tNumber, tString:
		return &Literal{At: t.pos, Val: t.val}, nil
	case tLParen:
		x, err := p.nested(t)
		if err != nil {
			return nil, err
		}
		_, err = p.expect(tRParen, "\")\"")
		return x, err
	case tIdent:
		if p.peek().kind == tLParen {
			return p.call(t)
		}
		return &Ident{At: t.pos, Name: t.text}, nil
	}
	return nil, errAt(t.pos, "unexpected %s", describe(t))
}

func (p *parser) call(name token) (Node, error) {
	open := p.next()
	c := &Call{At: name.pos, Name: name.text}
	if p.peek().kind == tRParen {
		p.next()
		return c, nil
	}
	for {
		a, err := p.nested(open)
		if err != nil {
			return nil, err
		}
		c.Args = append(c.Args, a)
		t := p.next()
		if t.kind == tRParen {
			return c, nil
		}
		if t.kind != tComma {
			return nil, errAt(t.pos, "expected \",\" or \")\", got %s", describe(t))
		}
	}
}
