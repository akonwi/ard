package ownership

import (
	"fmt"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/air"
)

const operandDecls = `fn consume(own xs: [Str]) Int {
  xs.size()
}

fn consumen(own xs: [[Int]]) Int {
  xs.size()
}

fn clear(xs: &mut [Str]) Int {
  xs.* = ["c {1}"]
  1
}

fn clearn(xs: &mut [[Int]]) Int {
  xs.* = [[7]]
  1
}

fn grows(s: &mut Str) Str {
  s.* = "new {9}"
  "r"
}

fn first(p: &[Str]) &Str {
  &p[0]
}

fn two(x: Str, y: Int) Str {
  "{x}/{y}"
}

fn named(a: Int, b: Str) Str {
  "{a}:{b}"
}

fn sizes(l: [Int], n: Int) Int {
  l.size() + n
}

fn pl(p: &[Str], n: Int) Int {
  p.size() + n
}

fn takel(own xs: [Str]) Str {
  "t {xs.size()}"
}

struct Box {
  items: [Str],
  name: Str,
}

fn takeb(own b: Box) Str {
  b.name
}

fn bclear(bs: &mut [Box]) Str {
  bs.* = []
  "b"
}

fn mclear(m: &mut [Str: Int]) Int {
  m.* = [:]
  1
}
`

