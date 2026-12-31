package ownership

import (
	"fmt"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/air"
	"github.com/akonwi/ard/compiler/checker"
	"github.com/akonwi/ard/compiler/native"
	"github.com/akonwi/ard/compiler/parse"
)

// nativeLowerForTest checks src as a native program, built with the
// collector or, when singleOwner is set, without it.
func nativeLowerForTest(t *testing.T, src string, singleOwner bool) *air.Program {
	t.Helper()
	res := parse.Parse([]byte(src), "main.ard")
	if len(res.Errors) > 0 {
		t.Fatalf("parse: %v", res.Errors[0])
	}
	c := checker.New("main.ard", res.Program, nil, checker.CheckOptions{GoResolver: native.NewHostResolver(), TargetModules: native.Modules(), SingleOwnerValues: singleOwner})
	c.Check()
	if c.HasErrors() {
		t.Fatalf("check: %v", c.Diagnostics()[0])
	}
	program, err := air.Lower(c.Module())
	if err != nil {
		t.Fatalf("lower: %v", err)
	}
	return program
}

func fiberLines(found []Diagnostic) []string {
	var lines []string
	for _, d := range found {
		line := fmt.Sprintf("%d: %s", d.Pos.Line, d.Message)
		if !d.Warning {
			line = "error " + line
		}
		if d.Related.Line > 0 {
			line += fmt.Sprintf(" [%d: %s]", d.Related.Line, d.RelatedNote)
		}
		lines = append(lines, line)
	}
	return lines
}

