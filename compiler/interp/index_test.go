package interp_test

import (
	"context"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/interp"
)

func TestIndexAccess(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "a read", body: "let xs = [10, 20, 30]\n  \"{xs[0]} {xs[2]}\"", want: "10 30"},
		{name: "an element of an element", body: "let grid = [[1, 2], [3, 4]]\n  \"{grid[1][0]}\"", want: "3"},
		{name: "a write through a pointer", body: "let xs = &mut [1, 2, 3]\n  xs[1] = 7\n  xs[2] =+ 10\n  \"{xs[1]} {xs[2]}\"", want: "7 13"},
		{name: "an element of an element written", body: "let grid = &mut [[1, 2], [3, 4]]\n  grid[1][0] = 30\n  grid[0].push(9)\n  \"{grid[1][0]} {grid[0].size()}\"", want: "30 3"},
		{name: "an array of arrays written, its copy not", body: "mut cells: [[Int; 2]; 2] = [[1, 2], [3, 4]]\n  let before = cells\n  cells[1][1] = 40\n  \"{cells[1][1]} {before[1][1]}\"", want: "40 4"},
		{name: "an array written, its copy not", body: "mut a: [Int; 2] = [1, 2]\n  let b = a\n  a[0] = 9\n  \"{a[0]} {b[0]}\"", want: "9 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := interp.NewEngine().Compile("index.ard", "fn run() Str {\n  "+tt.body+"\n}\n")
			if err != nil {
				t.Fatal(err)
			}
			got, err := p.Call0[string](context.Background(), "run")
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("run() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestIndexOutOfRangeStops(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "a read", body: "let xs = [1, 2, 3]\n  let i = 3\n  \"{xs[i]}\"", want: "index out of range [3] with length 3"},
		{name: "a write", body: "let xs = &mut [1, 2, 3]\n  let i = 0 - 1\n  xs[i] = 0\n  \"\"", want: "index out of range [-1] with length 3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := interp.NewEngine().Compile("index.ard", "fn run() Str {\n  "+tt.body+"\n}\n")
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.Call0[string](context.Background(), "run")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want one mentioning %q", err, tt.want)
			}
		})
	}
}

func TestIndexFieldOfElement(t *testing.T) {
	source := `struct Point {
  x: Int,
}

fn run() Str {
  let points = &mut [Point{x: 1}, Point{x: 2}]
  points[1].x = 10
  points[0].x =+ 4
  mut corners: [Point; 1] = [Point{x: 0}]
  let before = corners
  corners[0].x = 7
  "{points[0].x} {points[1].x} {corners[0].x} {before[0].x}"
}
`
	p, err := interp.NewEngine().Compile("index.ard", source)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Call0[string](context.Background(), "run")
	if err != nil {
		t.Fatal(err)
	}
	if want := "5 10 7 0"; got != want {
		t.Fatalf("run() = %q, want %q", got, want)
	}
}

func TestIndexPointerToElement(t *testing.T) {
	source := `struct Point {
  x: Int,
}

fn bump(p: &mut Point) {
  p.x =+ 1
}

fn run() Str {
  let points = &mut [Point{x: 1}, Point{x: 2}]
  bump(&mut points[0])
  let second = &mut points[1]
  second.x = 20
  mut nums: [Int; 2] = [1, 2]
  let n = &mut nums[1]
  n.* = 9
  let grid = &mut [[1], [2]]
  let row = &mut grid[0]
  row.push(3)
  "{points[0].x} {points[1].x} {nums[1]} {grid[0].size()}"
}
`
	p, err := interp.NewEngine().Compile("index.ard", source)
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Call0[string](context.Background(), "run")
	if err != nil {
		t.Fatal(err)
	}
	if want := "2 20 9 2"; got != want {
		t.Fatalf("run() = %q, want %q", got, want)
	}
}
