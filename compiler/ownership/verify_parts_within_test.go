package ownership

import (
	"strings"
	"testing"
)

// Each program below moves `q.xs` in a statement that also reads its
// storage where the statement uses it: an operand read in place before
// the move, or a binding that borrows the part, a view of it or a pattern
// name for an element of it, read at or after the move. The check refuses
// each, or copies what is read where it is read (operandsInUse). With the
// rules that do either off (the walk's for what follows a move, the
// borrow check's for the order within a statement and for operands read
// in place), the plan's own verification of part moves must report each
// as an internal error.
func TestVerificationFindsPartsReadWithinTheirStatement(t *testing.T) {
	const decls = `struct P {
  s: Str,
  t: Str,
}

struct Q {
  p: P,
  xs: [Str],
}

fn mkq() Q {
  Q{p: P{s: "s", t: "t"}, xs: ["q"]}
}

fn take(own xs: [Str]) Int {
  xs.size()
}

fn first(p: &[Str]) &Str {
  &p[0]
}

fn two(a: Str, n: Int) Str {
  "{a}/{n}"
}

fn view(p: &[Str]) &[Str] {
  p
}

fn sz(a: [Str], n: Int) Int {
  a.size() + n
}

`
	hazards := []struct{ name, body string }{
		{"an element read in place as an argument", `fn f() Str {
  let q = mkq()
  two(q.xs[0], take(q.xs))
}`},
		{"an element read in place by an operator", `fn f() Str {
  let q = mkq()
  q.xs[0] + "{take(q.xs)}"
}`},
		{"a borrow of the part read after the move", `fn f() Int {
  let q = mkq()
  let r = first(&q.xs)
  take(q.xs) + r.size()
}`},
		{"a borrow of the part read in place before the move", `fn f() Str {
  let q = mkq()
  let r = first(&q.xs)
  two(r.*, take(q.xs))
}`},
		{"a pattern name for an element of the part", `fn f() Str {
  let q = mkq()
  match q.xs.at(0) {
    v => two(v, take(q.xs)),
    _ => "n",
  }
}`},
		{"a view of the part", `fn f() Str {
  let q = mkq()
  let v = q.xs.slice().expect("s")
  v[0] + "{take(q.xs)}"
}`},
		{"a borrow of the value the part is in", `fn f() Int {
  let q = mkq()
  let r = &q
  take(q.xs) + r.xs.size()
}`},
		{"a closure holding a borrow of the part", `fn f() Int {
  let q = mkq()
  let r = first(&q.xs)
  let g = fn() Int { r.size() }
  take(q.xs) + g()
}`},
		{"a borrow a call returns", `fn f() Str {
  let q = mkq()
  two(first(&q.xs).*, take(q.xs))
}`},
		{"a view a call returns", `fn f() Str {
  let q = mkq()
  view(&q.xs)[0] + "{take(q.xs)}"
}`},
		{"an element of a view a call returns, unwrapped", `fn f() Str {
  let q = mkq()
  two(view(&q.xs).at(0).or("d"), take(q.xs))
}`},
		{"a view a call returns of a borrow", `fn f() Str {
  let q = mkq()
  let r = &q.xs
  two(view(r)[0], take(q.xs))
}`},
		{"a string read through a copy of the pointer", `fn f() Str {
  let q = &mut mkq()
  let c = q
  two(c.xs[0], take(q.xs))
}`},
		{"a list read through a copy of the pointer", `fn f() Int {
  let q = &mut mkq()
  let c = q
  sz(c.xs, take(q.xs))
}`},
		{"a copy of the pointer read after the move", `fn f() Int {
  let q = &mut mkq()
  let c = q
  let n = take(q.xs)
  n + c.xs.size()
}`},
	}
	for _, h := range hazards {
		t.Run(h.name, func(t *testing.T) {
			found := Errors(Check(lowerForTest(t, decls+h.body+"\n"), Options{}))
			for _, d := range found {
				if d.Internal {
					t.Fatalf("with the walk's rules on: internal error %q", d.Message)
				}
			}
			if len(found) > 0 && !strings.Contains(found[0].Message, "borrows") && !strings.Contains(found[0].Message, "reads it in place") {
				t.Fatalf("refused with %q, want a borrow or an operand read in place in the way", found[0].Message)
			}
			skipWithinRule, skipOperandRule = true, true
			defer func() { skipWithinRule, skipOperandRule = false, false }()
			var internal, other []string
			for _, d := range Errors(Check(lowerForTest(t, decls+h.body+"\n"), Options{UncheckedPartReads: true})) {
				// What verifyPartMoves says, and not the borrow check's
				// own verification.
				if d.Internal && (strings.Contains(d.Message, "may have been moved") || strings.Contains(d.Message, "in place before it is moved")) {
					internal = append(internal, d.Message)
				} else {
					other = append(other, d.Message)
				}
			}
			if len(internal) == 0 {
				t.Fatalf("with the rules off: others %q, want the verification of part moves to report it", other)
			}
		})
	}
}
