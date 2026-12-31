package native

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/ownership"
)

// Two kinds of binding hold a loan of a pointer's target. A copy of the
// pointer, in a name or inside a Maybe, a tuple, a struct or a list,
// points at the same cell, and a write through another copy leaves it
// pointing there. A reader of the storage, a name for a part, a loop, a
// slice, a pattern name over a part, is what such a write can free. Each
// cell says what is expected of the receive: accepted, copied (the reader
// is an implicit copy), or refused.
func TestCopiesOfAPointerAndReadersOfItsStorage(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "a pattern over a Maybe of the pointer, written twice",
			program: `fn main() {
  let p: &mut [Str] = &mut ["a {1}"]
  let mp: (&mut [Str])? = Maybe::new(p)
  match mp {
    w => w.push("w {1}"),
    _ => (),
  }
  match mp {
    w => w.push("w {2}"),
    _ => (),
  }
  io::print("{p.size()}")
}
`,
			stdout: "3\n",
		},
		{
			name: "a pattern over a Maybe of the pointer, in a loop",
			program: `fn main() {
  let p: &mut [Str] = &mut ["a {1}"]
  let mp: (&mut [Str])? = Maybe::new(p)
  for i in [1, 2] {
    match mp {
      w => w.push("w {i}"),
      _ => (),
    }
  }
  io::print("{p.size()} {p[2]}")
}
`,
			stdout: "3 w 2\n",
		},
		{
			name: "a copy in a Maybe written while a name reads a part: copied",
			program: `fn main() {
  let p: &mut [Str] = &mut ["a {1}"]
  let mp: (&mut [Str])? = Maybe::new(p)
  let x = p[0]
  match mp {
    w => {
      w[0] = "w {1}"
    },
    _ => (),
  }
  io::print(x)
  io::print(p[0])
}
`,
			stdout: "a 1\nw 1\n",
		},
	})
}

// Writes through a pointer and through a copy of it, interleaved in one
// loop, are refused (as at 647b17ec), with help that does not send the
// change to a copy.
func TestInterleavedWritesThroughCopiesOfAPointer(t *testing.T) {
	program, err := singleOwnerFrontendForTest("main.ard", soundnessPrelude+`fn main() {
  let p: &mut [Str] = &mut ["a {1}"]
  let q = p
  for i in [1, 2] {
    p.push("p {i}")
    q.push("q {i}")
  }
  io::print("{p.size()}")
}
`)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	found := ownership.Check(program, ownership.Options{Include: FollowsOwnership})
	if len(found) == 0 {
		t.Fatal("not refused")
	}
	if want := "`p` is changed while `q` still borrows it"; found[0].Message != want {
		t.Errorf("message = %q, want %q", found[0].Message, want)
	}
	if strings.Contains(found[0].Help, "copy") {
		t.Errorf("help = %q, which sends the change to a copy", found[0].Help)
	}
}

// A match subject reads what it names where it lies, as a `let` does: it
// is a read against a borrow for writing, and a pattern name over it is a
// reader that a write through a copy of a pointer to it can free.
func TestMatchSubjectsAreReads(t *testing.T) {
	runRefusedCases(t, []refusedCase{
		{
			name: "a binding read by a subject while a pointer to it can be written through",
			program: `fn main() {
  mut xs = ["a {1}", "b"]
  let pm = &mut xs
  match xs.at(0) {
    n => {
      pm.* = ["pm {2}"]
      io::print(n)
    },
    _ => (),
  }
}
`,
			line:    4,
			message: "`xs` is read while `pm` still borrows it for writing",
			stdout:  "a 1\n",
		},
		{
			name: "a module binding read by a subject while a pointer to it can be written through",
			program: `mut G: [Str] = ["a {1}", "b"]

fn main() {
  let pm = &mut G
  match G.at(0) {
    n => {
      pm.* = ["pm {2}"]
      io::print(n)
    },
    _ => (),
  }
}
`,
			line:    5,
			message: "`G` is read while `pm` still borrows it for writing",
			stdout:  "a 1\n",
		},
	})
	for _, program := range []string{
		// The pattern name is bound, then the pointer taken, then written.
		`fn main() {
  mut xs = ["a {1}", "b"]
  match xs.at(0) {
    n => {
      let pm = &mut xs
      pm.* = ["pm {2}"]
      io::print(n)
    },
    _ => (),
  }
}
`,
		`mut G: [Str] = ["a {1}", "b"]

fn main() {
  match G.at(0) {
    n => {
      let pm = &mut G
      pm.* = ["pm {2}"]
      io::print(n)
    },
    _ => (),
  }
}
`,
		// A pattern at depth.
		`fn main() {
  mut xs = [["a {1}"], ["b"]]
  match xs.at(0) {
    row => {
      match row.at(0) {
        n => {
          let pm = &mut xs
          pm.* = [["pm {2}"]]
          io::print(n)
        },
        _ => (),
      }
    },
    _ => (),
  }
}
`,
	} {
		t.Run("", func(t *testing.T) {
			t.Parallel()
			// What G holds, in a program that has it: its list and the
			// string written through pm.
			live := 0
			if strings.Contains(program, "mut G") {
				live = 2
			}
			checkRefusedOrSound(t, soundnessPrelude+program, live)
		})
	}
}

