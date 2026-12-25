package checker_test

import "testing"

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
