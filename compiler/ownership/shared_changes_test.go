package ownership

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/air"
)

const sharedChangeDecls = `struct Bag {
  n: Int,
  items: [Int],
  inner: Inner,
}

struct Inner {
  items: [Int],
}

struct Named {
  name: Str,
}

`

// `mut row = rows[0]` names the element where `rows` holds it: `row` holds
// a copy of the element's descriptor, and the storage it points at is the
// element's. A change through `row` that frees, replaces or reallocates
// that storage, or overwrites a value in the copy that owns storage,
// leaves the element pointing at what was freed, and both free it: it is
// refused where it is made. A change that writes only inside the storage
// the descriptor points at, or overwrites a value that owns nothing, is
// what the collection sees too, and is accepted. Before, `row.push(9)`
// built, and the program freed the element's storage twice.
func TestChangesThroughANameForAnElement(t *testing.T) {
	const mutRows = "bind `&mut rows[0]` to change the element itself, or `rows[0].copy()` to change a separate value"
	const letRows = "declare `rows` with `mut` and bind `&mut rows[0]` to change the element itself, or bind `rows[0].copy()` to change a separate value"
	const letBags = "declare `bags` with `mut` and bind `&mut bags[0]` to change the element itself, or bind `bags[0].copy()` to change a separate value"
	tests := []struct {
		name, body string
		want, help string
	}{
		{"push", `fn main() {
  let rows = [[1, 2], [3]]
  mut row = rows[0]
  row.push(9)
}`, "4: `row` reads an element of `rows` in place, not a copy of it: `push` through it would free storage the element still holds", letRows},
		{"push, rows mut", `fn main() {
  mut rows = [[1, 2], [3]]
  mut row = rows[0]
  row.push(9)
  rows.push([4])
}`, "4: `row` reads an element of `rows` in place, not a copy of it: `push` through it would free storage the element still holds", mutRows},
		{"prepend", `fn main() {
  let rows = [[1, 2], [3]]
  mut row = rows[0]
  row.prepend(9)
}`, "4: `row` reads an element of `rows` in place, not a copy of it: `prepend` through it would free storage the element still holds", letRows},
		{"pop", `fn main() {
  let rows = [[[1], [2]], [[3]]]
  mut row = rows[0]
  let last = row.pop()
}`, "4: `row` reads an element of `rows` in place, not a copy of it: `pop` through it would free storage the element still holds", letRows},
		{"truncate", `fn main() {
  let rows = [["a {1}", "b {2}"], ["c"]]
  mut row = rows[0]
  row.truncate(1)
}`, "4: `row` reads an element of `rows` in place, not a copy of it: `truncate` through it would free storage the element still holds", letRows},
		{"append", `fn main() {
  let rows = [[1, 2], [3]]
  mut row = rows[0]
  row.append([4, 5])
}`, "4: `row` reads an element of `rows` in place, not a copy of it: `append` through it would free storage the element still holds", letRows},
		{"reserve", `fn main() {
  let rows = [[1, 2], [3]]
  mut row = rows[0]
  row.reserve(64)
}`, "4: `row` reads an element of `rows` in place, not a copy of it: `reserve` through it would free storage the element still holds", letRows},
		{"a Maybe's set", `fn main() {
  let ms: [[Int]?] = [Maybe::new([1])]
  mut m = ms[0]
  m.set([2, 3])
}`, "4: `m` reads an element of `ms` in place, not a copy of it: `set` through it would free storage the element still holds",
			"declare `ms` with `mut` and bind `&mut ms[0]` to change the element itself, or bind `ms[0].copy()` to change a separate value"},
		{"a Maybe's clear", `fn main() {
  let ms: [[Int]?] = [Maybe::new([1])]
  mut m = ms[0]
  m.clear()
}`, "4: `m` reads an element of `ms` in place, not a copy of it: `clear` through it would free storage the element still holds",
			"declare `ms` with `mut` and bind `&mut ms[0]` to change the element itself, or bind `ms[0].copy()` to change a separate value"},
		{"a field that owns storage, assigned", `fn main() {
  let bags = [Bag{n: 1, items: [1], inner: Inner{items: [2]}}]
  mut b = bags[0]
  b.items = [5, 6]
}`, "4: `b` reads an element of `bags` in place, not a copy of it: assigning `b.items` through it would free storage the element still holds", letBags},
		{"a Str field, appended to", `fn main() {
  let ns = [Named{name: "a {1}"}]
  mut n = ns[0]
  n.name =+ "x"
}`, "4: `n` reads an element of `ns` in place, not a copy of it: assigning `n.name` through it would free storage the element still holds",
			"declare `ns` with `mut` and bind `&mut ns[0]` to change the element itself, or bind `ns[0].copy()` to change a separate value"},
		{"push on a field", `fn main() {
  let bags = [Bag{n: 1, items: [1], inner: Inner{items: [2]}}]
  mut b = bags[0]
  b.items.push(7)
}`, "4: `b` reads an element of `bags` in place, not a copy of it: `push` through it would free storage the element still holds", letBags},
		{"push on a nested field", `fn main() {
  let bags = [Bag{n: 1, items: [1], inner: Inner{items: [2]}}]
  mut b = bags[0]
  b.inner.items.push(7)
}`, "4: `b` reads an element of `bags` in place, not a copy of it: `push` through it would free storage the element still holds", letBags},
		{"an element of a fixed array that owns storage", `fn main() {
  let rows: [[Str; 2]] = [["a {1}", "b"]]
  mut row = rows[0]
  row[0] = "z {2}"
}`, "4: `row` reads an element of `rows` in place, not a copy of it: assigning `row[..]` through it would free storage the element still holds", letRows},
		{"through a pointer to the list", `fn add(rows: &mut [[Int]]) {
  mut row = rows[0]
  row.push(9)
}

fn main() {
  mut rows = [[1, 2], [3]]
  add(&mut rows)
}`, "3: `row` reads an element of `rows` in place, not a copy of it: `push` through it would free storage the element still holds", mutRows},
		{"a parameter given by value", `fn add(rows: [[Int]]) {
  mut row = rows[0]
  row.push(9)
}

fn main() {
  add([[1, 2], [3]])
}`, "3: `row` reads an element of `rows` in place, not a copy of it: `push` through it would free storage the element still holds",
			"bind `rows[0].copy()` to change a separate value"},
		{"an index that is a name", `fn main() {
  mut rows = [[1, 2], [3]]
  let i = 1
  mut row = rows[i]
  row.push(9)
}`, "5: `row` reads an element of `rows` in place, not a copy of it: `push` through it would free storage the element still holds",
			"bind `&mut rows[i]` to change the element itself, or `rows[i].copy()` to change a separate value"},

		// Each of these writes inside the storage the element's
		// descriptor points at, or overwrites a value that owns nothing.
		{"set", `fn main() {
  let rows = [["a {1}", "b"], ["c"]]
  mut row = rows[0]
  row.set(0, "new {1}")
}`, "", ""},
		{"an element assigned", `fn main() {
  let rows = [["a {1}", "b"], ["c"]]
  mut row = rows[0]
  row[0] = "new {2}"
}`, "", ""},
		{"swap", `fn main() {
  let rows = [["a {1}", "b"], ["c"]]
  mut row = rows[0]
  row.swap(0, 1)
}`, "", ""},
		{"sort", `fn main() {
  let rows = [["b {1}", "a"], ["c"]]
  mut row = rows[0]
  row.sort(fn(a: Str, b: Str) Bool { a < b })
}`, "", ""},
		{"push on an element of it", `fn main() {
  let rows = [[[1], [2]], [[3]]]
  mut row = rows[0]
  row[0].push(9)
}`, "", ""},
		{"an Int field", `fn main() {
  let bags = [Bag{n: 1, items: [1], inner: Inner{items: [2]}}]
  mut b = bags[0]
  b.n = 5
}`, "", ""},
		{"an element of a field", `fn main() {
  let bags = [Bag{n: 1, items: [1], inner: Inner{items: [2]}}]
  mut b = bags[0]
  b.items[0] = 7
}`, "", ""},
		{"an Int element of a fixed array", `fn main() {
  let rows: [[Int; 2]] = [[1, 2]]
  mut row = rows[0]
  row[0] = 9
}`, "", ""},
		{"a map's set and delete", `fn main() {
  let ms = [["a": [1]]]
  mut m = ms[0]
  m.set("a", [2, 3])
  m.set("b", [4])
  m.delete("a")
}`, "", ""},
		{"a copy", `fn main() {
  let rows = [[1, 2], [3]]
  mut row = rows[0].copy()
  row.push(9)
}`, "", ""},
		{"a pointer to the element", `fn main() {
  mut rows = [[1, 2], [3]]
  let row = &mut rows[0]
  row.push(9)
}`, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			found := shiftLines(Check(lowerForTest(t, sharedChangeDecls+tt.body), Options{}), strings.Count(sharedChangeDecls, "\n"))
			got := moveLines(found)
			if tt.want == "" {
				if len(got) > 0 {
					t.Fatalf("diagnostics:\n  %s", strings.Join(got, "\n  "))
				}
				return
			}
			if len(got) == 0 || got[0] != tt.want {
				t.Fatalf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(got, "\n  "), tt.want)
			}
			if found[0].Help != tt.help {
				t.Errorf("help = %q, want %q", found[0].Help, tt.help)
			}
		})
	}
}

