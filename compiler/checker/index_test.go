package checker

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/parse"
)

// Reading and writing an element by its index: `xs[i]` and `xs[i] = v`.
func TestIndexAccess(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		singleOwner bool
		want        string
	}{
		{name: "an element of a list", body: "fn main(xs: [Int]) Int {\n  xs[0]\n}"},
		{name: "an element of a slice", body: "fn main(xs: Slice<Int>) Int {\n  xs[0]\n}"},
		{name: "an element of an array", body: "fn main() Byte {\n  let rgb: [Byte; 3] = [1, 2, 3]\n  rgb[2]\n}"},
		{name: "an element of a list behind a pointer", body: "fn main(xs: &mut [Str]) Str {\n  xs[0]\n}"},
		{name: "an element of an element", body: "fn main(grid: [[Int]]) Int {\n  grid[1][2]\n}"},
		{name: "an element is not a Maybe", body: "fn main(xs: [Int]) Int? {\n  xs[0]\n}", want: "Int"},
		{name: "the index is an Int", body: "fn main(xs: [Int]) Int {\n  xs[\"0\"]\n}", want: "Int"},
		{name: "a string has no index", body: "fn main(s: Str) Str {\n  s[0]\n}", want: "at"},
		{name: "a map has no index", body: "fn main(m: [Str: Int]) Int {\n  m[\"a\"]\n}", want: "get"},
		{name: "a number has no index", body: "fn main(n: Int) Int {\n  n[0]\n}", want: "cannot be indexed"},

		{name: "a list behind a writable pointer is written", body: "fn main(xs: &mut [Int]) {\n  xs[0] = 1\n}"},
		{name: "a slice behind a writable pointer is written", body: "fn main(xs: &mut Slice<Int>) {\n  xs[0] = 1\n}"},
		{name: "a written element takes the element's type", body: "fn main(xs: &mut [Byte]) {\n  xs[0] = 7\n}"},
		{name: "a written element is checked against the element's type", body: "fn main(xs: &mut [Int]) {\n  xs[0] = \"one\"\n}", want: "Type mismatch"},
		{name: "a number too big for the element", body: "fn main(xs: &mut [Byte]) {\n  xs[0] = 300\n}", want: "overflows"},
		{name: "an element added to in place", body: "fn main(xs: &mut [Int]) {\n  xs[0] =+ 2\n}"},
		{name: "a list taken as a value is not written", body: "fn main(xs: [Int]) {\n  xs[0] = 1\n}", want: "xs"},
		{name: "a list in a mut binding is not written", body: "fn main() {\n  mut xs = [1, 2]\n  xs[0] = 3\n}", want: "xs"},
		{name: "a list in a mut binding is written without the collector", body: "fn main() {\n  mut xs = [1, 2]\n  xs[0] = 3\n}", singleOwner: true},
		{name: "a list behind a read-only pointer is not written", body: "fn main(xs: &[Int]) {\n  xs[0] = 1\n}", want: "read-only"},
		{name: "a list in a writable field is written", body: "struct Hash {\n  words: [Int],\n}\n\nimpl Hash {\n  fn mut clear() {\n    self.words[0] = 0\n  }\n}"},
		{name: "an array in a mut binding is written", body: "fn main() Int {\n  mut a: [Int; 2] = [1, 2]\n  a[1] = 5\n  a[1]\n}"},
		{name: "an array in a let binding is not written", body: "fn main() {\n  let a: [Int; 2] = [1, 2]\n  a[1] = 5\n}", want: "a"},
		{name: "an array in a field of a mut binding is written", body: "struct Pixel {\n  rgb: [Byte; 3],\n}\n\nfn main() {\n  mut p = Pixel{rgb: [1, 2, 3]}\n  p.rgb[0] = 9\n}"},
		{name: "an element of an element behind a writable pointer is written", body: "fn main(grid: &mut [[Int]]) {\n  grid[0][1] = 5\n}"},
		{name: "an element of an element taken as a value is not written", body: "fn main(grid: [[Int]]) {\n  grid[0][1] = 5\n}", want: "grid"},
		{name: "an element of an array of arrays in a mut binding is written", body: "fn main() {\n  mut grid: [[Int; 2]; 2] = [[1, 2], [3, 4]]\n  grid[1][0] = 9\n}"},
		{name: "an element of an array of arrays in a let binding is not written", body: "fn main() {\n  let grid: [[Int; 2]; 2] = [[1, 2], [3, 4]]\n  grid[1][0] = 9\n}", want: "grid"},
		{name: "a field of an element behind a writable pointer is written", body: "struct Point {\n  x: Int,\n}\n\nfn main(points: &mut [Point]) {\n  points[0].x = 5\n}"},
		{name: "a field of an element taken as a value is not written", body: "struct Point {\n  x: Int,\n}\n\nfn main(points: [Point]) {\n  points[0].x = 5\n}", want: "points"},
		{name: "a field of an element of an array in a mut binding is written", body: "struct Point {\n  x: Int,\n}\n\nfn main() {\n  mut points: [Point; 1] = [Point{x: 1}]\n  points[0].x = 5\n}"},
		{name: "a mutating method of an element behind a writable pointer", body: "struct Point {\n  x: Int,\n}\n\nimpl Point {\n  fn mut shift() {\n    self.x =+ 1\n  }\n}\n\nfn main(points: &mut [Point]) {\n  points[0].shift()\n}"},
		{name: "a mutating method of an element taken as a value", body: "struct Point {\n  x: Int,\n}\n\nimpl Point {\n  fn mut shift() {\n    self.x =+ 1\n  }\n}\n\nfn main(points: [Point]) {\n  points[0].shift()\n}", want: "shift"},
		{name: "an element list grown behind a writable pointer", body: "fn main(grid: &mut [[Int]]) {\n  grid[0].push(5)\n}"},
		{name: "an element of an element written without the collector", body: "fn main() {\n  mut grid = [[1, 2]]\n  grid[0][1] = 5\n}", singleOwner: true},
		{name: "an element of an element behind a read-only pointer is not written", body: "fn main(grid: &[[Int]]) {\n  grid[0][1] = 5\n}", want: "read-only"},
		{name: "a field of an element behind a read-only pointer is not written", body: "struct Point {\n  x: Int,\n}\n\nfn main(points: &[Point]) {\n  points[0].x = 5\n}", want: "read-only"},
		{name: "a string is not written by index", body: "fn main() {\n  mut s = \"abc\"\n  s[0] = 'x'\n}", want: "at"},
		{name: "a map is not written by index", body: "fn main(m: &mut [Str: Int]) {\n  m[\"a\"] = 1\n}", want: "set"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.body+"\n"), "test.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := New("test.ard", result.Program, nil, CheckOptions{SingleOwnerValues: tt.singleOwner})
			c.Check()
			diagnostics := c.Diagnostics()
			if tt.want == "" {
				if len(diagnostics) != 0 {
					t.Fatalf("unexpected diagnostics: %v", diagnostics)
				}
				return
			}
			found := false
			for _, d := range diagnostics {
				found = found || strings.Contains(d.Message, tt.want) || strings.Contains(d.Text, tt.want) || strings.Contains(d.String(), tt.want)
			}
			if !found {
				t.Fatalf("diagnostics = %v, want one mentioning %q", diagnostics, tt.want)
			}
		})
	}
}
