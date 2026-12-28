package gotarget

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// indexProgram reads and writes elements by their index: `xs[i]` and
// `xs[i] = v`. It panics where a result is wrong, so it can be run as it is
// on any target.
const indexProgram = `
struct Pixel {
  rgb: [Byte; 3],
}

struct Point {
  x: Int,
  y: Int,
}

impl Point {
  fn mut shift(by: Int) {
    self.x =+ by
  }
}

struct Board {
  cells: [[Int; 3]; 3],
}

struct Hash {
  words: [Int],
}

impl Hash {
  fn mut mix(i: Int) {
    self.words[i] = self.words[i] * 2 + self.words[i + 1]
  }
}

fn bump(p: &mut Point) {
  p.x =+ 1
}

fn check(what: Str, got: Int, want: Int) {
  if got != want {
    panic("{what}: got {got}, want {want}")
  }
}

fn total(xs: [Int]) Int {
  mut sum = 0
  for i in 0..(xs.size() - 1) {
    sum =+ xs[i]
  }
  sum
}

fn fill(xs: &mut [Int], value: Int) {
  for i in 0..(xs.size() - 1) {
    xs[i] = value
  }
}

fn main() {
  let xs = [10, 20, 30]
  check("first", xs[0], 10)
  check("last", xs[xs.size() - 1], 30)
  check("in a loop", total(xs), 60)

  let grid = [[1, 2], [3, 4]]
  check("an element of an element", grid[1][0], 3)

  let view = xs.slice(1, 3).expect("in range")
  check("an element of a slice", view[0], 20)

  let names = ["Ada", "Grace"]
  check("an element and a method", names[1].size(), 5)

  let list = &mut [1, 2, 3]
  list[1] = 7
  list[2] =+ 10
  check("written through a pointer", list[1], 7)
  check("added to in place", list[2], 13)
  check("read behind a pointer", list[0] + list[1], 8)
  fill(list, 4)
  check("written in a function", total(list.*), 12)

  let h = &mut Hash{words: [1, 2, 3]}
  h.mix(0)
  check("written in a field", h.words[0], 4)

  mut a: [Int; 3] = [1, 2, 3]
  let before = a
  a[0] = 9
  a[2] =+ 1
  check("an array written", a[0], 9)
  check("an array added to", a[2], 4)
  check("a copy of the array is not written", before[0], 1)

  mut p = Pixel{rgb: [1, 2, 3]}
  p.rgb[1] = 200
  check("an array in a field", Int::from(p.rgb[1]), 200)

  let grid = &mut [[1, 2], [3, 4]]
  grid[1][0] = 30
  grid[0][1] =+ 5
  grid[0].push(9)
  check("an element of an element written", grid[1][0], 30)
  check("an element of an element added to", grid[0][1], 7)
  check("an element list grown", grid[0].size(), 3)
  check("the grown element", grid[0][2], 9)

  let points = &mut [Point{x: 1, y: 2}, Point{x: 3, y: 4}]
  points[1].x = 10
  points[0].y =+ 1
  points[1].shift(5)
  check("a field of an element written", points[1].x, 15)
  check("a field of an element added to", points[0].y, 3)

  mut cells: [[Int; 2]; 2] = [[1, 2], [3, 4]]
  let cells_before = cells
  cells[1][1] = 40
  check("an element of an array of arrays", cells[1][1], 40)
  check("its copy is not written", cells_before[1][1], 4)

  mut corners: [Point; 2] = [Point{x: 0, y: 0}, Point{x: 1, y: 1}]
  corners[1].x = 7
  check("a field of an element of an array", corners[1].x, 7)

  bump(&mut points[0])
  check("a pointer to an element", points[0].x, 2)
  let second = &mut points[1]
  second.y = 99
  check("a pointer to an element kept in a binding", points[1].y, 99)
  bump(&mut corners[1])
  check("a pointer to an element of an array", corners[1].x, 8)
  let row = &mut grid[1]
  row.push(5)
  check("a pointer to a list in a list", grid[1].size(), 3)

  mut board = Board{cells: [[0, 0, 0], [0, 0, 0], [0, 0, 0]]}
  board.cells[1][2] = 8
  check("an element of an array in a field", board.cells[1][2], 8)

  let maybes: &mut [Int?] = &mut [Maybe::new(), Maybe::new()]
  maybes[1] = 5
  check("a value put where a Maybe is", maybes[1].or(0), 5)
}
`

func TestIndex(t *testing.T) {
	program := lowerSource(t, indexProgram)
	if err := RunProgram(program, []string{"ard", "run", "sample.ard"}); err != nil {
		t.Fatalf("RunProgram error = %v", err)
	}
}

func TestIndexOutOfRangeStops(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "a read past the end", body: "let xs = [1, 2, 3]\n  let i = xs.size()\n  fmt::Println(xs[i])", want: "index out of range [3] with length 3"},
		{name: "a read before the start", body: "let xs = [1, 2, 3]\n  let i = 0 - 1\n  fmt::Println(xs[i])", want: "index out of range [-1]"},
		{name: "a write past the end", body: "let xs = &mut [1, 2, 3]\n  let i = 5\n  xs[i] = 0", want: "index out of range [5] with length 3"},
		{name: "an array read past the end", body: "let a: [Int; 2] = [1, 2]\n  let i = 2\n  fmt::Println(a[i])", want: "index out of range [2] with length 2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, err := runGoTargetSourceOutput(t, "use go:fmt\n\nfn main() {\n  "+tt.body+"\n  fmt::Println(\"unreachable\")\n}\n")
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("run error = %v, want a non-zero exit\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
			}
			if strings.Contains(stdout, "unreachable") {
				t.Fatalf("the program went on: %q", stdout)
			}
			if !strings.Contains(stderr, tt.want) {
				t.Fatalf("stderr = %q, want it to contain %q", stderr, tt.want)
			}
		})
	}
}
