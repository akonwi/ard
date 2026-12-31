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
