package native

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/ownership"
)

// A call given a pointer changes the fields its function writes, however
// deep in a field the write is: an element of a field, an element of an
// element, a field of a field, a field of an element, a slice of a field.
// For each place, each kind of write, and each way the write is reached
// (directly, one and two calls down, recursively, through two functions
// that call each other), a name that reads the written storage before the
// call is either refused or copied: the program prints what it prints with
// the collector, and frees everything.
func TestWritesThroughPartsOfFields(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	const decl = `struct Inner {
  items: [Str],
}

struct Store {
  items: [Str],
  rows: [[Str]],
  grid: [[[Str]]],
  inner: Inner,
  boxes: [Inner],
  hits: Int,
}

fn fill(xs: &mut [Str], i: Int) {
  xs[0] = "f {i}"
}

fn fresh_store() Store {
  Store{
    items: ["a {1}", "b {1}"],
    rows: [["a {2}", "b {2}"]],
    grid: [[["a {3}", "b {3}"]]],
    inner: Inner{items: ["a {4}", "b {4}"]},
    boxes: [Inner{items: ["a {5}", "b {5}"]}],
    hits: 0,
  }
}

`
	// Each place, as the method reaches it through self and main through s.
	places := []struct{ name, path string }{
		{"a field", "items"},
		{"an element of a field", "rows[0]"},
		{"an element of an element", "grid[0][0]"},
		{"a field of a field", "inner.items"},
		{"a field of an element", "boxes[0].items"},
	}
	// Each write of the place P.
	writes := []struct{ name, code string }{
		{"an element assigned", `P[0] = "w {i}"`},
		{"pushed and sorted", `P.push("0 {i}")
    P.sort(fn(a: Str, b: Str) Bool { a < b })`},
		{"swapped", `P.swap(0, 1)`},
		{"lent for writing", `fill(&mut P, i)`},
		{"assigned", `P = ["n {i}", "z"]`},
		{"written through a slice", `let v = &mut P.slice(start: 0).expect("b")
    v.set(0, "v {i}")`},
	}
	// Each way main's call reaches the method that writes.
	reaches := []struct{ name, decl, call string }{
		{"directly", ``, `s.op(3)`},
		{"one call down", `fn once_down(s: &mut Store, i: Int) {
  s.op(i)
}

`, `once_down(s, 3)`},
		{"two calls down", `fn once_down(s: &mut Store, i: Int) {
  s.op(i)
}

fn twice_down(s: &mut Store, i: Int) {
  once_down(s, i)
}

`, `twice_down(s, 3)`},
		{"recursively", `fn rec(s: &mut Store, i: Int) {
  if i > 0 {
    rec(s, i - 1)
  } else {
    s.op(i)
  }
}

`, `rec(s, 2)`},
		{"through two functions that call each other", `fn ping(s: &mut Store, i: Int) {
  if i > 0 {
    pong(s, i - 1)
  } else {
    s.op(i)
  }
}

fn pong(s: &mut Store, i: Int) {
  ping(s, i)
}

`, `ping(s, 3)`},
	}
	for _, place := range places {
		for _, write := range writes {
			for _, reach := range reaches {
				name := fmt.Sprintf("%s %s %s", place.name, write.name, reach.name)
				op := strings.ReplaceAll(write.code, "P", "self."+place.path)
				program := soundnessPrelude + decl + `impl Store {
  fn mut op(i: Int) {
    ` + op + `
  }
}

` + reach.decl + `fn main() {
  let s = &mut fresh_store()
  let y = s.` + place.path + `[0]
  let z = s.` + place.path + `[1]
  ` + reach.call + `
  io::print(y)
  io::print(z)
  io::print(s.` + place.path + `[0])
}
`
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					checkRefusedOrSound(t, program, 0)
				})
			}
		}
	}
}