// A module binding is lent to a call only by an argument that is a
// pointer to it or to part of it. A name that reads it in place and is
// captured by, or passed to, a call that may assign it is a reader: it is
// copied when it copies implicitly, and refused when it owns storage.
func TestReadersOfAModuleBindingACallMayAssign(t *testing.T) {
	const decl = `mut G: [Str] = ["g {1}", "h"]

fn reset() {
  G = ["r {2}"]
}

fn apply(f: fn()) {
  f()
}

`
	runModuleCases(t, []soundCase{
		{
			name: "a closure over a name for a part, given to a helper",
			program: decl + `fn main() {
  let x = G[0]
  apply(fn() {
    io::print(x)
  })
  reset()
  io::print(G[0])
}
`,
			stdout: "g 1\nr 2\n",
		},
		{
			name: "a closure that reads the binding itself",
			program: decl + `fn main() {
  apply(fn() {
    io::print(G[0])
  })
  reset()
  apply(fn() {
    io::print(G[0])
  })
}
`,
			stdout: "g 1\nr 2\n",
		},
		{
			name: "a local closure over a pattern name, called directly",
			program: decl + `fn main() {
  match G.at(0) {
    s => {
      let c = fn() {
        io::print(s)
      }
      reset()
      c()
    },
    _ => (),
  }
}
`,
			stdout: "g 1\n",
		},
		// G's list and the one string it holds that is not a constant.
	}, 2)
	runModuleCases(t, []soundCase{
		{
			name: "a local closure that assigns nothing, called while a name owns a part",
			program: `mut G: [[Str]] = [["g {1}"], ["h"]]

fn reset() {
  G = [["r {2}"]]
}

fn main() {
  let x = G[0]
  let c = fn() {
    io::print("c")
  }
  c()
  io::print(x[0])
  reset()
}
`,
			stdout: "c\ng 1\n",
		},
		{
			name: "a list of lists, the help followed",
			program: `mut G: [[Str]] = [["g {1}"], ["h"]]

fn reset() {
  G = [["r {2}"]]
}

fn apply(f: fn()) {
  f()
}

fn main() {
  let x = G[0].copy()
  apply(fn() {
    io::print(x[0])
  })
  reset()
  io::print(x[0])
}
`,
			stdout: "g 1\ng 1\n",
		},
		// G's list, the list in it, and that list's string.
	}, 3)
	runRefusedCases(t, []refusedCase{
		{
			name: "a list of lists, a closure over a name for an element",
			program: `mut G: [[Str]] = [["g {1}"], ["h"]]

fn reset() {
  G = [["r {2}"]]
}

fn apply(f: fn()) {
  f()
}

fn main() {
  let x = G[0]
  apply(fn() {
    io::print(x[0])
  })
  reset()
  io::print(x[0])
}
`,
			line:    13,
			message: "`G` is changed by the call while `x` still borrows it",
			stdout:  "g 1\ng 1\n",
		},
		{
			name: "a local closure that assigns, called while a name owns a part",
			program: `mut G: [[Str]] = [["g {1}"], ["h"]]

fn reset() {
  G = [["r {2}"]]
}

fn main() {
  let x = G[0]
  let c = fn() {
    reset()
  }
  c()
  io::print(x[0])
}
`,
			line:    12,
			message: "`G` is changed by the call while `x` still borrows it",
			stdout:  "g 1\n",
		},
		{
			name: "a pointer to the binding lent to a call that assigns it",
			program: decl + `fn log(xs: &[Str]) {
  io::print(xs[0])
  reset()
}

fn main() {
  log(&G)
}
`,
			line:    17,
			message: "`G` is lent to a call that may assign it",
			stdout:  "g 1\n",
		},
		{
			name: "a pointer for writing to the binding lent to a call that assigns it",
			program: decl + `fn f(p: &mut [Str]) {
  p.push("x")
  reset()
}

fn main() {
  f(&mut G)
  io::print(G[0])
}
`,
			line:    17,
			message: "`G` is lent to a call that may assign it",
			stdout:  "r 2\n",
		},
	})
}
