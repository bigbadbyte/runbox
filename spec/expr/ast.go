package expr

// Node is an expression AST node. Pos is the byte offset in the source.
type Node interface{ Pos() int }

// Literal: null, a bool, a number (float64) or a string.
type Literal struct {
	At  int
	Val any
}

// Ident names a context (github, env, matrix, ...). Function names are in Call.
type Ident struct {
	At   int
	Name string
}

// Index is X.name or X[key]; for X.name, Key is a string Literal.
type Index struct {
	At  int
	X   Node
	Key Node
}

// Star is the object filter X.* / X[*]: the list of X's values.
type Star struct {
	At int
	X  Node
}

// Call is name(args...).
type Call struct {
	At   int
	Name string
	Args []Node
}

// Op is a unary or binary operator.
type Op uint8

// Operators, in the order of tokKind for the binary ones.
const (
	OpNot Op = iota
	OpLt
	OpLe
	OpGt
	OpGe
	OpEq
	OpNe
	OpAnd
	OpOr
)

var opNames = [...]string{"!", "<", "<=", ">", ">=", "==", "!=", "&&", "||"}

func (o Op) String() string { return opNames[o] }

// Unary is !X.
type Unary struct {
	At int
	Op Op
	X  Node
}

// Binary is L op R.
type Binary struct {
	At   int
	Op   Op
	L, R Node
}

func (n *Literal) Pos() int { return n.At }
func (n *Ident) Pos() int   { return n.At }
func (n *Index) Pos() int   { return n.At }
func (n *Star) Pos() int    { return n.At }
func (n *Call) Pos() int    { return n.At }
func (n *Unary) Pos() int   { return n.At }
func (n *Binary) Pos() int  { return n.At }