// The reviewer's programs: a write through an element of a field, directly
// and one call down, and a loop over an element of a field a call grows.
func TestWriteThroughAnElementOfAField(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "an element of an element assigned",
			program: `struct Store {
  rows: [[Str]],
  hits: Int,
}

impl Store {
  fn mut rerow(i: Int) {
    self.rows[0][0] = "row {i}"
  }
}

fn helper(s: &mut Store, i: Int) {
  s.rerow(i)
}

fn main() {
  let s: &mut Store = &mut Store{rows: [["a {1}", "b"]], hits: 0}
  let y = s.rows[0][0]
  s.rerow(3)
  io::print(y)
  let z = s.rows[0][1]
  helper(s, 4)
  io::print(z)
}
`,
			stdout: "a 1\nb\n",
		},
		{
			name: "an element of an element assigned through a pointer",
			program: `fn main() {
  let p: &mut [[Str]] = &mut [["a {1}", "b"], ["c"]]
  let z = p[0][0]
  p[0][0] = "direct {4}"
  io::print(z)
  io::print(p[0][0])
}
`,
			stdout: "a 1\ndirect 4\n",
		},
		{
			name: "an element of a field of a field assigned through a pointer",
			program: `struct Inner {
  rows: [[Str]],
}

struct Outer {
  inner: Inner,
}

fn main() {
  let o: &mut Outer = &mut Outer{inner: Inner{rows: [["a {1}", "b"]]}}
  let z = o.inner.rows[0][0]
  o.inner.rows[0][0] = "direct {4}"
  io::print(z)
  io::print(o.inner.rows[0][0])
}
`,
			stdout: "a 1\ndirect 4\n",
		},
		{
			name: "a field of an element assigned through a pointer",
			program: `struct Inner {
  items: [Str],
}

fn main() {
  let p: &mut [Inner] = &mut [Inner{items: ["a {1}"]}]
  let z = p[0].items[0]
  p[0].items = ["n {2}"]
  io::print(z)
  io::print(p[0].items[0])
}
`,
			stdout: "a 1\nn 2\n",
		},
	})
	runRefusedCases(t, []refusedCase{
		{
			name: "a loop over an element of a field a call grows",
			program: `struct Store {
  rows: [[Str]],
  hits: Int,
}

impl Store {
  fn mut grow(i: Int) {
    self.rows[0].push("p {i}")
    self.rows[0].sort(fn(a: Str, b: Str) Bool { a < b })
  }
}

fn main() {
  let s: &mut Store = &mut Store{rows: [["b {1}", "a {1}"]], hits: 0}
  for x in s.rows[0] {
    s.grow(2)
    io::print(x)
  }
}
`,
			line:    16,
			message: "`s` is used for writing while the loop or match that is reading it still borrows it",
			stdout:  "b 1\na 1\n",
		},
	})
}

// checkRefusedOrSound passes when the ownership check refuses program, and
// otherwise when it prints with the collector off what it prints with the
// collector on, and leaves at most live objects, those `mut` module
// bindings hold, at exit.
func checkRefusedOrSound(t *testing.T, program string, live int) {
	t.Helper()
	air, err := singleOwnerFrontendForTest("main.ard", program)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	if found := ownership.Check(air, ownership.Options{Include: FollowsOwnership}); len(found) > 0 {
		for _, d := range found {
			if d.Internal {
				// A plan that disagrees with itself is no verdict.
				t.Fatalf("%d: %s", d.Pos.Line, d.Message)
			}
		}
		t.Logf("refused: %s", found[0].Message)
		return
	}
	cmd := exec.Command(buildForTest(t, program))
	cmd.Env = virtualTime()
	want, err := cmd.Output()
	if err != nil {
		t.Fatalf("collector: %v\n%s", err, want)
	}
	got, left := runFreeing(t, program, true)
	if got != string(want) {
		t.Fatalf("stdout = %q, with the collector %q", got, want)
	}
	if left > live {
		t.Errorf("%d objects live at exit, want at most %d", left, live)
	}
}