// A native program built with the collector gets the warning about a `mut`
// module binding code a fiber runs uses, as one without it does: the two
// fibers race either way. It gets nothing else the ownership rules say.
func TestFiberWarnings(t *testing.T) {
	const decl = `use ard/async
use ard/io

mut G: [Str] = ["g {1}", "h"]

fn reset() {
  G = ["r {2}"]
}

`
	tests := []struct {
		name, program string
		want          []string
	}{
		{
			name: "assigned by the closure a fiber runs",
			program: decl + `fn main() {
  async::start(fn() {
    G = ["r {3}"]
  })
  io::print(G[0])
}
`,
			want: []string{"12: `G` is a `mut` module binding, and code a fiber runs assigns it [11: a fiber that can reach this starts here]"},
		},
		{
			name: "assigned by a function the fiber calls",
			program: decl + `fn main() {
  async::start(fn() {
    reset()
  })
  io::print(G[0])
}
`,
			want: []string{"7: `G` is a `mut` module binding, and code a fiber runs assigns it [11: a fiber that can reach this starts here]"},
		},
		{
			name: "read by an export C may call from a thread",
			program: decl + `#export
fn poke() {
  io::print(G[0])
}

fn main() {
  reset()
}
`,
			want: []string{"12: `G` is a `mut` module binding, and code a fiber runs reads it (C may call `poke`, which reaches it, from a thread of its own)"},
		},
		{
			name: "used by main alone",
			program: decl + `fn main() {
  reset()
  io::print(G[0])
}
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := fiberLines(FiberWarnings(nativeLowerForTest(t, tt.program, false), Options{Include: native.FollowsOwnership}))
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Fatalf("with the collector:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(tt.want, "\n  "))
			}
			// The same warnings the whole check gives without it.
			without := fiberLines(Check(nativeLowerForTest(t, tt.program, true), Options{Include: native.FollowsOwnership}))
			if strings.Join(without, "\n") != strings.Join(tt.want, "\n") {
				t.Fatalf("without the collector:\n  %s\nwant:\n  %s", strings.Join(without, "\n  "), strings.Join(tt.want, "\n  "))
			}
		})
	}
}

// What would break the rules without the collector is not reported with
// it: only the fiber warning is computed.
func TestFiberWarningsGiveNothingElse(t *testing.T) {
	const program = `use ard/async
use ard/io

struct Bag {
  items: [Int],
}

fn items(bag: Bag) &[Int] {
  &bag.items
}

fn keep(own xs: [Int]) Int {
  xs.size()
}

fn main() {
  let xs = [1, 2]
  io::print("{keep(move xs)}")
  io::print("{xs.size()}")
  async::start(fn() {
    io::print("{items(Bag{items: [1]}).size()}")
  })
}
`
	if errors := Errors(Check(nativeLowerForTest(t, program, true), Options{Include: native.FollowsOwnership})); len(errors) == 0 {
		t.Fatal("want the program to break the rules without the collector")
	}
	if got := FiberWarnings(nativeLowerForTest(t, program, false), Options{Include: native.FollowsOwnership}); len(got) != 0 {
		t.Fatalf("with the collector: %v", fiberLines(got))
	}
}

// With the collector a fiber may hold a borrow of a `mut` module binding,
// and reaches the binding through it: a read or a write through the borrow
// races with main's use of the binding, so it is warned about as a use by
// name is. A borrow of a binding the fiber owns, or of a module binding
// that is not `mut`, is not.
func TestFiberWarningsFollowBorrows(t *testing.T) {
	const decl = `use ard/async
use ard/io

mut G: [Str] = ["g {1}", "h"]

let H: [Str] = ["h {1}"]

struct Holder {
  p: &mut [Str],
}

fn poke(q: &mut [Str]) {
  q.* = ["q {2}"]
}

fn spawn(q: &mut [Str]) {
  async::start(fn() {
    q.* = ["spawn {2}"]
  })
}

`
	tests := []struct {
		name, program string
		want          []string
	}{
		{
			name: "written through a borrow the fiber captures",
			program: decl + `fn main() {
  let p = &mut G
  async::start(fn() {
    p.* = ["ptr {1}"]
  })
  io::print(G[0])
}
`,
			want: []string{"25: `G` is a `mut` module binding, and code a fiber runs reaches it through the borrow `p` [24: a fiber that can reach this starts here]"},
		},
		{
			name: "rebound in the fiber",
			program: decl + `fn main() {
  let p = &mut G
  async::start(fn() {
    let q = p
    q.* = ["ptr2 {1}"]
  })
  io::print(G[0])
}
`,
			// Where the borrow comes in, not again for each name it is
			// given.
			want: []string{"25: `G` is a `mut` module binding, and code a fiber runs reaches it through the borrow `p` [24: a fiber that can reach this starts here]"},
		},
		{
			name: "read through a borrow the fiber captures",
			program: decl + `fn main() {
  let p = &G
  async::start(fn() {
    io::print(p.*[0])
  })
  G = ["main {1}"]
}
`,
			want: []string{"25: `G` is a `mut` module binding, and code a fiber runs reaches it through the borrow `p` [24: a fiber that can reach this starts here]"},
		},
		{
			name: "held by a struct the fiber captures",
			program: decl + `fn main() {
  let h = Holder{p: &mut G}
  async::start(fn() {
    h.p.* = ["held {1}"]
  })
  io::print(G[0])
}
`,
			want: []string{"25: `G` is a `mut` module binding, and code a fiber runs reaches it through the borrow `h` [24: a fiber that can reach this starts here]"},
		},
		{
			name: "held by a Maybe the fiber captures",
			program: decl + `fn main() {
  let m: (&mut [Str])? = Maybe::new(&mut G)
  async::start(fn() {
    m.expect("p").* = ["maybe {1}"]
  })
  io::print(G[0])
}
`,
			want: []string{"25: `G` is a `mut` module binding, and code a fiber runs reaches it through the borrow `m` [24: a fiber that can reach this starts here]"},
		},
		{
			name: "given to a function the fiber calls",
			program: decl + `fn main() {
  let p = &mut G
  async::start(fn() {
    poke(p)
  })
  io::print(G[0])
}
`,
			want: []string{
				"13: `G` is a `mut` module binding, and code a fiber runs reaches it through the borrow `q` [24: a fiber that can reach this starts here]",
				"25: `G` is a `mut` module binding, and code a fiber runs reaches it through the borrow `p` [24: a fiber that can reach this starts here]",
			},
		},
		{
			name: "given to a helper that starts a fiber with it",
			program: decl + `fn main() {
  spawn(&mut G)
  io::print(G[0])
}
`,
			want: []string{"18: `G` is a `mut` module binding, and code a fiber runs reaches it through the borrow `q` [17: a fiber that can reach this starts here]"},
		},
		{
			name: "a borrow the fiber makes, warned about where it is made",
			program: decl + `fn main() {
  async::start(fn() {
    let p = &mut G
    p.push("push {1}")
  })
}
`,
			want: []string{"24: `G` is a `mut` module binding, and code a fiber runs reads it [23: a fiber that can reach this starts here]"},
		},
		{
			name: "a borrow of a binding the fiber owns",
			program: decl + `fn main() {
  mut xs = ["x {1}"]
  let p = &mut xs
  async::start(fn() {
    p.* = ["local {1}"]
  })
}
`,
		},
		{
			name: "a borrow of a module binding that is not mut",
			program: decl + `fn main() {
  let p = &H
  async::start(fn() {
    io::print(p.*[0])
  })
}
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := fiberLines(FiberWarnings(nativeLowerForTest(t, tt.program, false), Options{Include: native.FollowsOwnership}))
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Fatalf("with the collector:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(tt.want, "\n  "))
			}
		})
	}
}
