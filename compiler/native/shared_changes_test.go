package native

import (
	"fmt"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/ownership"
)

// `mut row = rows[0]` names the element where `rows` holds it, and no
// change is made through it (TestChangesThroughANameForAnElement). A name
// for a value that copies implicitly takes its own copy where it is bound,
// and one for a value that owns nothing holds its own: a change through
// either is the name's alone, as it is with the collector, where the name
// is a copy. Each program prints what it prints with the collector.
func TestChangesThroughANameThatHoldsItsOwnValue(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "a struct of strings, a field assigned and appended to",
			program: `struct Named {
  name: Str,
  tag: Str,
}

fn main() {
  let ns = [Named{name: "a {1}", tag: "t {1}"}]
  mut n = ns[0]
  n.name = "z {2}"
  n.tag =+ "x"
  io::print("{n.name} {n.tag} {ns[0].name} {ns[0].tag}")
}
`,
			stdout: "z 2 t 1x a 1 t 1\n",
		},
		{
			name: "a Maybe of a string, set and cleared",
			program: `fn main() {
  let ms: [Str?] = [Maybe::new("a {1}"), Maybe::new("c {3}")]
  mut m = ms[0]
  m.set("b {2}")
  mut k = ms[1]
  k.clear()
  io::print("{m.or("")} {ms[0].or("")} {k.or("-")} {ms[1].or("")}")
}
`,
			stdout:         "b 2 a 1 - c 3\n",
			changesInPlace: true,
		},
		{
			// The name's copy outlives the element it was taken from.
			name: "a struct of strings, then the element replaced",
			program: `struct Named {
  name: Str,
}

fn main() {
  mut ns = [Named{name: "a {1}"}]
  mut n = ns[0]
  n.name =+ "y"
  ns[0] = Named{name: "w {4}"}
  io::print("{n.name} {ns[0].name}")
}
`,
			stdout:         "a 1y w 4\n",
			changesInPlace: true,
		},
		{
			name: "a string element of a fixed array",
			program: `fn main() {
  let rows: [[Str; 2]] = [["a {1}", "b"]]
  mut row = rows[0]
  row[0] = "z {2}"
  io::print("{row[0]} {rows[0][0]}")
}
`,
			stdout: "z 2 a 1\n",
		},
		{
			name: "an Int element of a fixed array",
			program: `fn main() {
  let rows: [[Int; 2]] = [[1, 2]]
  mut row = rows[0]
  row[0] = 9
  io::print("{row[0]} {rows[0][0]}")
}
`,
			stdout: "9 1\n",
		},
		{
			// As tools/sha256.ard does.
			name: "an Int element of a field",
			program: `struct State {
  state: [Int],
}

impl State {
  fn mut step() {
    mut a = self.state[0]
    a = a + 1
    self.state[0] = a
  }
}

fn main() {
  mut s = State{state: [1, 2]}
  s.step()
  io::print("{s.state[0]}")
}
`,
			stdout:         "2\n",
			changesInPlace: true,
		},
		{
			// The way to what `mut b = bags[0]; b.n = 5` prints with the
			// collector, which is refused.
			name: "an Int field of a copy",
			program: `struct Bag {
  n: Int,
  items: [Str],
}

fn main() {
  let bags = [Bag{n: 1, items: ["a {1}"]}]
  mut b = bags[0].copy()
  b.n = 5
  io::print("{b.n} {bags[0].n}")
}
`,
			stdout: "5 1\n",
		},
		{
			// The first way out of a refused change: change the element
			// itself, through a pointer to it.
			name: "a pointer to the element, pushed to",
			program: `fn main() {
  mut rows = [[1, 2], [3]]
  let row = &mut rows[0]
  row.push(9)
  io::print("{row.size()} {rows[0].size()}")
}
`,
			stdout:         "3 3\n",
			changesInPlace: true,
		},
		{
			// The other: change a copy of it.
			name: "a copy of the element, pushed to",
			program: `fn main() {
  let rows = [[1, 2], [3]]
  mut row = rows[0].copy()
  row.push(9)
  io::print("{row.size()} {rows[0].size()}")
}
`,
			stdout:         "3 2\n",
			changesInPlace: true,
		},
	})
}

