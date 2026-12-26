package interp_test

import (
	"context"
	"testing"

	"github.com/akonwi/ard/compiler/interp"
)

// A loop written `for own` walks every item, and leaves an empty collection
// where it took one out of a field or from behind a reference.
func TestLoopsThatTakeItems(t *testing.T) {
	const decls = `struct Shelf { rows: [[Int]], marks: [Str: Int] }
`
	tests := []struct {
		name string
		body string
		want int
	}{
		{
			name: "a list in a binding",
			body: `mut total = 0
  for own row, i in [[1], [2, 3]] {
    total =+ row.size() * 10 + i
  }
  total`,
			want: 31,
		},
		{
			name: "a list in a field is left empty",
			body: `let shelf = &mut Shelf{rows: [[1], [2, 3]], marks: [:]}
  mut total = 0
  for own row in shelf.rows {
    total =+ row.size()
  }
  shelf.rows.push([4])
  total * 10 + shelf.rows.size()`,
			want: 31,
		},
		{
			name: "a map in a field is left empty",
			body: `let shelf = &mut Shelf{rows: [], marks: ["a": 1, "bc": 2]}
  mut total = 0
  for own mark, count in shelf.marks {
    total =+ mark.size() + count
  }
  total * 10 + shelf.marks.size()`,
			want: 60,
		},
		{
			name: "a list behind a reference is left empty",
			body: `let rows: &mut [[Int]] = &mut [[1], [2]]
  mut total = 0
  for own row in rows {
    total =+ row.size()
  }
  total * 10 + rows.size()`,
			want: 20,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := interp.NewEngine().Compile("taken.ard", decls+"\nfn run() Int {\n  "+tt.body+"\n}\n")
			if err != nil {
				t.Fatal(err)
			}
			got, err := p.Call0[int](context.Background(), "run")
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("run() = %d, want %d", got, tt.want)
			}
		})
	}
}
