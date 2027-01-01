package ownership

import (
	"strings"
	"testing"
)

// With the walk's rules for what follows a part's move switched off
// (UncheckedPartReads), each program below reads a moved part, or the
// value it was moved out of, where the collector would show the part: the
// plan's own verification must report each as an internal error. The
// same programs with the rules on are refused, and the plan never made.
func TestVerificationFindsReadsOfMovedParts(t *testing.T) {
	const decls = `struct Inner {
  xs: [Int],
}

struct S {
  n: Int,
  l: [Int],
  i: Inner,
  o: [Str],
}

fn mk() S {
  S{n: 1, l: [1], i: Inner{xs: [2]}, o: ["o"]}
}

fn peek(s: S) Int {
  s.n
}

fn fails(c: Bool) Int!Str {
  match c {
    true => Result::err("no"),
    false => Result::ok(1),
  }
}

fn pa(own a: [Int], b: Int) Int {
  a.size() + b
}

struct P {
  a: [Int],
  b: Int,
}

`
	hazards := []struct{ name, body string }{
		{"the whole value read", `fn f() Int {
  let s = mk()
  let v = s.l
  peek(s) + v.size()
}`},
		{"the part read again", `fn f() Int {
  let s = mk()
  let v = s.l
  s.l.size() + v.size()
}`},
		{"a part inside the moved one read", `fn f() Int {
  let s = mk()
  let v = s.i
  s.i.xs.size() + v.xs.size()
}`},
		{"the part holding a moved one read", `fn f() Int {
  let s = mk()
  let v = s.i.xs
  peek(s) + s.i.xs.size() + v.size()
}`},
		{"moved again in a loop", `fn f() Int {
  let s = mk()
  mut n = 0
  for mut k = 0; k < 2; k =+ 1 {
    let v = s.l
    n =+ v.size()
  }
  n
}`},
		{"read after a branch that moved it", `fn f(c: Bool) Int {
  let s = mk()
  if c {
    let v = s.l
    v.size()
  }
  s.l.size()
}`},
		{"read in a later match arm's path", `fn f(c: Bool) Int {
  let s = mk()
  let n = match c {
    true => {
      let v = s.l
      v.size()
    },
    false => 0,
  }
  n + peek(s)
}`},
		{"read in the right of an `and`", `fn f(c: Bool) Bool {
  let s = mk()
  let v = s.l
  c and s.l.size() > 0
}`},
		{"read in a catch block", `fn f(c: Bool) Int {
  let s = mk()
  let v = s.l
  let n = try fails(c) -> _ {
    s.l.size()
  }
  n + v.size()
}`},
		{"read by an argument evaluated after it", `fn f() Int {
  let s = mk()
  pa(a: s.l, b: s.l.size())
}`},
		{"read by a field of a literal made after it", `fn f() Int {
  let s = mk()
  let p = P{a: s.l, b: s.l.size()}
  p.b
}`},
		{"read by a closure made before", `fn f() Int {
  let s = mk()
  let g = fn() Int { peek(s) }
  let v = s.l
  g() + v.size()
}`},
		{"read by a closure made after", `fn f() Int {
  let s = mk()
  let v = s.l
  let g = fn() Int { peek(s) }
  g() + v.size()
}`},
		{"read by deferred work", `fn f() Int {
  let s = mk()
  defer {
    peek(s)
  }
  let v = s.l
  v.size()
}`},
		{"read by a select arm other than the one that sends it", `fn f() Int {
  let ch = Chan::new<[Int]>()
  let s = mk()
  select {
    ch.send(s.l) => 0,
    _ => s.l.size(),
  }
}`},
		{"read through a box", `fn f() Int {
  let s = &mut mk()
  let v = s.l
  s.n = s.l.size()
  v.size()
}`},
	}
	for _, h := range hazards {
		t.Run(h.name, func(t *testing.T) {
			program := lowerForTest(t, decls+h.body+"\n")
			var internal, other []string
			for _, d := range Errors(Check(program, Options{UncheckedPartReads: true})) {
				if d.Internal {
					internal = append(internal, d.Message)
				} else {
					other = append(other, d.Message)
				}
			}
			// The borrow check may refuse it too, as it does a closure
			// made before that is still in use.
			if len(internal) == 0 {
				t.Fatalf("with the walk's rules off: internal errors %q, others %q; want an internal error", internal, other)
			}
			if !strings.Contains(internal[0], "moved") {
				t.Fatalf("internal error %q does not name the move", internal[0])
			}
			found := Errors(Check(lowerForTest(t, decls+h.body+"\n"), Options{}))
			if len(found) == 0 || found[0].Internal {
				t.Fatalf("with the walk's rules on: %v, want a refusal", found)
			}
		})
	}
}

// An operand that moves a part out of a binding's value takes it: it does
// not read the value in place, and a later operand of the same expression
// may move another part, through a box as out of a binding's own value.
// The operand rule and its verification both let it through.
func TestPartsMovedByEarlierOperandsAreNotReadInPlace(t *testing.T) {
	const decls = `struct Lex {
  toks: [Str],
  errs: [Str],
  n: Int,
}

fn pair(a: [Str], b: [Str]) Int {
  a.size() + b.size()
}

`
	for name, body := range map[string]string{
		"a tuple through a box": `fn f() ([Str], [Str]) {
  let l = &mut Lex{toks: ["a"], errs: ["e"], n: 1}
  (l.toks, l.errs)
}`,
		"a tuple out of a binding": `fn f() ([Str], [Str]) {
  let l = Lex{toks: ["a"], errs: ["e"], n: 1}
  (l.toks, l.errs)
}`,
		"a call's arguments through a box": `fn f() Int {
  let l = &mut Lex{toks: ["a"], errs: ["e"], n: 1}
  let a = l.toks
  pair(a, l.errs)
}`,
	} {
		t.Run(name, func(t *testing.T) {
			if found := Errors(Check(lowerForTest(t, decls+body+"\n"), Options{})); len(found) > 0 {
				t.Fatalf("diagnostics %v, want none", found)
			}
		})
	}
}