// A change through `mut row = rows[0]` is refused. Each that frees or
// moves the storage the element still points at built before eb340b10,
// and freed the element's storage twice; each inside it built at
// eb340b10, and changed the element.
func TestChangesThroughANameForAnElementThatFree(t *testing.T) {
	const bag = `struct Bag {
  n: Int,
  items: [Int],
  inner: Inner,
}

struct Inner {
  items: [Int],
}

`
	offset := strings.Count(bag, "\n")
	tests := []struct {
		name, program, want string
	}{
		{"push", `fn main() {
  let rows = [[1, 2], [3]]
  mut row = rows[0]
  row.push(9)
  io::print("{row.size()} {rows[0].size()}")
}
`, "4: `row` reads an element of `rows` in place, not a copy of it, so it cannot be changed with `push`"},
		{"a field assigned", `fn main() {
  let bags = [Bag{n: 1, items: [1], inner: Inner{items: [2]}}]
  mut b = bags[0]
  b.items = [5, 6, 7]
  io::print("{b.items.size()} {bags[0].items.size()}")
}
`, "4: `b` reads an element of `bags` in place, not a copy of it, so it cannot be changed by assigning `b.items`"},
		{"push on a nested field", `fn main() {
  let bags = [Bag{n: 1, items: [1], inner: Inner{items: [2]}}]
  mut b = bags[0]
  b.inner.items.push(7)
  io::print("{bags[0].inner.items.size()}")
}
`, "4: `b` reads an element of `bags` in place, not a copy of it, so it cannot be changed with `push`"},
		{"a Maybe's set", `fn main() {
  let ms: [[Int]?] = [Maybe::new([1])]
  mut m = ms[0]
  m.set([2, 3])
  io::print("{ms[0].or([]).size()}")
}
`, "4: `m` reads an element of `ms` in place, not a copy of it, so it cannot be changed with `set`"},
		{"set", `fn main() {
  let rows = [["a {1}", "b"], ["c"]]
  mut row = rows[0]
  row.set(0, "new {1}")
  io::print("{rows[0][0]}")
}
`, "4: `row` reads an element of `rows` in place, not a copy of it, so it cannot be changed with `set`"},
		{"push on an element of it", `fn main() {
  let rows = [[[1], [2]], [[3]]]
  mut row = rows[0]
  row[0].push(9)
  io::print("{rows[0][0].size()}")
}
`, "4: `row` reads an element of `rows` in place, not a copy of it, so it cannot be changed with `push`"},
		{"an Int field", `fn main() {
  let bags = [Bag{n: 1, items: [1], inner: Inner{items: [2]}}]
  mut b = bags[0]
  b.n = 5
  io::print("{b.n} {bags[0].n}")
}
`, "4: `b` reads an element of `bags` in place, not a copy of it, so it cannot be changed by assigning `b.n`"},
		{"a map's set", `fn main() {
  let ms = [["a": [1]]]
  mut m = ms[0]
  m.set("b", [4])
  io::print("{ms[0].size()}")
}
`, "4: `m` reads an element of `ms` in place, not a copy of it, so it cannot be changed with `set`"},
		{"through a pointer to the list", `fn add(rows: &mut [[Int]]) {
  mut row = rows[0]
  row.push(9)
}

fn main() {
  mut rows = [[1, 2], [3]]
  add(&mut rows)
  io::print("{rows[0].size()}")
}
`, "3: `row` reads an element of `rows` in place, not a copy of it, so it cannot be changed with `push`"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program, err := singleOwnerFrontendForTest("main.ard", "use ard/io\n\n"+bag+tt.program)
			if err != nil {
				t.Fatalf("frontend: %v", err)
			}
			var got []string
			for _, d := range ownership.Check(program, ownership.Options{Include: FollowsOwnership}) {
				got = append(got, fmt.Sprintf("%d: %s", int(d.Pos.Line)-offset-2, d.Message))
			}
			if len(got) == 0 || got[0] != tt.want {
				t.Fatalf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(got, "\n  "), tt.want)
			}
		})
	}
}
