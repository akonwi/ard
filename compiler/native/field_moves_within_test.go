package native

import (
	"fmt"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/ownership"
)

// withinPrelude adds to fieldMovePrelude what the statements below use: a
// function that takes a list and frees it, one that returns a borrow of
// what it is given, and consumers of a string and a number in each order.
const withinPrelude = `fn take(own xs: [Str]) Int {
  xs.size()
}

fn first(p: &[Str]) &Str {
  &p[0]
}

fn view(p: &[Str]) &[Str] {
  p
}

fn two_s(a: Str, n: Int) Str {
  "{a}/{n}"
}

fn two_i(a: Int, n: Int) Str {
  "{a}/{n}"
}

fn rev_s(n: Int, a: Str) Str {
  "{a}/{n}"
}

fn rev_i(n: Int, a: Int) Str {
  "{a}/{n}"
}

`

// withinReader is how an operand of a statement reads `s.o`, the part the
// statement moves with take(s.o): the expression, whether it is a string
// or a number, what the function binds before the statement, and whether
// it still reads `s.o`'s storage when the statement uses it.
type withinReader struct {
	name string
	expr string
	str  bool
	pre  string
	// match wraps the statement in a match that names an element of
	// `s.o`, which expr reads.
	match bool
	// box holds the struct through a pointer the function made, as
	// `let s = &mut mk(..)`.
	box bool
	// part marks a reader that reads `s.o` itself, or through a binding
	// that borrows it: read after the move, it is refused. A pattern name
	// for an element copies it where it is bound instead.
	part bool
}

var withinReaders = []withinReader{
	{name: "in place", expr: "s.o[0]", str: true, part: true},
	{name: "by a number", expr: "s.o.size()", part: true},
	{name: "through a borrow", expr: "r.*", str: true, pre: "let r = first(&s.o)\n", part: true},
	{name: "by a number through a borrow", expr: "r.size()", pre: "let r = first(&s.o)\n", part: true},
	{name: "through a view", expr: "v[0]", str: true, pre: "let v = s.o.slice().expect(\"s\")\n", part: true},
	{name: "by a pattern name", expr: "e", str: true, match: true},
	{name: "through a borrow a call returns", expr: "first(&s.o).*", str: true, part: true},
	{name: "through a view a call returns", expr: "view(&s.o)[0]", str: true, part: true},
	{name: "an element a view a call returns unwraps", expr: "view(&s.o).at(0).or(\"d\")", str: true, part: true},
	{name: "through a copy of the pointer", expr: "c.o[0]", str: true, box: true, pre: "let c = s\n", part: true},
	{name: "another field in place", expr: "s.s", str: true},
	{name: "another field through a borrow", expr: "r.*", str: true, pre: "let r = &s.s\n"},
}

// withinConsumer puts the reader A and the move B in one statement, A
// evaluated first or, when after is set, B.
type withinConsumer struct {
	name string
	// str and num are the statement for a string and a number reader.
	str, num string
	// final makes the statement the function's result rather than a
	// binding its last line returns.
	final bool
}

var withinConsumers = []withinConsumer{
	{name: "call", str: "two_s(A, B)", num: "two_i(A, B)"},
	{name: "operator", str: "A + \"{B}\"", num: "\"{A + B}\""},
	{name: "interpolation", str: "\"{A}/{B}\"", num: "\"{A}/{B}\""},
	{name: "named arguments", str: "rev_s(a: A, n: B)", num: "rev_i(a: A, n: B)"},
	{name: "final expression", str: "two_s(A, B)", num: "two_i(A, B)", final: true},
}

type withinCase struct {
	name   string
	source string
	// refused: the statement reads the part after moving it. A string
	// read in place before the move is copied where it is read instead.
	refused bool
}