// With the rule off, the verifier finds each change the rule refuses.
func TestVerifierFindsChangesThroughANameForAnElement(t *testing.T) {
	for _, body := range []string{
		"fn main() {\n  let rows = [[1, 2], [3]]\n  mut row = rows[0]\n  row.push(9)\n}",
		"fn main() {\n  let rows = [[1, 2], [3]]\n  mut row = rows[0]\n  row.truncate(1)\n}",
		"fn main() {\n  let ms: [[Int]?] = [Maybe::new([1])]\n  mut m = ms[0]\n  m.set([2])\n}",
		"fn main() {\n  let bags = [Bag{n: 1, items: [1], inner: Inner{items: [2]}}]\n  mut b = bags[0]\n  b.items = [5]\n}",
		"fn main() {\n  let bags = [Bag{n: 1, items: [1], inner: Inner{items: [2]}}]\n  mut b = bags[0]\n  b.inner.items.push(7)\n}",
		"fn main() {\n  let ns = [Named{name: \"a {1}\"}]\n  mut n = ns[0]\n  n.name =+ \"x\"\n}",
		"fn main() {\n  let rows: [[Str; 2]] = [[\"a {1}\", \"b\"]]\n  mut row = rows[0]\n  row[0] = \"z {2}\"\n}",
	} {
		t.Run(strings.Split(body, "\n")[3], func(t *testing.T) {
			skipSharedChangeRule = true
			defer func() { skipSharedChangeRule = false }()
			found := Check(lowerForTest(t, sharedChangeDecls+body), Options{})
			for _, d := range found {
				if d.Internal && strings.Contains(d.Message, "through a name that reads an element in place") {
					return
				}
			}
			t.Fatalf("no internal error; diagnostics:\n  %s", strings.Join(moveLines(found), "\n  "))
		})
	}
}

// Every expression kind says what it changes in place, so that a kind
// added to AIR fails here until it is placed, instead of changing nothing.
func TestEveryExpressionKindHasAChange(t *testing.T) {
	for kind := air.ExprKind(0); kind <= air.LastExprKind; kind++ {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%v", r)
				}
			}()
			changeOf(kind)
		}()
	}
}
