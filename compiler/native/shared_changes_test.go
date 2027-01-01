package native

import (
	"fmt"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/ownership"
)

// `mut row = rows[0]` names the element where `rows` holds it: `row` is a
// copy of the element's descriptor, sharing the storage it points at. A
// change through `row` that writes inside that storage is seen through
// `rows` too, as it is through a pointer to the element with the collector,
// and the element's old values are freed once. Each program prints what
// the same change made through `&mut rows[0]` prints with the collector.
func TestChangesInsideTheStorageANameForAnElementShares(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "set, swap, sort and an element assigned, of strings",
			program: `fn main() {
  let rows = [["a {1}", "b"], ["c"]]
  mut row = rows[0]
  row.set(0, "new {1}")
  row.swap(0, 1)
  row.sort(fn(a: Str, b: Str) Bool { a < b })
  row[1] = "z {3}"
  io::print("{row[0]} {row[1]} {rows[0][0]} {rows[0][1]}")
}
`,
			stdout:         "b z 3 b z 3\n",
			changesInPlace: true,
		},
		{
			name: "set of a list of lists",
			program: `fn main() {
  let rows = [[["a {1}"], ["b"]]]
  mut row = rows[0]
  row.set(0, ["new {1}"])
  io::print("{row[0][0]} {rows[0][0][0]}")
}
`,
			stdout:         "new 1 new 1\n",
			changesInPlace: true,
		},
		{
			name: "push on an element of it",
			program: `fn main() {
  let rows = [[[1], [2]], [[3]]]
  mut row = rows[0]
  for i in 0..20 {
    row[0].push(i)
  }
  io::print("{row[0].size()} {rows[0][0].size()}")
}
`,
			stdout:         "22 22\n",
			changesInPlace: true,
		},
		{
			name: "an element of a field",
			program: `struct Bag {
  n: Int,
  items: [Str],
}

fn main() {
  let bags = [Bag{n: 1, items: ["a {1}"]}]
  mut b = bags[0]
  b.items[0] = "z {2}"
  io::print("{b.items[0]} {bags[0].items[0]}")
}
`,
			stdout:         "z 2 z 2\n",
			changesInPlace: true,
		},
		{
			// The map's descriptor points at a table that keeps its
			// entries, and rebuilds them inside it as it grows.
			name: "a map's set, past a rebuild, and delete",
			program: `fn main() {
  let ms = [["a": ["x {1}"], "c": ["y"]]]
  mut m = ms[0]
  m.set("a", ["w {2}"])
  for i in 0..40 {
    m.set("k{i}", ["v {i}"])
  }
  m.delete("c")
  io::print("{m.size()} {ms[0].size()} {ms[0].get("a").or([]).at(0).or("")}")
}
`,
			stdout:         "42 42 w 2\n",
			changesInPlace: true,
		},
		{
			// The field is in the name's copy, and owns nothing: the
			// element keeps its own, as a copy of it would with the
			// collector.
			name: "an Int field",
			program: `struct Bag {
  n: Int,
  items: [Str],
}

fn main() {
  let bags = [Bag{n: 1, items: ["a {1}"]}]
  mut b = bags[0]
  b.n = 5
  io::print("{b.n} {bags[0].n}")
}
`,
			stdout: "5 1\n",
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

// A change through `mut row = rows[0]` that frees or moves the storage the
// element still points at, or overwrites a value in the name's copy that
// owns storage, is refused. Each of these built, and freed the element's
// storage twice.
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
`, "4: `row` reads an element of `rows` in place, not a copy of it: `push` through it would free storage the element still holds"},
		{"a field assigned", `fn main() {
  let bags = [Bag{n: 1, items: [1], inner: Inner{items: [2]}}]
  mut b = bags[0]
  b.items = [5, 6, 7]
  io::print("{b.items.size()} {bags[0].items.size()}")
}
`, "4: `b` reads an element of `bags` in place, not a copy of it: assigning `b.items` through it would free storage the element still holds"},
		{"push on a nested field", `fn main() {
  let bags = [Bag{n: 1, items: [1], inner: Inner{items: [2]}}]
  mut b = bags[0]
  b.inner.items.push(7)
  io::print("{bags[0].inner.items.size()}")
}
`, "4: `b` reads an element of `bags` in place, not a copy of it: `push` through it would free storage the element still holds"},
		{"a Maybe's set", `fn main() {
  let ms: [[Int]?] = [Maybe::new([1])]
  mut m = ms[0]
  m.set([2, 3])
  io::print("{ms[0].or([]).size()}")
}
`, "4: `m` reads an element of `ms` in place, not a copy of it: `set` through it would free storage the element still holds"},
		{"a string element of a fixed array", `fn main() {
  let rows: [[Str; 2]] = [["a {1}", "b"]]
  mut row = rows[0]
  row[0] = "z {2}"
  io::print("{rows[0][0]}")
}
`, "4: `row` reads an element of `rows` in place, not a copy of it: assigning `row[..]` through it would free storage the element still holds"},
		{"through a pointer to the list", `fn add(rows: &mut [[Int]]) {
  mut row = rows[0]
  row.push(9)
}

fn main() {
  mut rows = [[1, 2], [3]]
  add(&mut rows)
  io::print("{rows[0].size()}")
}
`, "3: `row` reads an element of `rows` in place, not a copy of it: `push` through it would free storage the element still holds"},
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
