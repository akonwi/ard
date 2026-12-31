package native

import (
	"fmt"
	"strings"
	"testing"
)

// A closure that captures for writing is a writer in waiting: a read of
// what it captured while it is held is refused, and so is its making while
// a reader is in use; calling it is a change through what it captured. A
// closure that returns a borrow of what it captured lends that to the
// call's result. For four closures (one assigning a `mut` binding it
// captured, one writing through a pointer it captured, one reading a
// binding a later assignment changes, and one returning a borrow of a
// binding it captured, whose result is held across an assignment of that
// binding), held bare, in a Maybe, in a Result's `ok` and `err`, in a
// tuple, in a struct field, a list and a map, and called each way the
// holder allows (directly, after `expect`, after `or`, through a pattern
// name, through an element, by a callee given it), each program is
// refused, or prints what it prints with the collector and frees
// everything.
func TestClosuresInEveryHolder(t *testing.T) {
	type closure struct {
		name, typ, setup, body, before, after, post, show string
		// borrows marks a closure that returns a borrow: R in a call is
		// where its result is bound, and FALLBACK what an arm that calls
		// nothing gives instead.
		borrows bool
	}
	closures := []closure{
		{name: "assigning a captured binding", typ: "fn()", setup: `mut xs = ["a {1}", "b"]`, body: `xs = ["z {2}"]`, before: `let x = xs[0]`, show: `io::print(x)
  io::print(xs[0])`},
		{name: "writing through a captured pointer", typ: "fn()", setup: `let xs: &mut [Str] = &mut ["a {1}", "b"]`, body: `xs[0] = "z {2}"`, before: `let x = xs[0]`, show: `io::print(x)
  io::print(xs[0])`},
		{name: "reading a binding assigned while it is held", typ: "fn()", setup: `mut xs = ["a {1}", "b"]`, body: `io::print(xs[0])`, after: `xs = ["z {2}"]`, show: `io::print(xs[0])`},
		{name: "returning a borrow of a capture held across its assignment", typ: "fn() &Str", setup: `mut s = "a {1}"
  let d = "d {3}"`, body: `&s`, post: `s = "b {2}"`, show: `io::print(r.*)`, borrows: true},
	}
	type holder struct {
		name, decl string
		calls      map[string]string
	}
	holders := []holder{
		{"bare", `let h = F`, map[string]string{
			"directly":    `R h()`,
			"by a callee": `R apply(h)`,
		}},
		{"in a Maybe", `let h: T? = Maybe::new(F)`, map[string]string{
			"after expect":      `R h.expect("f")()`,
			"after or":          `R h.or(DEFAULT)()`,
			"through a pattern": "R match h {\n    g => g(),\n    _ => FALLBACK,\n  }",
			"by a callee":       `R apply(h.expect("f"))`,
		}},
		{"in a Result's ok", `let h: T!Str = Result::ok(F)`, map[string]string{
			"after expect":      `R h.expect("f")()`,
			"after or":          `R h.or(DEFAULT)()`,
			"through a pattern": "R match h {\n    ok(g) => g(),\n    err(e) => ERRFALLBACK,\n  }",
		}},
		{"in a Result's err", `let h: Int!T = Result::err(F)`, map[string]string{
			"through a pattern": "R match h {\n    ok(n) => OKFALLBACK,\n    err(g) => g(),\n  }",
		}},
		{"in a tuple", `let h: (T, Int) = (F, 1)`, map[string]string{
			"through a pattern": "let g, n = h\n  R g()",
		}},
		{"in a struct field", `let h = Holder{f: F}`, map[string]string{
			"through a field": `R h.f()`,
		}},
		{"in a list", `let h = [F]`, map[string]string{
			"through an element":             `R h[0]()`,
			"through an element named first": "let g = h[0]\n  R g()",
		}},
		{"in a map", `let h = ["k": F]`, map[string]string{
			"through an entry": `R h.get("k").expect("f")()`,
		}},
	}
	for _, c := range closures {
		fill := map[string]string{"R ": "", "DEFAULT": "fn() {}", "OKFALLBACK": `io::print("{n}")`, "ERRFALLBACK": "io::print(e)", "FALLBACK": "()"}
		apply := "fn apply(f: fn()) {\n  f()\n}\n"
		if c.borrows {
			fill = map[string]string{"R ": "let r = ", "DEFAULT": "fn() &Str { &d }", "OKFALLBACK": "&d", "ERRFALLBACK": "&d", "FALLBACK": "&d"}
			apply = "fn apply(f: fn() &Str) &Str {\n  f()\n}\n"
		}
		for _, h := range holders {
			for call, code := range h.calls {
				for _, key := range []string{"R ", "DEFAULT", "OKFALLBACK", "ERRFALLBACK", "FALLBACK"} {
					code = strings.ReplaceAll(code, key, fill[key])
				}
				decl := strings.ReplaceAll(h.decl, "T", "("+c.typ+")")
				lines := []string{"  " + c.setup, "  " + strings.ReplaceAll(decl, "F", c.typ+" {\n    "+c.body+"\n  }")}
				for _, line := range []string{c.before, c.after, code, c.post, c.show} {
					if line != "" {
						lines = append(lines, "  "+line)
					}
				}
				program := soundnessPrelude + "struct Holder {\n  f: " + c.typ + ",\n}\n\n" + apply + `
fn main() {
` + strings.Join(lines, "\n") + "\n}\n"
				t.Run(fmt.Sprintf("%s %s %s", c.name, h.name, call), func(t *testing.T) {
					t.Parallel()
					checkRefusedOrSound(t, program, 0)
				})
			}
		}
	}
}

