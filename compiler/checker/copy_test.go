package checker_test

import (
	"slices"
	"testing"
)

const copyDecls = `struct Point {
  x: Int,
  y: Int,
}

struct Path {
  name: Str,
  points: [Point],
  tags: [Str: Int],
  first: Point?,
}

struct Tree {
  children: [Tree],
}

struct Cursor {
  at: &mut Point,
}

struct Handler {
  run: fn() Int,
}

struct Cloned {
  n: Int,
}

impl Cloned {
  fn copy() Int {
    self.n
  }
}

enum Color {
  red,
  green,
}

type Value = Int | Str | [Int]

type Target = Int | &mut Point
`

func TestCopy(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "list", body: "let a = [1, 2]\n  let b: [Int] = a.copy()"},
		{name: "nested list", body: "let a = [[1], [2]]\n  let b: [[Int]] = a.copy()"},
		{name: "map", body: "let a = [\"a\": [1]]\n  let b: [Str: [Int]] = a.copy()"},
		{name: "struct", body: "let a = Point{x: 1, y: 2}\n  let b: Point = a.copy()"},
		{name: "struct holding collections", body: "let a = Path{name: \"p\", points: [], tags: [:], first: Maybe::new()}\n  let b: Path = a.copy()"},
		{name: "recursive struct", body: "let a = Tree{children: []}\n  let b: Tree = a.copy()"},
		{name: "tuple", body: "let a = (1, [2])\n  let b: (Int, [Int]) = a.copy()"},
		{name: "maybe", body: "let a: [Int]? = Maybe::new([1])\n  let b: [Int]? = a.copy()"},
		{name: "result", body: "let a: [Int]!Str = Result::ok([1])\n  let b: [Int]!Str = a.copy()"},
		{name: "union", body: "let a: Value = 1\n  let b: Value = a.copy()"},
		{name: "enum", body: "let a = Color::red\n  let b: Color = a.copy()"},
		{name: "integer", body: "let a = 1\n  let b: Int = a.copy()"},
		{name: "string", body: "let a = \"s\"\n  let b: Str = a.copy()"},
		{name: "through a pointer", body: "let a = [1, 2]\n  let p = &a\n  let b: [Int] = p.copy()"},
		{name: "field", body: "let a = Path{name: \"p\", points: [], tags: [:], first: Maybe::new()}\n  let b: [Point] = a.points.copy()"},
		{name: "a declared method named copy wins", body: "let a = Cloned{n: 1}\n  let b: Int = a.copy()"},
		{
			name: "takes no arguments",
			body: "let a = [1]\n  a.copy(1)",
			want: "`copy` takes no arguments",
		},
		{
			name: "struct holding a pointer",
			body: "let p = &mut Point{x: 1, y: 2}\n  let a = Cursor{at: p}\n  a.copy()",
			want: "Cursor cannot be copied: it holds &mut Point",
		},
		{
			name: "struct holding a function",
			body: "let a = Handler{run: fn() Int { 1 }}\n  a.copy()",
			want: "Handler cannot be copied: it holds fn() Int",
		},
		{
			name: "list of functions",
			body: "let a = [fn() Int { 1 }]\n  a.copy()",
			want: "[fn() Int] cannot be copied: it holds fn() Int",
		},
		{
			name: "union with a pointer member",
			body: "let a: Target = 1\n  a.copy()",
			want: "Target cannot be copied: it holds &mut Point",
		},
		{
			name: "function value",
			body: "let a = fn() Int { 1 }\n  a.copy()",
			want: "fn() Int cannot be copied",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			diagnostics := checkSource(t, copyDecls+"\nfn main() {\n  "+tt.body+"\n}\n")
			if tt.want == "" {
				if len(diagnostics) != 0 {
					t.Fatalf("unexpected diagnostics: %v", diagnostics)
				}
				return
			}
			if len(diagnostics) != 1 || diagnostics[0].Message != tt.want {
				t.Fatalf("diagnostics = %v, want %q", diagnostics, tt.want)
			}
		})
	}
}

