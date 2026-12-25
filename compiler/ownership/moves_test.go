package ownership

import (
	"fmt"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/air"
)

// moveLines renders diagnostics as "line: message" lines, followed by the
// related line and note when there is one.
func moveLines(diagnostics []Diagnostic) []string {
	lines := make([]string, 0, len(diagnostics))
	for _, d := range diagnostics {
		line := fmt.Sprintf("%d: %s", d.Pos.Line, d.Message)
		if d.Related.Line > 0 {
			line += fmt.Sprintf(" [%d: %s]", d.Related.Line, d.RelatedNote)
		}
		lines = append(lines, line)
	}
	return lines
}

// markMove declares the named parameters, written "function.parameter", as
// `move` parameters. The source spelling is not settled, so tests set the
// flag on the lowered program.
func markMove(t *testing.T, program *air.Program, names ...string) {
	t.Helper()
	for _, name := range names {
		fnName, paramName, _ := strings.Cut(name, ".")
		found := false
		for i := range program.Functions {
			fn := &program.Functions[i]
			if fn.Name != fnName {
				continue
			}
			for j := range fn.Signature.Params {
				if fn.Signature.Params[j].Name == paramName {
					fn.Signature.Params[j].Move = true
					found = true
				}
			}
		}
		if !found {
			t.Fatalf("no parameter %s", name)
		}
	}
}

const bagDecl = `struct Bag {
  items: [Int],
}

impl Bag {
  fn total() Int {
    self.items.size()
  }
}

fn sum(xs: [Int]) Int {
  xs.size()
}

// The test marks xs as a move parameter.
fn take(xs: [Int]) Int {
  xs.size()
}

fn peek(xs: &[Int]) Int {
  xs.size()
}
`