// withinGrid makes a program for each reader, consumer and order, with
// the struct a binding of the function's own.
func withinGrid() []withinCase {
	var cases []withinCase
	for _, reader := range withinReaders {
		for _, consumer := range withinConsumers {
			for _, after := range []bool{false, true} {
				statement := consumer.num
				if reader.str {
					statement = consumer.str
				}
				a, b := reader.expr, "take(s.o)"
				order := "before"
				if after {
					order = "after"
					if consumer.name == "named arguments" {
						// Written in the other order, the reader is
						// evaluated after the move.
						statement = strings.NewReplacer("rev_s(a: A, n: B)", "rev_s(n: B, a: A)", "rev_i(a: A, n: B)", "rev_i(n: B, a: A)").Replace(statement)
					} else {
						// The move first: the reader is the second operand.
						statement = strings.NewReplacer("two_s(A, B)", "rev_s(B, A)", "two_i(A, B)", "rev_i(B, A)", "A + \"{B}\"", "\"{B}\" + A", "\"{A + B}\"", "\"{B + A}\"", "\"{A}/{B}\"", "\"{B}/{A}\"").Replace(statement)
					}
				}
				statement = strings.NewReplacer("A", a, "B", b).Replace(statement)
				body := reader.pre
				if consumer.final {
					body += statement + "\n"
				} else {
					body += "let k = " + statement + "\nk\n"
				}
				if reader.match {
					if consumer.final {
						body = "match s.o.at(0) {\n  e => " + statement + ",\n  _ => \"none\",\n}\n"
					} else {
						body = "let k = match s.o.at(0) {\n  e => " + statement + ",\n  _ => \"none\",\n}\nk\n"
					}
				}
				fn := fmt.Sprintf("within%d", len(cases)+1)
				hold := "let s = mk(%d)"
				if reader.box {
					hold = "let s = &mut mk(%d)"
				}
				source := fieldMovePrelude + withinPrelude +
					fmt.Sprintf("fn %s() Str {\n  "+hold+"\n%s}\n\n", fn, len(cases)+1, indent(body, "  ")) +
					fmt.Sprintf("fn main() {\n  io::print(%s())\n}\n", fn)
				cases = append(cases, withinCase{
					name:    fmt.Sprintf("%s/%s/%s", reader.name, consumer.name, order),
					source:  source,
					refused: after && reader.part,
				})
			}
		}
	}
	return cases
}

// TestFieldMovesWithinAStatement moves `s.o` in a statement one of whose
// operands reads it. A string read in place before the move, as an
// element, through a borrow or a view, or by a pattern name, is copied
// where it is read, and a number is read out before the move; read after
// the move, the part is refused, except by a pattern name, which copies
// the element where it is bound. What the check accepts prints what it
// prints with the collector, in a debug and a release build, and leaves
// nothing live; what it refuses, the plan's verification reports with
// the walk's rules for what follows a move off.
func TestFieldMovesWithinAStatement(t *testing.T) {
	cases := withinGrid()
	refused := 0
	for _, tc := range cases {
		if tc.refused {
			refused++
		}
	}
	if len(cases) != 120 || refused != 45 {
		t.Errorf("%d programs, %d refused, want 120 and 45", len(cases), refused)
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			program, err := singleOwnerFrontendForTest("main.ard", tc.source)
			if err != nil {
				t.Fatalf("frontend: %v\n%s", err, tc.source)
			}
			found := ownership.Errors(ownership.Check(program, ownership.Options{Include: FollowsOwnership}))
			for _, d := range found {
				if d.Internal {
					t.Fatalf("internal error: %s\n%s", d.Message, tc.source)
				}
			}
			if !tc.refused {
				if len(found) > 0 {
					t.Fatalf("refused: %s\n%s", found[0].Message, tc.source)
				}
				runAgainstCollector(t, tc.source)
				return
			}
			if len(found) == 0 || !strings.Contains(found[0].Message, "`s.o` is used after it was moved") && !strings.Contains(found[0].Message, "still borrows") {
				t.Fatalf("diagnostics %v, want the part read after it was moved refused\n%s", found, tc.source)
			}
			program, err = singleOwnerFrontendForTest("main.ard", tc.source)
			if err != nil {
				t.Fatalf("frontend: %v", err)
			}
			internal := false
			for _, d := range ownership.Errors(ownership.Check(program, ownership.Options{Include: FollowsOwnership, UncheckedPartReads: true})) {
				internal = internal || d.Internal
			}
			if !internal {
				t.Errorf("with the walk's rules off, the plan's verification reports nothing; refused with: %s\n%s", found[0].Message, tc.source)
			}
		})
	}
}
