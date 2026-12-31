package native

import (
	"fmt"
	"strings"
	"testing"
)

// A closure that captures for writing is a writer in waiting: a read of
// what it captured while it is held is refused, and so is its making while
// a reader is in use; calling it is a change through what it captured.
// For three closures (one assigning a `mut` binding it captured, one
// writing through a pointer it captured, one reading a binding a later
// assignment changes), held bare, in a Maybe, in a Result's `ok` and
// `err`, in a tuple, in a struct field, a list and a map, and called each
// way the holder allows (directly, after `expect`, after `or`, through a
// pattern name, through an element, by a callee given it), each program
// is refused, or prints what it prints with the collector and frees
// everything.
func TestClosuresInEveryHolder(t *testing.T) {
	type closure struct{ name, setup, body, before, after, show string }
	closures := []closure{
		{"assigning a captured binding", `mut xs = ["a {1}", "b"]`, `xs = ["z {2}"]`, `let x = xs[0]`, ``, `io::print(x)
  io::print(xs[0])`},
		{"writing through a captured pointer", `let xs: &mut [Str] = &mut ["a {1}", "b"]`, `xs[0] = "z {2}"`, `let x = xs[0]`, ``, `io::print(x)
  io::print(xs[0])`},
		{"reading a binding assigned while it is held", `mut xs = ["a {1}", "b"]`, `io::print(xs[0])`, ``, `xs = ["z {2}"]`, `io::print(xs[0])`},
	}
	type holder struct {
		name, decl string
		calls      map[string]string
	}
	holders := []holder{
		{"bare", `let h = F`, map[string]string{
			"directly":    `h()`,
			"by a callee": `apply(h)`,
		}},
		{"in a Maybe", `let h: (fn())? = Maybe::new(F)`, map[string]string{
			"after expect":      `h.expect("f")()`,
			"after or":          `h.or(fn() {})()`,
			"through a pattern": "match h {\n    g => g(),\n    _ => (),\n  }",
			"by a callee":       `apply(h.expect("f"))`,
		}},
		{"in a Result's ok", `let h: (fn())!Str = Result::ok(F)`, map[string]string{
			"after expect":      `h.expect("f")()`,
			"after or":          `h.or(fn() {})()`,
			"through a pattern": "match h {\n    ok(g) => g(),\n    err(e) => io::print(e),\n  }",
		}},
		{"in a Result's err", `let h: Int!(fn()) = Result::err(F)`, map[string]string{
			"through a pattern": "match h {\n    ok(n) => io::print(\"{n}\"),\n    err(g) => g(),\n  }",
		}},
		{"in a tuple", `let h: (fn(), Int) = (F, 1)`, map[string]string{
			"through a pattern": "let g, n = h\n  g()",
		}},
		{"in a struct field", `let h = Holder{f: F}`, map[string]string{
			"through a field": `h.f()`,
		}},
		{"in a list", `let h = [F]`, map[string]string{
			"through an element": `h[0]()`,
		}},
		{"in a map", `let h = ["k": F]`, map[string]string{
			"through an entry": `h.get("k").expect("f")()`,
		}},
	}
	for _, c := range closures {
		for _, h := range holders {
			for call, code := range h.calls {
				lines := []string{"  " + c.setup, "  " + strings.ReplaceAll(h.decl, "F", "fn() {\n    "+c.body+"\n  }")}
				if c.before != "" {
					lines = append(lines, "  "+c.before)
				}
				if c.after != "" {
					lines = append(lines, "  "+c.after)
				}
				lines = append(lines, "  "+code, "  "+c.show)
				program := soundnessPrelude + `struct Holder {
  f: fn(),
}

fn apply(f: fn()) {
  f()
}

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