func TestCheckMoves(t *testing.T) {
	// Line numbers in want count from the first line of body, which follows
	// bagDecl.
	tests := []struct {
		name string
		body string
		// moves lists parameters to declare `move`, besides take's.
		moves []string
		want  []string
	}{
		{
			name: "a binding moves at its last use",
			body: `fn main() {
  let a = [1, 2]
  let b = a
  b.size()
}`,
		},
		{
			name: "a binding used after it is bound elsewhere",
			body: `fn main() {
  let a = [1, 2]
  let b = a
  a.size()
  b.size()
}`,
			want: []string{"4: `a` is used after it was moved [3: moved here: bound to `b`]"},
		},
		{
			name: "one move is reported at its first later use only",
			body: `fn main() {
  let a = [1, 2]
  let b = a
  a.size()
  a.size()
  b.size()
}`,
			want: []string{"4: `a` is used after it was moved [3: moved here: bound to `b`]"},
		},
		{
			name: "an argument stays with the caller",
			body: `fn main() {
  let a = [1, 2]
  sum(a)
  a.size()
}`,
		},
		{
			name: "a move parameter takes its argument",
			body: `fn main() {
  let a = [1, 2]
  take(a)
  a.size()
}`,
			want: []string{"4: `a` is used after it was moved [3: moved here: passed to `take`]"},
		},
		{
			name: "a borrowed argument stays with the caller",
			body: `fn main() {
  let a = [1, 2]
  peek(&a)
  a.size()
}`,
		},
		{
			name: "a method borrows its receiver",
			body: `fn main() {
  let bag = Bag{items: [1]}
  bag.total()
  bag.total()
}`,
		},
		{
			name: "values without storage copy freely",
			body: `struct Point {
  x: Int,
  name: Str,
}

fn show(p: Point) Int {
  p.x
}

fn main() {
  let p = Point{x: 1, name: "a"}
  show(p)
  show(p)
  let s = "text"
  let t = s
  s.size() + t.size()
}`,
		},
		{
			name: "a move on one branch counts after the branches join",
			body: `fn main() {
  let a = [1, 2]
  if a.size() > 1 {
    take(a)
  }
  a.size()
}`,
			want: []string{"6: `a` is used after it was moved [4: moved here: passed to `take`]"},
		},
		{
			name: "a move on every branch with no later use",
			body: `fn main() {
  let a = [1, 2]
  if a.size() > 1 {
    take(a)
  } else {
    take(a)
  }
}`,
		},
		{
			name: "a move inside a loop reaches the next pass",
			body: `fn main() {
  let a = [1, 2]
  mut i = 0
  while i < 2 {
    take(a)
    i = i + 1
  }
}`,
			want: []string{"5: `a` was moved in an earlier pass through this loop [5: moved here: passed to `take`]"},
		},
		{
			name: "a binding made inside the loop is new on each pass",
			body: `fn main() {
  mut i = 0
  while i < 2 {
    let a = [i]
    take(a)
    i = i + 1
  }
}`,
		},
		{
			name: "a move before a break does not reach the next pass",
			body: `fn main() {
  let a = [1, 2]
  mut i = 0
  while i < 2 {
    if i == 1 {
      take(a)
      break
    }
    i = i + 1
  }
}`,
		},
		{
			name: "assigning a new value makes the binding usable again",
			body: `fn main() {
  mut a = [1, 2]
  let b = a
  a = [3]
  a.size() + b.size()
}`,
		},
		{
			name: "a list cannot be moved out of a field",
			body: `fn main() {
  let bag = Bag{items: [1]}
  let items = bag.items
  items.size() + bag.total()
}`,
			want: []string{"3: `bag.items` cannot be moved out of `bag`"},
		},
		{
			name: "a method cannot give away its receiver's field",
			body: `impl Bag {
  fn take() [Int] {
    self.items
  }
}`,
			want: []string{"3: `self.items` cannot be moved out of `self`"},
		},
		{
			name: "a field of a temporary can be moved out",
			body: `fn make() Bag {
  Bag{items: [1]}
}

fn main() {
  let items = make().items
  items.size()
}`,
		},
		{
			name: "storing a binding moves it",
			body: `fn main() {
  let a = [1, 2]
  let bag = Bag{items: a}
  a.size() + bag.total()
}`,
			want: []string{"4: `a` is used after it was moved [3: moved here: stored in a new value]"},
		},
		{
			name: "moving a pattern binding moves the subject",
			body: `fn main() {
  let m = Maybe::new([1, 2])
  match m {
    xs => take(xs),
    _ => 0,
  }
  m.is_some()
}`,
			want: []string{"7: `m` is used after it was moved [4: moved here: passed to `take`]"},
		},
		{
			name: "a pattern binding over a field cannot be moved",
			body: `struct Box {
  inner: [Int]?,
}

fn main() {
  let box = Box{inner: Maybe::new([1])}
  match box.inner {
    xs => take(xs),
    _ => 0,
  }
}`,
			want: []string{"8: `xs` cannot be moved out of `box.inner`"},
		},
		{
			name: "a loop variable is an element in place",
			body: `fn main() {
  let rows = [[1], [2]]
  for row in rows {
    take(row)
  }
}`,
			want: []string{"4: `row` cannot be moved out of the collection being iterated"},
		},
		{
			name: "a list is moved while a loop walks it",
			body: `fn main() {
  let a = [1, 2]
  for x in a {
    take(a)
  }
}`,
			want: []string{"3: `a` was moved in an earlier pass through this loop [4: moved here: passed to `take`]"},
		},
		{
			name: "a closure called during the call borrows what it captures",
			body: `fn apply(f: fn() Int) Int {
  f()
}

fn main() {
  let a = [1, 2]
  apply(fn() Int { a.size() })
  a.size()
}`,
		},
		{
			name: "a returned closure owns what it captures",
			body: `fn counter() fn() Int {
  let a = [1, 2]
  let f = fn() Int { a.size() }
  a.size()
  f
}`,
			want: []string{"4: `a` is used after it was moved [3: moved here: captured by a closure that outlives this call]"},
		},
		{
			name: "a closure cannot move what it captures",
			body: `fn apply(f: fn() Int) Int {
  f()
}

fn main() {
  let a = [1, 2]
  apply(fn() Int { take(a) })
}`,
			want: []string{"7: `a` cannot be moved: it belongs to the enclosing function"},
		},
		{
			name: "deferred work keeps a binding in place",
			body: `fn main() {
  let a = [1, 2]
  defer {
    peek(&a)
  }
  take(a)
}`,
			want: []string{"6: `a` is moved while deferred work still uses it [3: deferred here]"},
		},
		{
			name: "a builder gives its value up once",
			body: `fn build() [Int] {
  let xs: &mut [Int] = &mut []
  xs.push(1)
  xs.*
}`,
		},
		{
			name: "a builder is used after its value is given up",
			body: `fn main() {
  let xs: &mut [Int] = &mut []
  xs.push(1)
  let out = xs.*
  xs.push(2)
  out.size()
}`,
			want: []string{"5: `xs` is used after it was moved [4: moved here: bound to `out`]"},
		},
		{
			name: "a parameter cannot be returned",
			body: `fn keep(xs: [Int]) [Int] {
  xs
}`,
			want: []string{"2: `xs` cannot be moved: it belongs to the caller"},
		},
		{
			name: "a parameter cannot be stored",
			body: `fn wrap(xs: [Int]) Bag {
  Bag{items: xs}
}`,
			want: []string{"2: `xs` cannot be moved: it belongs to the caller"},
		},
		{
			name: "a move parameter can be returned",
			body: `fn keep(xs: [Int]) [Int] {
  xs
}`,
			moves: []string{"keep.xs"},
		},
		{
			name: "a move parameter is gone once it is passed on",
			body: `fn keep(xs: [Int]) Int {
  take(xs)
  xs.size()
}`,
			moves: []string{"keep.xs"},
			want:  []string{"3: `xs` is used after it was moved [2: moved here: passed to `take`]"},
		},
		{
			name: "a parameter cannot be passed on to a move parameter",
			body: `fn relay(xs: [Int]) Int {
  take(xs)
}`,
			want: []string{"2: `xs` cannot be moved: it belongs to the caller"},
		},
	}
	offset := strings.Count(bagDecl, "\n")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program := lowerForTest(t, bagDecl+tt.body)
			markMove(t, program, append([]string{"take.xs"}, tt.moves...)...)
			diagnostics := Check(program, Options{})
			for i := range diagnostics {
				diagnostics[i].Pos.Line -= int32(offset)
				if diagnostics[i].Related.Line > 0 {
					diagnostics[i].Related.Line -= int32(offset)
				}
			}
			got := moveLines(diagnostics)
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("diagnostics:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(tt.want, "\n  "))
			}
		})
	}
}
