package native

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/ownership"
)

// The item of a `for own` loop owns its value outright, as a binding the
// function declares does: a part can be moved out of it, over a list and
// over a map, and the rest of the item is freed at the end of its pass.
func TestFieldMovesOutOfAForOwnItem(t *testing.T) {
	const decls = `use ard/io

struct Q {
  xs: [Str],
  name: Str,
  n: Int,
}

fn take(own xs: [Str]) Int {
  xs.size()
}

fn peek(q: Q) Int {
  q.n
}

`
	runAgainstCollector(t, decls+`fn over_list() Str {
  let qs = [Q{xs: ["a"], name: "q1", n: 1}, Q{xs: ["b", "c"], name: "q2", n: 2}]
  mut out = ""
  for own q in qs {
    let xs = q.xs
    out = "{out} {q.name}:{take(move xs)}:{q.n}"
  }
  out
}

fn over_map() Str {
  let qs = ["k": Q{xs: ["a", "b", "c"], name: "q3", n: 3}]
  mut out = ""
  for own k, q in qs {
    out = "{out} {k}:{take(q.xs)}:{q.name}"
  }
  out
}

fn main() {
  io::print(over_list())
  io::print(over_map())
}
`)
	program, err := singleOwnerFrontendForTest("main.ard", decls+`fn main() {
  let qs = [Q{xs: ["a"], name: "q1", n: 1}]
  for own q in qs {
    let xs = q.xs
    io::print("{xs.size()} {peek(q)}")
  }
}
`)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	found := ownership.Errors(ownership.Check(program, ownership.Options{Include: FollowsOwnership}))
	if len(found) == 0 || !strings.Contains(found[0].Message, "`q` is used after `q.xs` was moved") {
		t.Fatalf("diagnostics %v, want the whole item read after its part was moved refused", found)
	}
}