// A generic function may copy a value of its type parameter. Whether that
// copy exists is decided where the function is used with a type in its place.
func TestCopyInGenericCode(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{
			name: "copyable argument",
			src: `fn twice(value: $T) [$T] {
  [value.copy(), value.copy()]
}

fn main() {
  let a: [[Int]] = twice([1])
  let b: [Point] = twice(Point{x: 1, y: 2})
}
`,
		},
		{
			name: "argument that cannot be copied",
			src: `fn twice(value: $T) [$T] {
  [value.copy(), value.copy()]
}

fn main() {
  let run = fn() Int { 1 }
  twice(run)
}
`,
			want: []string{"fn() Int cannot be copied, and `twice` copies a value of $T"},
		},
		{
			name: "argument holding something that cannot be copied",
			src: `fn twice(value: $T) [$T] {
  [value.copy(), value.copy()]
}

fn main() {
  let p = &mut Point{x: 1, y: 2}
  twice(Cursor{at: p})
}
`,
			want: []string{"Cursor cannot be copied: it holds &mut Point, and `twice` copies a value of $T"},
		},
		{
			name: "function declared after its use",
			src: `fn main() {
  let run = fn() Int { 1 }
  twice(run)
}

fn twice(value: $T) [$T] {
  [value.copy(), value.copy()]
}
`,
			want: []string{"fn() Int cannot be copied, and `twice` copies a value of $T"},
		},
		{
			name: "copy of a value built from the parameter",
			src: `fn spread(values: [$T]) [$T] {
  values.copy()
}

fn main() {
  let a: [Int] = spread([1])
  spread([fn() Int { 1 }])
}
`,
			want: []string{"fn() Int cannot be copied, and `spread` copies a value of $T"},
		},
		{
			name: "through another generic function",
			src: `fn twice(value: $T) [$T] {
  [value.copy(), value.copy()]
}

fn pairs(value: $U) [[$U]] {
  [twice(value)]
}

fn main() {
  let a: [[Int]] = pairs(1)
  pairs(fn() Int { 1 })
}
`,
			want: []string{"fn() Int cannot be copied, and `pairs` copies a value of $U"},
		},
		{
			name: "through another generic function that wraps the value",
			src: `fn twice(value: $T) [$T] {
  [value.copy(), value.copy()]
}

fn pairs(value: $U) [[$U]] {
  twice([value])
}

fn main() {
  pairs(fn() Int { 1 })
}
`,
			want: []string{"fn() Int cannot be copied, and `pairs` copies a value of $U"},
		},
		{
			name: "inside a closure",
			src: `fn later(value: $T) fn() $T {
  fn() $T { value.copy() }
}

fn main() {
  let p = &mut Point{x: 1, y: 2}
  later(p)
}
`,
			want: []string{"&mut Point cannot be copied, and `later` copies a value of $T"},
		},
		{
			name: "method of a generic struct",
			src: `struct Box<$T> {
  item: $T,
}

impl Box {
  fn spare() $T {
    self.item.copy()
  }
}

fn main() {
  let a = Box{item: [1]}
  let b: [Int] = a.spare()
  let c = Box{item: fn() Int { 1 }}
  c.spare()
}
`,
			want: []string{"fn() Int cannot be copied, and `spare` copies a value of $T"},
		},
		{
			name: "generic struct copied whole",
			src: `struct Box<$T> {
  item: $T,
}

fn spare(box: Box<$T>) Box<$T> {
  box.copy()
}

fn main() {
  let a: Box<[Int]> = spare(Box{item: [1]})
  spare(Box{item: fn() Int { 1 }})
}
`,
			want: []string{"fn() Int cannot be copied, and `spare` copies a value of $T"},
		},
		{
			name: "function value",
			src: `fn twice(value: $T) [$T] {
  [value.copy(), value.copy()]
}

fn main() {
  let ok: fn(Int) [Int] = twice
  let bad: fn(fn() Int) [fn() Int] = twice
}
`,
			want: []string{"fn() Int cannot be copied, and `twice` copies a value of $T"},
		},
		{
			name: "part that cannot be copied beside the parameter",
			src: `fn both(value: $T, at: &mut Point) {
  let pair = (value, at)
  pair.copy()
}
`,
			want: []string{"($T, &mut Point) cannot be copied: it holds &mut Point"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			diagnostics := checkSource(t, copyDecls+"\n"+tt.src)
			var got []string
			for _, diagnostic := range diagnostics {
				got = append(got, diagnostic.Message)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("diagnostics = %q, want %q", got, tt.want)
			}
		})
	}
}
