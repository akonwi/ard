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

fn apply(f: fn(own [Int]) Int) Int {
  f([1])
}

fn observe(f: fn([Int]) Int) Int {
  f([1])
}

fn give(own xs: [Int]) Int {
  xs.size()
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
		{name: "a function value's own parameter takes a moved binding", body: "let hold: fn(own [Int]) Int = give\n  let xs = [1]\n  hold(move xs)"},
		{name: "a closure with an own parameter fits an own function type", body: "apply(fn(own xs: [Int]) Int { xs.size() })"},
		{name: "a function with an own parameter fits an own function type", body: "apply(give)"},
		{name: "an untyped closure parameter takes own from the function type", body: "apply(fn(xs) { xs.size() })"},
		{name: "a function without own fits a plain function type", body: "observe(read)"},
		{
			name: "a function value's own parameter needs move",
			body: "let hold: fn(own [Int]) Int = give\n  let xs = [1]\n  hold(xs)",
			want: "`xs` is passed to an `own` parameter without `move`",
		},
		{
			name: "a function parameter's own parameter needs move",
			body: "let call = fn(f: fn(own [Int]) Int) Int {\n    let xs = [1]\n    f(xs)\n  }\n  call(give)",
			want: "`xs` is passed to an `own` parameter without `move`",
		},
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

func TestFunctionTypesMustAgreeOnOwn(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "a plain function for an own function type", body: "apply(read)", want: "this argument has type `fn([Int]) Int`"},
		{name: "an own function for a plain function type", body: "observe(give)", want: "this argument has type `fn(own [Int]) Int`"},
		{name: "a plain closure for an own function type", body: "apply(fn(xs: [Int]) Int { xs.size() })", want: "this argument has type `fn([Int]) Int`"},
		{name: "an own closure for a plain function type", body: "observe(fn(own xs: [Int]) Int { xs.size() })", want: "this argument has type `fn(own [Int]) Int`"},
		{name: "an own function bound to a plain function type", body: "let f: fn([Int]) Int = give", want: "this expression has type `fn(own [Int]) Int`"},
		{name: "a plain function bound to an own function type", body: "let f: fn(own [Int]) Int = read", want: "this expression has type `fn([Int]) Int`"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			diagnostics := checkSource(t, ownershipMarkerDecls+"\nfn main() {\n  "+tt.body+"\n}\n")
			if len(diagnostics) != 1 || diagnostics[0].Primary.Message != tt.want {
				t.Fatalf("diagnostics = %v, want primary label %q", diagnostics, tt.want)
			}
		})
	}
}
