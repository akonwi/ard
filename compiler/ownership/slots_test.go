package ownership

import (
	"strings"
	"testing"
)

// A binding a closure assigns (a capture by slot) outlives the closure's
// call, and may be given whatever the closure can reach. Each program
// below read freed memory at 647b17ec and at 9a00319c, the closure's
// assignment unseen where the binding is read. The rules (slotsKept in the
// closure, assignedBy where it is made) refuse each; the verifier, which
// walks the values assigned instead of the loans held, must find each when
// the rules are off.
func TestBindingsAClosureAssigns(t *testing.T) {
	const decl = `fn first(p: &[Str]) &Str {
  &p[0]
}

fn churn() Int {
  let xs = ["x {3}", "y {4}"]
  xs.size()
}

`
	tests := []struct {
		name, body, want string
	}{
		{"a borrow of a closure's own binding", `fn main() Str {
  let xs = ["c {1}"]
  mut r = first(&xs)
  let g = fn() {
    let loc = ["l {1}"]
    r = first(&loc)
  }
  g()
  r.*
}`, "`r` keeps a borrow of `loc` after the closure returns"},
		{"a borrow of a closure's parameter", `fn main() Str {
  let xs = ["c {1}"]
  mut r = first(&xs)
  let g = fn(p: [Str]) {
    r = first(&p)
  }
  g(["p {1}"])
  r.*
}`, "`r` keeps a borrow of `p` after the closure returns"},
		{"a borrow of a mut module binding", `mut GS: [Str] = ["s {1}"]

fn main() Str {
  let xs = ["c {1}"]
  mut r = first(&xs)
  let g = fn() {
    r = first(&GS)
  }
  g()
  GS = ["q {9}"]
  r.*
}`, "`r` keeps a borrow of `GS` after the closure returns"},
		{"a borrow of a capture the enclosing function then assigns", `fn main() Str {
  let xs = ["c {1}"]
  mut ys = ["e {1}"]
  mut r = first(&xs)
  let g = fn() {
    r = first(&ys)
  }
  g()
  ys = ["q {9}"]
  let n = churn()
  r.*
}`, "`ys` is assigned while `r` still borrows it"},
		{"a closure that borrows a capture, given by a nested closure", `fn main() Str {
  let xs = ["c {1}"]
  mut ys = ["e {1}"]
  mut f = fn() Str { xs[0] }
  let g = fn() {
    let h = fn() {
      f = fn() Str { ys[0] }
    }
    h()
  }
  g()
  ys = ["q {9}"]
  f()
}`, "`ys` is assigned while `f` still borrows it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program := lowerForTest(t, decl+tt.body)
			found := Check(program, Options{})
			if len(found) == 0 || found[0].Message != tt.want || found[0].Internal {
				t.Fatalf("diagnostics %v, want first %q", found, tt.want)
			}
			skipSlotRules = true
			defer func() { skipSlotRules = false }()
			found = Check(lowerForTest(t, decl+tt.body), Options{})
			internal := false
			for _, d := range found {
				internal = internal || d.Internal && strings.Contains(d.Message, "disagrees with itself")
			}
			if !internal {
				t.Fatalf("with the rules off, diagnostics %v, want an internal error", found)
			}
		})
	}
}
