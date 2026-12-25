package checker_test

import (
	"testing"

	"github.com/akonwi/ard/compiler/checker"
)

const ownershipMarkerDecls = `struct Bag {
  items: [Int],
}

impl Bag {
  fn mut keep(own xs: [Int]) {
    self.items = xs
  }
}

fn keep(own xs: [Int], n: Int) Int {
  xs.size() + n
}

fn read(xs: [Int]) Int {
  xs.size()
}

fn make() [Int] {
  [1, 2]
}
`

func TestOwnershipMarkers(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "a binding is given up with move", body: "let xs = [1]\n  keep(move xs, 1)"},
		{name: "a named argument is given up with move", body: "let xs = [1]\n  keep(n: 1, xs: move xs)"},
		{name: "a new value needs no marker", body: "keep([1], 1)"},
		{name: "a call result needs no marker", body: "keep(make(), 1)"},
		{name: "a method takes a moved binding", body: "let bag = &mut Bag{items: []}\n  let xs = [1]\n  bag.keep(move xs)"},
		{name: "a closure takes a moved binding", body: "let hold = fn(own xs: [Int]) Int { xs.size() }\n  let xs = [1]\n  hold(move xs)"},
		{
			name: "a binding passed to an own parameter needs move",
			body: "let xs = [1]\n  keep(xs, 1)",
			want: "`xs` is passed to an `own` parameter without `move`",
		},
		{
			name: "a named binding passed to an own parameter needs move",
			body: "let xs = [1]\n  keep(n: 1, xs: xs)",
			want: "`xs` is passed to an `own` parameter without `move`",
		},
		{
			name: "a method's own parameter needs move",
			body: "let bag = &mut Bag{items: []}\n  let xs = [1]\n  bag.keep(xs)",
			want: "`xs` is passed to an `own` parameter without `move`",
		},
		{
			name: "move needs an own parameter",
			body: "let xs = [1]\n  read(move xs)",
			want: "`move` is given to a parameter that does not take ownership",
		},
		{
			name: "move on the wrong argument",
			body: "let xs = [1]\n  let n = 1\n  keep(move xs, move n)",
			want: "`move` is given to a parameter that does not take ownership",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			diagnostics := checkSource(t, ownershipMarkerDecls+"\nfn main() {\n  "+tt.body+"\n}\n")
			if tt.want == "" {
				if len(diagnostics) != 0 {
					t.Fatalf("unexpected diagnostics: %v", diagnostics)
				}
				return
			}
			if len(diagnostics) != 1 || diagnostics[0].Message != tt.want {
				t.Fatalf("diagnostics = %v, want %q", diagnostics, tt.want)
			}
			if diagnostics[0].Code != checker.DiagnosticCodeOwnershipMarker {
				t.Fatalf("code = %q", diagnostics[0].Code)
			}
		})
	}
}