// An operand read in place is in use until the expression around it has
// run, and the storage an operation changing its target in place writes to
// is read before its operands. At 0868b872 a later operand that moved,
// changed or lent for writing what such an operand read was judged against
// what is in use after the statement alone, and each of these was accepted
// and read or wrote freed memory without the collector. An operand that
// owns storage, or a borrow, is refused; each twin does the same work in an
// order that is sound.
func TestOperandsInUseUntilTheirExpressionRuns(t *testing.T) {
	offset := strings.Count(operandDecls, "\n")
	tests := []struct {
		name   string
		hazard string
		want   string
		twin   string
	}{
		{
			name: "an element of a list of lists, then a lend for writing",
			hazard: `fn main() {
  mut ys = [[1, 2], [3]]
  let n = sizes(ys[0], clearn(&mut ys))
}`,
			want: "3: `ys` is borrowed for writing while an earlier operand still reads it in place",
			twin: `fn main() {
  mut ys = [[1, 2], [3]]
  let n = sizes(ys[0].copy(), clearn(&mut ys))
}`,
		},
		{
			name: "an element of a list of lists, then a move",
			hazard: `fn main() {
  let ys = [[1, 2], [3]]
  let n = sizes(ys[0], consumen(move ys))
}`,
			want: "3: `ys` is moved while an earlier operand still reads it in place",
			twin: `fn main() {
  let ys = [[1, 2], [3]]
  let n = sizes(ys[0].copy(), consumen(move ys))
}`,
		},
		{
			name: "a borrow, then a move of what it borrows",
			hazard: `fn main() {
  let xs = ["a {1}"]
  let n = pl(&xs, consume(move xs))
}`,
			want: "3: `xs` is moved while an earlier operand still reads it in place",
			twin: `fn main() {
  let xs = ["a {1}"]
  let n = pl(&xs, 1) + consume(move xs)
}`,
		},
		{
			name: "a receiver, then an argument",
			hazard: `fn main() {
  mut ys = [[1, 2], [3]]
  let n = ys.at(clearn(&mut ys)).or([]).size()
}`,
			want: "3: `ys` is borrowed for writing while an earlier operand still reads it in place",
			twin: `fn main() {
  mut ys = [[1, 2], [3]]
  let i = clearn(&mut ys)
  let n = ys.at(i).or([]).size()
}`,
		},
		{
			name: "an element assignment whose value moves the list",
			hazard: `fn main() {
  mut xs = ["a {1}", "b {2}"]
  xs[0] = takel(move xs)
}`,
			want: "3: `xs` is moved before the assignment writes where it reads",
			twin: `fn main() {
  mut xs = ["a {1}", "b {2}"]
  xs[0] = takel(xs.copy())
}`,
		},
		{
			name: "an element assignment whose value changes the list",
			hazard: `fn main() {
  mut xs = ["a {1}", "b {2}"]
  xs[1] = "{clear(&mut xs)}"
}`,
			want: "3: `xs` is borrowed for writing before the assignment writes where it reads",
			twin: `fn main() {
  mut xs = ["a {1}", "b {2}"]
  let v = "{clear(&mut xs)}"
  xs[0] = v
}`,
		},
		{
			name: "an element assignment through a parameter",
			hazard: `fn set(xs: &mut [Str]) {
  xs[0] = "{clear(xs)}"
}`,
			want: "2: what `xs` points at is used for writing before the assignment writes where it reads",
			twin: `fn set(xs: &mut [Str]) {
  let v = "{clear(xs)}"
  xs[0] = v
}`,
		},
		{
			name: "an element assignment through a borrow of the list",
			hazard: `fn main() {
  mut xs = ["a {1}", "b {2}"]
  let p = &mut xs
  p[0] = takel(move xs)
}`,
			want: "4: `xs` is moved while `p` still borrows it for writing [3: borrowed for writing here]",
			twin: `fn main() {
  mut xs = ["a {1}", "b {2}"]
  let p = &mut xs
  p[0] = takel(p.copy())
}`,
		},
		{
			name: "a map entry whose value changes the map",
			hazard: `fn main() {
  mut m = ["k": 1]
  m.set("j", mclear(&mut m))
}`,
			want: "3: `m` is borrowed for writing before the change writes where it reads",
			twin: `fn main() {
  mut m = ["k": 1]
  let v = mclear(&mut m)
  m.set("j", v)
}`,
		},
		{
			name: "a field of an element whose value changes the list",
			hazard: `fn main() {
  mut bs = [Box{items: [], name: "n {1}"}]
  bs[0].name = bclear(&mut bs)
}`,
			want: "3: `bs` is borrowed for writing before the assignment writes where it reads",
			twin: `fn main() {
  mut bs = [Box{items: [], name: "n {1}"}]
  let v = bclear(&mut bs)
  bs = [Box{items: [], name: v}]
}`,
		},
		{
			name: "a push onto an element whose value changes the list",
			hazard: `fn main() {
  mut ys = [[1, 2], [3]]
  ys[0].push(clearn(&mut ys))
}`,
			want: "3: `ys` is borrowed for writing before the change writes where it reads",
			twin: `fn main() {
  mut ys = [[1, 2], [3]]
  let v = clearn(&mut ys)
  ys[0].push(v)
}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := moveLines(shiftLines(Check(lowerForTest(t, operandDecls+tt.hazard), Options{}), offset))
			if len(got) == 0 || got[0] != tt.want {
				t.Fatalf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(got, "\n  "), tt.want)
			}
			if found := Check(lowerForTest(t, operandDecls+tt.twin), Options{}); len(found) > 0 {
				t.Fatalf("twin: diagnostics:\n  %s", strings.Join(moveLines(shiftLines(found, offset)), "\n  "))
			}
			if strings.Contains(tt.want, "`p` still borrows it") {
				// The loan rule's: the assignment uses `p` after its value.
				return
			}
			skipOperandRule = true
			defer func() { skipOperandRule = false }()
			if !letThrough(Check(lowerForTest(t, operandDecls+tt.hazard), Options{})) {
				t.Fatalf("with the rule off, want an internal error")
			}
		})
	}
}

// letThrough reports whether found has the internal error verifyOperands
// gives.
func letThrough(found []Diagnostic) bool {
	for _, d := range found {
		if d.Internal && strings.Contains(d.Message, "which the borrow check let through") {
			return true
		}
	}
	return false
}

// An operand of a type that copies implicitly, read in place and then
// moved, changed or lent for writing by a later operand, is copied where it
// is evaluated. The grid is what the other sessions found read freed
// memory at 0868b872: an element read in place, a read through a borrow,
// through a view and a pattern's name, as an argument, the left operand of
// `+`, a named argument and in a function's result, for a move and for a
// change. Its twins copy nothing.
func TestOperandsThatCopyImplicitlyAreCopiedWhereEvaluated(t *testing.T) {
	type read struct{ name, setup, operand string }
	reads := []read{
		{"an element", "", "xs[0]"},
		{"through a borrow", "  let r = first(&xs)\n", "r.*"},
		{"through a view", "  let w = xs.slice().expect(\"s\")\n", "w[0]"},
		{"a pattern's name", "", "v"},
	}
	type shape struct{ name, form string }
	shapes := []shape{
		{"an argument", "two(X, Y)"},
		{"an operator", "X + \"{Y}\""},
		{"a named argument", "named(b: X, a: Y)"},
		{"a function's result", "two(X, Y)"},
	}
	for _, how := range []struct{ name, later string }{{"moved", "consume(move xs)"}, {"changed", "clear(&mut xs)"}} {
		for _, r := range reads {
			for _, s := range shapes {
				t.Run(how.name+"/"+r.name+"/"+s.name, func(t *testing.T) {
					expr := strings.NewReplacer("X", r.operand, "Y", how.later).Replace(s.form)
					if r.operand == "v" {
						expr = "match xs.at(0) {\n    v => " + expr + ",\n    _ => \"none\",\n  }"
					}
					body := "let k = " + expr + "\n  k"
					if s.name == "a function's result" {
						body = expr
					}
					src := operandDecls + "fn f() Str {\n  mut xs = [\"a {1}\", \"b {2}\"]\n" + r.setup + "  " + body + "\n}\n"
					program := lowerForTest(t, src)
					found, plan := CheckWithPlan(program, Options{})
					if len(found) > 0 {
						t.Fatalf("diagnostics:\n  %s", strings.Join(moveLines(found), "\n  "))
					}
					if !copiesOperand(program, plan, r.operand) {
						t.Fatalf("the operand %s is not copied where it is evaluated", r.operand)
					}
					skipOperandRule = true
					defer func() { skipOperandRule = false }()
					if !letThrough(Check(lowerForTest(t, src), Options{})) {
						t.Fatalf("with the rule off, want an internal error")
					}
				})
			}
		}
	}
	// The common statement, and the other order, copy nothing.
	for _, src := range []string{
		"fn f() Str {\n  mut xs = [\"a {1}\", \"b {2}\"]\n  two(xs[0], 1)\n}\n",
		"fn f() Str {\n  mut xs = [\"a {1}\", \"b {2}\"]\n  named(a: clear(&mut xs), b: xs[0])\n}\n",
		"fn f() Str {\n  mut s = \"s {1}\"\n  s = s + \"x\"\n  s\n}\n",
	} {
		program := lowerForTest(t, operandDecls+src)
		found, plan := CheckWithPlan(program, Options{})
		if len(found) > 0 {
			t.Fatalf("diagnostics:\n  %s", strings.Join(moveLines(found), "\n  "))
		}
		if copiesOperand(program, plan, "") {
			t.Fatalf("%s: an operand is copied", src)
		}
	}
}

// copiesOperand reports whether f's plan copies an operand where it is
// evaluated, for one statement (Copies and Temporaries); of the kind the
// operand text names, when it is not empty.
func copiesOperand(program *air.Program, plan *Plan, operand string) bool {
	for i := range program.Functions {
		fn := &program.Functions[i]
		if fn.Name != "f" {
			continue
		}
		facts := plan.Functions[fn]
		for e := range facts.Copies {
			if !facts.Temporaries[e] {
				continue
			}
			switch {
			case operand == "":
				return true
			case operand == "xs[0]" || operand == "w[0]":
				if e.Kind == air.ExprListAt {
					return true
				}
			case operand == "r.*":
				if e.Kind == air.ExprDeref {
					return true
				}
			case operand == "v":
				if e.Kind == air.ExprLoadLocal {
					return true
				}
			}
		}
	}
	return false
}

// A borrow of a binding's slot points where the binding is, whatever is
// done to its value after, and a copy of a pointer where the pointer does:
// a later change through it, or to the binding's value, leaves what the
// earlier operand passes as good as it was. Only a move empties the slot.
// The first of these is the lexer's `self.push(self.take_identifier())`;
// `record(&mut self.tokens, self.label)` lends one field for writing and
// reads another, as the markdown parser's inliner does.
// A field of a binding is in the binding's slot too: a value that moves the
// binding leaves the slot empty, and the field written there is the
// binding's again.
func TestBorrowsOfSlotsOutliveLaterChanges(t *testing.T) {
	const decls = `struct Lexer {
  tokens: [Str],
  at: Int,
  label: Str,
}

impl Lexer {
  fn mut take() Str {
    self.at =+ 1
    self.tokens = []
    "t {self.at}"
  }

  fn mut push(s: Str) {
    self.tokens.push(s)
  }

  fn mut step() {
    self.push(self.take())
  }

  fn mut note() {
    let n = record(&mut self.tokens, self.label)
  }
}

fn record(tokens: &mut [Str], label: Str) Int {
  tokens.push(label)
  1
}
`
	for _, src := range []string{
		decls,
		operandDecls + "fn main() {\n  mut xs = [\"a {1}\"]\n  let n = pl(&xs, clear(&mut xs))\n}\n",
		operandDecls + "fn main() {\n  mut xs = [\"a {1}\"]\n  let p = &mut xs\n  let n = pl(p, clear(p))\n}\n",
		operandDecls + "fn main() {\n  mut b = Box{items: [], name: \"n {1}\"}\n  b.items = [takeb(move b)]\n}\n",
	} {
		if found := Check(lowerForTest(t, src), Options{}); len(found) > 0 {
			t.Fatalf("diagnostics:\n  %s", strings.Join(moveLines(found), "\n  "))
		}
	}
}

// What an operand reads in place through a borrow a call returns, a view a
// call returns, or a copy of a pointer, is read from what the borrow, the
// view or the pointer reaches. At e76c94ce each of these was taken to read
// nothing a later operand changed, and read freed memory without the
// collector. Each is copied where it is evaluated now, and the verifier,
// which works out what an operand reads apart from the rule, finds each
// with the rule off.
func TestOperandsReadThroughBorrowsCallsReturn(t *testing.T) {
	const decls = operandDecls + `fn view(p: &[Str]) Slice<Str> {
  p.slice().expect("v")
}

fn regrow(xs: &mut [Str]) Int {
  xs.* = []
  for i in 0..30 {
    xs.push("rg {i}")
  }
  1
}

fn resetb(b: &mut Box) Int {
  b.* = Box{items: ["rb {1}"], name: "rn {1}"}
  1
}

fn pll(p: &[Str], n: Int) Int {
  p.size() + n
}

`
	for _, tt := range []struct{ name, body, kind string }{
		{"a copy of a pointer, changed through the pointer", "  let p = &mut xs\n  let q = p\n  two(q[0], clear(p))", "ExprListAt"},
		{"an element of a view a call returns", "  view(&xs)[0] + \"{regrow(&mut xs)}\"", "ExprListAt"},
		{"an element of a view a call returns, through a pointer", "  let p = &mut xs\n  view(p)[0] + \"{regrow(p)}\"", "ExprListAt"},
		{"what a borrow a call returns points at", "  two(first(&xs).*, clear(&mut xs))", "ExprDeref"},
		{"what a borrow a call returns points at, an operator", "  first(&xs).* + \"{clear(&mut xs)}\"", "ExprDeref"},
		{"an element of a view a call returns, unwrapped", "  two(view(&xs).at(0).or(\"d\"), clear(&mut xs))", "ExprMaybeOr"},
		// A later operand that assigns the binding itself, in a block: the
		// verifier sees what the block's statements do as well as what
		// their expressions do.
		{"an element, then a block that assigns the list", "  two(xs[0], {\n    xs = [\"n {3}\"]\n    1\n  })", "ExprListAt"},
		{"what a borrow a call returns points at, then a block that assigns the list", "  two(first(&xs).*, {\n    xs = [\"n {3}\"]\n    1\n  })", "ExprDeref"},
		{"a field, then a block that sets it", "  mut b = Box{items: [], name: \"n {1}\"}\n  two(b.name, {\n    b.name = \"z {2}\"\n    1\n  })", "ExprGetField"},
		{"a binding, then a block that adds to it", "  mut s = \"s {1}\"\n  two(s, {\n    s =+ \"t\"\n    1\n  })", "ExprLoadLocal"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src := decls + "fn f() Str {\n  mut xs = [\"a {1}\", \"b {2}\"]\n" + tt.body + "\n}\n"
			program := lowerForTest(t, src)
			found, plan := CheckWithPlan(program, Options{})
			if len(found) > 0 {
				t.Fatalf("diagnostics:\n  %s", strings.Join(moveLines(found), "\n  "))
			}
			copied := false
			for i := range program.Functions {
				fn := &program.Functions[i]
				if fn.Name != "f" {
					continue
				}
				for e := range plan.Functions[fn].Copies {
					copied = copied || plan.Functions[fn].Temporaries[e] && kindName(e.Kind) == tt.kind
				}
			}
			if !copied {
				t.Fatalf("the operand is not copied where it is evaluated")
			}
			skipOperandRule = true
			defer func() { skipOperandRule = false }()
			if !letThrough(Check(lowerForTest(t, src), Options{})) {
				t.Fatalf("with the rule off, want an internal error")
			}
		})
	}
	// A borrow of a field of what a pointer points at points there whatever
	// is done through the pointer, as one of a binding's own field does.
	// So does one through a copy of the pointer, either way round.
	for _, body := range []string{
		"  let p = &mut b\n  let n = pll(&p.items, resetb(p))",
		"  let p = &mut b\n  let q = p\n  let n = pll(&p.items, resetb(q))",
		"  let p = &mut b\n  let q = p\n  let n = pll(&q.items, resetb(p))",
	} {
		src := decls + "fn main() {\n  mut b = Box{items: [\"i {1}\"], name: \"n {1}\"}\n" + body + "\n}\n"
		if found := Check(lowerForTest(t, src), Options{}); len(found) > 0 {
			t.Fatalf("%s: diagnostics:\n  %s", body, strings.Join(moveLines(found), "\n  "))
		}
	}
}

// kindName names the kinds of expression the tests look for.
func kindName(kind air.ExprKind) string {
	switch kind {
	case air.ExprListAt:
		return "ExprListAt"
	case air.ExprDeref:
		return "ExprDeref"
	case air.ExprMaybeOr:
		return "ExprMaybeOr"
	case air.ExprGetField:
		return "ExprGetField"
	case air.ExprLoadLocal:
		return "ExprLoadLocal"
	}
	return ""
}

// A borrow or a view a call makes through a pointer, `first(p)` or
// `view(p)`, points into the storage the pointer reaches, not where the
// pointer is: a change through the pointer, or a copy of it, that frees
// that storage leaves it dangling. Passed on whole as an earlier operand
// it cannot be copied, and is refused. At a8945627 each was accepted, and
// read freed memory without the collector: through the pointer itself
// since 9bee134f, as the call's result counted as new; through a copy of
// it since 1063af3e, as a value holding a loan of a pointer's copy counted
// as a copy of the pointer. The verifier, which takes an operand as a copy
// of a pointer only as it is written, finds each with the rule off. The
// pointer itself, a copy of it, `&p.*` and `&p.field` still point where
// the pointer does, and stay accepted.
func TestBorrowsACallMakesThroughAPointer(t *testing.T) {
	const decls = operandDecls + `fn reg(xs: &mut [Str]) Int {
  xs.* = []
  for i in 0..30 {
    xs.push("rg {i}")
  }
  1
}

fn regs(b: &mut Box) Int {
  b.* = Box{items: [], name: ""}
  for i in 0..30 {
    b.items.push("rb {i}")
  }
  1
}

fn view(p: &[Str]) Slice<Str> {
  p.slice().expect("v")
}

fn viewfirst(v: Slice<Str>) Slice<Str> {
  v
}

fn pfirst(p: &mut [Str]) &Str {
  &p[0]
}

fn plv(v: Slice<Str>, n: Int) Int {
  v.size() + n
}

fn ps(p: &Str, n: Int) Int {
  p.size() + n
}

fn idp(b: &mut Box) &mut Box {
  b
}

`
	list := "fn main() {\n  mut xs = [\"a {1}\", \"b {2}\"]\n  let p = &mut xs\n  let q = p\n  let n = %s\n}\n"
	box := "fn main() {\n  mut b = Box{items: [\"i {1}\"], name: \"n {1}\"}\n  let p = &mut b\n  let q = p\n  let n = %s\n}\n"
	for _, tt := range []struct{ form, expr, want string }{
		{list, "ps(first(p), reg(p))", "what `p` points at"},
		{list, "ps(pfirst(p), reg(p))", "what `p` points at"},
		{list, "plv(p.slice().expect(\"s\"), reg(p))", "what `p` points at"},
		{list, "plv(view(p), reg(p))", "what `p` points at"},
		{list, "plv(viewfirst(view(p)), reg(p))", "what `p` points at"},
		{box, "plv(view(&p.items), regs(p))", "what `p` points at"},
		{list, "plv(view(p), reg(q))", "what `q` points at"},
		{list, "ps(pfirst(p), reg(q))", "what `q` points at"},
		{list, "plv(p.slice().expect(\"s\"), reg(q))", "what `q` points at"},
		{box, "plv(view(&p.items), regs(q))", "what `q` points at"},
	} {
		t.Run(tt.expr, func(t *testing.T) {
			src := decls + fmt.Sprintf(tt.form, tt.expr)
			found := Check(lowerForTest(t, src), Options{})
			want := tt.want + " is used for writing while an earlier operand still reads it in place"
			if len(found) == 0 || found[0].Message != want || found[0].Internal {
				t.Fatalf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(moveLines(found), "\n  "), want)
			}
			skipOperandRule = true
			defer func() { skipOperandRule = false }()
			if !letThrough(Check(lowerForTest(t, src), Options{})) {
				t.Fatalf("with the rule off, want an internal error")
			}
		})
	}
	for _, tt := range []struct{ form, expr string }{
		{list, "pl(p, reg(p))"},
		{list, "pl(q, reg(p))"},
		{list, "pl(&p.*, reg(q))"},
		{box, "pll(&p.items, regs(q))"},
		{box, "pll(&q.items, regs(p))"},
		{box, "ps(&p.name, regs(q))"},
		{box, "pll(&p.items, regs(idp(q)))"},
	} {
		src := decls + "fn pll(p: &[Str], n: Int) Int {\n  p.size() + n\n}\n\n" + fmt.Sprintf(tt.form, tt.expr)
		if found := Check(lowerForTest(t, src), Options{}); len(found) > 0 {
			t.Fatalf("%s: diagnostics:\n  %s", tt.expr, strings.Join(moveLines(found), "\n  "))
		}
	}
}

// A name is the pointer it was given only when every value it is given is
// a copy of that pointer by assignment: `let k = p`, `k = p`, `&p.*`, or
// a chain of those. A pointer a call returns, of the pointer's own type,
// as `kid0(p)` returns `&mut p.kids[0]`, points into what p points at, and
// is in the way of a write through p: at f7c3ea0a each of these was
// accepted and read the freed child. The verifier finds each with the rule
// off.
func TestANameACallGivesIsNotThePointer(t *testing.T) {
	const decls = `struct N {
  items: [Str],
  kids: [N],
}

impl N {
  fn mut kid() &mut N {
    &mut self.kids[0]
  }
}

fn mkn() N {
  N{items: ["top {1}"], kids: [N{items: ["kid {1}", "kid {2}"], kids: []}]}
}

fn resetn(n: &mut N) Int {
  n.* = N{items: ["rn {1}"], kids: []}
  1
}

fn kid0(n: &mut N) &mut N {
  &mut n.kids[0]
}

fn kidOrSelf(n: &mut N, c: Bool) &mut N {
  match c {
    true => &mut n.kids[0],
    false => n,
  }
}

fn idn(n: &mut N) &mut N {
  n
}

fn shown(n: &N, x: Int) Str {
  "{n.items[0]}/{n.items.size()}/{x}"
}

fn pln(p: &[Str], n: Int) Str {
  "{p[0]}/{p.size()}/{n}"
}

fn gate() Bool {
  [1, 2].size() > 1
}

fn fi(n: Int) Str {
  "f {n}"
}

fn gl(n: &mut N) [Str] {
  n.* = N{items: ["rn {1}"], kids: []}
  ["g {1}"]
}

`
	main := "fn main() {\n  mut n = mkn()\n  mut other = mkn()\n  let p = &mut n\n%s}\n"
	const want = "what `p` points at is used for writing while an earlier operand still reads it in place"
	for _, tt := range []struct{ name, body string }{
		{"k", "  let k = kid0(p)\n  let s = shown(k, resetn(p))\n"},
		{"&k.items", "  let k = kid0(p)\n  let s = pln(&k.items, resetn(p))\n"},
		{"&k.*", "  let k = kid0(p)\n  let s = shown(&k.*, resetn(p))\n"},
		{"either", "  let k = kidOrSelf(p, gate())\n  let s = pln(&k.items, resetn(p))\n"},
		{"reassigned", "  mut k = p\n  k = kid0(p)\n  let s = pln(&k.items, resetn(p))\n"},
		{"in a branch", "  mut k = p\n  if gate() {\n    k = kid0(p)\n  }\n  let s = pln(&k.items, resetn(p))\n"},
		{"a copy of it", "  let k = kid0(p)\n  let j = k\n  let s = shown(j, resetn(p))\n"},
		{"identity", "  let k = idn(p)\n  let s = shown(k, resetn(p))\n"},
		{"method", "  let k = p.kid()\n  let s = shown(k, resetn(p))\n"},
		{"closure", "  let get = fn(m: &mut N) &mut N { &mut m.kids[0] }\n  let k = get(p)\n  let s = shown(k, resetn(p))\n"},
		{"named", "  let k = kid0(p)\n  let s = shown(n: k, x: resetn(p))\n"},
		{"to a closure", "  let k = kid0(p)\n  let c = fn(x: &N, y: Int) Str { shown(x, y) }\n  let s = c(k, resetn(p))\n"},
		// Deliberate: each is correct as run, and refused. The check sees
		// every value a name is given, not which one it holds where it is
		// read, and takes a pointer a call or a match gives for one into
		// what p points at.
		{"kid0 then p", "  mut k = kid0(p)\n  k = p\n  let s = pln(&k.items, resetn(p))\n"},
		{"p then other", "  mut k = p\n  k = &mut other\n  let s = shown(k, resetn(p))\n"},
		{"p through a Maybe", "  let k = Maybe::new(p).expect(\"k\")\n  let s = shown(k, resetn(p))\n"},
		{"p from every arm", "  let k = match gate() {\n    true => p,\n    false => p,\n  }\n  let s = shown(k, resetn(p))\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src := decls + fmt.Sprintf(main, tt.body)
			found := Check(lowerForTest(t, src), Options{})
			if len(found) == 0 || found[0].Message != want || found[0].Internal {
				t.Fatalf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(moveLines(found), "\n  "), want)
			}
			// The help says why the name is not taken for p.
			if !strings.HasSuffix(found[0].Help, "and may point into what `p` points at: split the statement, so that the borrow the earlier operand passes is done with first") || !strings.Contains(found[0].Help, "is given a value other than `p` or a copy of it") {
				t.Fatalf("help: %s", found[0].Help)
			}
			if strings.HasPrefix(tt.name, "kid0 then") || strings.HasPrefix(tt.name, "p ") {
				return
			}
			skipOperandRule = true
			defer func() { skipOperandRule = false }()
			if !letThrough(Check(lowerForTest(t, src), Options{})) {
				t.Fatalf("with the rule off, want an internal error")
			}
		})
	}
	t.Run("written through a name given a copy and another", func(t *testing.T) {
		// Deliberate, as the two before.
		src := decls + fmt.Sprintf(main, "  mut k = p\n  k = &mut other\n  let s = shown(&p.*, resetn(k))\n")
		const want = "what `k` points at is used for writing while an earlier operand still reads it in place"
		found := Check(lowerForTest(t, src), Options{})
		if len(found) == 0 || found[0].Message != want {
			t.Fatalf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(moveLines(found), "\n  "), want)
		}
		const help = "`k` is given a value other than `p` or a copy of it, and may point into what `p` points at: split the statement, so that the borrow the earlier operand passes is done with first"
		if found[0].Help != help {
			t.Fatalf("help: %s\nwant: %s", found[0].Help, help)
		}
	})
	t.Run("parameter", func(t *testing.T) {
		src := decls + "fn f(p: &mut N) Str {\n  let k = kid0(p)\n  shown(k, resetn(p))\n}\n\nfn main() {\n  mut n = mkn()\n  let s = f(&mut n)\n}\n"
		found := Check(lowerForTest(t, src), Options{})
		if len(found) == 0 || found[0].Message != want || found[0].Internal {
			t.Fatalf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(moveLines(found), "\n  "), want)
		}
		skipOperandRule = true
		defer func() { skipOperandRule = false }()
		if !letThrough(Check(lowerForTest(t, src), Options{})) {
			t.Fatalf("with the rule off, want an internal error")
		}
	})
	// The other rules that hold a name given a pointer a call made through
	// p do not take it for p: the target of an assignment (E2) and a name
	// used in a later statement are in the way of a write through p or a
	// copy of it, as a copy of p itself is.
	for _, body := range []string{
		"  let k = kid0(p)\n  k.items[0] = fi(resetn(p))\n  let s = k.items[0]\n",
		"  let k = kid0(p)\n  k.items = gl(p)\n  let s = k.items[0]\n",
		"  let k = kid0(p)\n  k.* = N{items: [fi(resetn(p))], kids: []}\n  let s = k.items[0]\n",
		"  let k = kid0(p)\n  let r = resetn(p)\n  let s = k.items.size()\n",
		"  let k = kid0(p)\n  let j = p\n  let r = resetn(j)\n  let s = k.items[0]\n",
		"  let j = p\n  let k = kid0(j)\n  let r = resetn(p)\n  let s = k.items[0]\n",
		"  let k = p\n  let r = resetn(p)\n  let s = k.items[0]\n",
	} {
		src := decls + fmt.Sprintf(main, body)
		const held = "what `p` points at is used for writing while `k` still borrows it for writing"
		if found := Check(lowerForTest(t, src), Options{}); len(found) == 0 || found[0].Message != held {
			t.Fatalf("%s: diagnostics:\n  %s\nwant first:\n  %s", body, strings.Join(moveLines(found), "\n  "), held)
		}
	}
	// Copies by assignment are the pointer: a write through any of them
	// leaves where the operand reads.
	for _, body := range []string{
		"  let k = p\n  let s = shown(k, resetn(p))\n",
		"  let k = p\n  let s = pln(&k.items, resetn(p))\n",
		"  let k = &p.*\n  let s = shown(&k.*, resetn(p))\n",
		"  let k = p\n  let j = k\n  let s = shown(j, resetn(k))\n",
		"  mut k = p\n  if gate() {\n    k = p\n  }\n  let s = pln(&k.items, resetn(p))\n",
		"  let j = p\n  mut k = j\n  if gate() {\n    k = &mut j.*\n  }\n  let s = shown(k, resetn(j))\n",
		"  let j = p\n  mut k = j\n  if gate() {\n    k = &mut j.*\n  }\n  let s = shown(&j.*, resetn(k))\n",
	} {
		src := decls + fmt.Sprintf(main, body)
		if found := Check(lowerForTest(t, src), Options{}); len(found) > 0 {
			t.Fatalf("%s: diagnostics:\n  %s", body, strings.Join(moveLines(found), "\n  "))
		}
	}
}

// A borrow or a view a call returns, passed on whole as an earlier
// operand, reads what it borrows until the call it is passed to runs, and a
// later operand that moves that, whole or a part of it, is refused by the
// rule. At eaddc11e, and at 38cb72bd for parts, each was stopped only by a
// verifier, as an error of the compiler's; at 9bee134f the whole moves
// were accepted and read freed memory. The verifiers find each with the
// rule off.
func TestBorrowsACallReturnsAgainstLaterMoves(t *testing.T) {
	const decls = `struct P {
  s: Str,
  t: Str,
}

struct Q {
  p: P,
  xs: [Str],
}

struct QQ {
  q: Q,
  ys: [Str],
}

fn mkq() Q {
  Q{p: P{s: "s {1}", t: "t {2}"}, xs: ["q {1}"]}
}

fn mkqq() QQ {
  QQ{q: mkq(), ys: ["yy {1}"]}
}

fn take(own xs: [Str]) Int {
  xs.size()
}

fn takeq(own q: Q) Int {
  q.xs.size()
}

fn first(p: &[Str]) &Str {
  &p[0]
}

fn view(p: &[Str]) Slice<Str> {
  p.slice().expect("v")
}

fn plv(v: Slice<Str>, n: Int) Int {
  v.size() + n
}

fn ps(p: &Str, n: Int) Int {
  p.size() + n
}

fn idr(r: &Str) &Str {
  r
}

fn keepRet(own xs: [Str], r: &Str) &Str {
  let k = xs.size()
  r
}

fn keepView(own xs: [Str], v: Slice<Str>) Slice<Str> {
  let k = xs.size()
  v
}

`
	for _, tt := range []struct{ setup, expr, moved string }{
		{"let xs = [\"a {1}\", \"b {2}\"]", "plv(view(&xs), take(move xs))", "xs"},
		{"let xs = [\"a {1}\", \"b {2}\"]", "ps(first(&xs), take(move xs))", "xs"},
		{"let q = mkq()", "plv(view(&q.xs), takeq(move q))", "q"},
		{"let q = mkq()", "plv(view(&q.xs), take(q.xs))", "q"},
		{"let q = mkq()", "ps(first(&q.xs), take(q.xs))", "q"},
		{"let qq = mkqq()", "plv(view(&qq.q.xs), takeq(qq.q))", "qq"},
		{"let q = mkq()", "ps(idr(first(&q.xs)), take(q.xs))", "q"},
		{"let qq = mkqq()", "plv(keepView(qq.q.xs, view(&qq.ys)), take(qq.ys))", "qq"},
		{"let qq = mkqq()", "ps(keepRet(qq.ys, &qq.q.p.s), takeq(qq.q))", "qq"},
		{"let qq = mkqq()", "ps(keepRet([\"n {1}\"], &qq.q.p.s), takeq(qq.q))", "qq"},
	} {
		t.Run(tt.expr, func(t *testing.T) {
			src := decls + "fn main() {\n  " + tt.setup + "\n  let n = " + tt.expr + "\n}\n"
			found := Check(lowerForTest(t, src), Options{})
			want := "`" + tt.moved + "` is moved while an earlier operand still reads it in place"
			if len(found) == 0 || found[0].Message != want || found[0].Internal {
				t.Fatalf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(moveLines(found), "\n  "), want)
			}
			skipOperandRule = true
			defer func() { skipOperandRule = false }()
			for _, d := range Check(lowerForTest(t, src), Options{}) {
				if d.Internal {
					return
				}
			}
			t.Fatalf("with the rule off, want an internal error")
		})
	}
}