// The reviewer's programs: a closure that assigns a binding it captured,
// put in a Maybe or a Result, held while the binding is read in place.
func TestWrappedClosuresThatWrite(t *testing.T) {
	runRefusedCases(t, []refusedCase{
		{
			name: "in a Maybe, called after expect",
			program: `fn main() {
  mut xs = ["a {1}", "b"]
  let mf: (fn())? = Maybe::new(fn() {
    xs = ["z {2}"]
  })
  let x = xs[0]
  mf.expect("f")()
  io::print(x)
}
`,
			line:    6,
			message: "`xs` is read while `mf` still borrows it for writing",
			stdout:  "a 1\n",
		},
		{
			name: "in a Result, called through a pattern",
			program: `fn main() {
  mut xs = ["a {1}", "b"]
  let r: (fn())!Str = Result::ok(fn() {
    xs = ["r {2}"]
  })
  let x = xs[0]
  match r {
    ok(f) => f(),
    err(e) => io::print(e),
  }
  io::print(x)
}
`,
			line:    6,
			message: "`xs` is read while `r` still borrows it for writing",
			stdout:  "a 1\n",
		},
	})
	runSoundCases(t, []soundCase{
		{
			name: "a closure over a pointer in a Maybe, called after expect",
			program: `fn main() {
  let p: &mut [Str] = &mut ["a {1}", "b"]
  let mf: (fn())? = Maybe::new(fn() {
    p[0] = "z {2}"
  })
  let x = p[0]
  mf.expect("f")()
  io::print(x)
  io::print(p[0])
}
`,
			stdout: "a 1\nz 2\n",
		},
		{
			name: "a named closure over a pointer in a Maybe, called through a pattern",
			program: `fn main() {
  let p: &mut [Str] = &mut ["a {1}", "b"]
  let f = fn() {
    p[0] = "z {2}"
  }
  let mf: (fn())? = Maybe::new(f)
  let x = p[0]
  match mf {
    g => g(),
    _ => (),
  }
  io::print(x)
  io::print(p[0])
}
`,
			stdout: "a 1\nz 2\n",
		},
	})
}
