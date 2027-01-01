package checker_test

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/parse"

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

// Without the collector, a binding the function cannot give up, passed to
// an `own` parameter without `move`, is not told to write `move`: a
// parameter the caller keeps, an element a `for` loop walks, a capture of
// the enclosing function and a module binding are each refused when moved
// (`body` cannot be moved: it belongs to the caller), so the advice is what
// does work. With the collector `move` of each is accepted, and is the
// advice.
func TestOwnershipMarkersForBindingsThatCannotBeGivenUp(t *testing.T) {
	tests := []struct {
		name, src     string
		message, help string
	}{
		{
			name:    "a parameter the caller keeps",
			src:     "fn f(body: [Int]) Int {\n  give(body)\n}\n",
			message: "`body` belongs to the caller and cannot be given to an `own` parameter",
			help:    "pass `body.copy()`, or declare the parameter `own` and write `move body`",
		},
		{
			name:    "a closure's parameter the caller keeps",
			src:     "fn f() Int {\n  let g = fn(body: [Int]) Int { give(body) }\n  g([1])\n}\n",
			message: "`body` belongs to the caller and cannot be given to an `own` parameter",
			help:    "pass `body.copy()`, or declare the parameter `own` and write `move body`",
		},
		{
			name:    "an element a loop walks, of a list the function owns",
			src:     "fn f() Int {\n  let rows = [[1]]\n  mut n = 0\n  for row in rows {\n    n =+ give(row)\n  }\n  n\n}\n",
			message: "`row` is an element of the list a `for` loop walks and cannot be given to an `own` parameter",
			help:    "pass `row.copy()`, or walk the list with `for own` and write `move row`",
		},
		{
			// `for own` cannot take a parameter the caller keeps.
			name:    "an element a loop walks, of a parameter",
			src:     "fn f(rows: [[Int]]) Int {\n  mut n = 0\n  for row in rows {\n    n =+ give(row)\n  }\n  n\n}\n",
			message: "`row` is an element of the list a `for` loop walks and cannot be given to an `own` parameter",
			help:    "pass `row.copy()`",
		},
		{
			name:    "an element a loop walks, of a module binding",
			src:     "let all = [[1]]\n\nfn f() Int {\n  mut n = 0\n  for row in all {\n    n =+ give(row)\n  }\n  n\n}\n",
			message: "`row` is an element of the list a `for` loop walks and cannot be given to an `own` parameter",
			help:    "pass `row.copy()`",
		},
		{
			name:    "an element a loop walks, of a field",
			src:     "struct W {\n  rows: [[Int]],\n}\n\nimpl W {\n  fn f() Int {\n    mut n = 0\n    for row in self.rows {\n      n =+ give(row)\n    }\n    n\n  }\n}\n",
			message: "`row` is an element of the list a `for` loop walks and cannot be given to an `own` parameter",
			help:    "pass `row.copy()`",
		},
		{
			// `own` would not match the type `observe` gives it.
			name:    "a parameter of a closure whose type is given",
			src:     "fn f() Int {\n  observe(fn(xs: [Int]) Int { give(xs) })\n}\n",
			message: "`xs` belongs to the caller and cannot be given to an `own` parameter",
			help:    "pass `xs.copy()`",
		},
		{
			name:    "a capture of the enclosing function",
			src:     "fn f() Int {\n  let ys = [1]\n  let g = fn() Int { give(ys) }\n  g()\n}\n",
			message: "`ys` belongs to the enclosing function and cannot be given to an `own` parameter",
			help:    "pass `ys.copy()`",
		},
		{
			name:    "a module binding",
			src:     "let names = [1]\n\nfn f() Int {\n  give(names)\n}\n",
			message: "`names` is a module binding and cannot be given to an `own` parameter",
			help:    "pass `names.copy()`",
		},
		{
			name:    "an entry a loop walks",
			src:     "fn f() Int {\n  let m = [\"k\": [1]]\n  mut n = 0\n  for k, v in m {\n    n =+ give(v)\n  }\n  n\n}\n",
			message: "`v` is an entry of the map a `for` loop walks and cannot be given to an `own` parameter",
			help:    "pass `v.copy()`, or walk the map with `for own` and write `move v`",
		},
		{
			name:    "an entry a loop walks, through a borrow",
			src:     "fn f() Int {\n  let m = [\"k\": [1]]\n  let mm = &m\n  mut n = 0\n  for k, v in mm {\n    n =+ give(v)\n  }\n  n\n}\n",
			message: "`v` is an entry of the map a `for` loop walks and cannot be given to an `own` parameter",
			help:    "pass `v.copy()`",
		},
		{
			name:    "a pattern's name for part of a parameter the caller keeps",
			src:     "fn f(m: [Int]?) Int {\n  match m {\n    xs => give(xs),\n    _ => 0,\n  }\n}\n",
			message: "`xs` is part of `m`, which belongs to the caller, and cannot be given to an `own` parameter",
			help:    "pass `xs.copy()`",
		},
		{
			name:    "a pattern's name for part of a module binding",
			src:     "let found: [Int]? = Maybe::new([1])\n\nfn f() Int {\n  match found {\n    xs => give(xs),\n    _ => 0,\n  }\n}\n",
			message: "`xs` is part of `found`, which is a module binding, and cannot be given to an `own` parameter",
			help:    "pass `xs.copy()`",
		},
		{
			name:    "a pattern's name for part of a binding the function owns",
			src:     "fn f() Int {\n  let m: [Int]? = Maybe::new([1])\n  match m {\n    xs => give(xs),\n    _ => 0,\n  }\n}\n",
			message: "`xs` is passed to an `own` parameter without `move`",
			help:    "write `move xs`: the function takes ownership of it",
		},
		{
			name:    "a parameter declared own",
			src:     "fn f(own body: [Int]) Int {\n  give(body)\n}\n",
			message: "`body` is passed to an `own` parameter without `move`",
			help:    "write `move body`: the function takes ownership of it",
		},
		{
			name:    "an element a `for own` loop walks",
			src:     "fn f(own rows: [[Int]]) Int {\n  mut n = 0\n  for own row in rows {\n    n =+ give(row)\n  }\n  n\n}\n",
			message: "`row` is passed to an `own` parameter without `move`",
			help:    "write `move row`: the function takes ownership of it",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			diagnostics := checkSingleOwner(t, ownershipMarkerDecls+"\n"+tt.src)
			if len(diagnostics) != 1 || diagnostics[0].Message != tt.message {
				t.Fatalf("diagnostics = %v, want %q", diagnostics, tt.message)
			}
			if diagnostics[0].Primary.Message != tt.help {
				t.Errorf("label = %q, want %q", diagnostics[0].Primary.Message, tt.help)
			}
			if diagnostics[0].Code != checker.DiagnosticCodeOwnershipMarker {
				t.Fatalf("code = %q", diagnostics[0].Code)
			}
			name := strings.Split(tt.message, "`")[1]
			collected := checkSource(t, ownershipMarkerDecls+"\n"+tt.src)
			if want := "`" + name + "` is passed to an `own` parameter without `move`"; len(collected) != 1 || collected[0].Message != want {
				t.Fatalf("with the collector: diagnostics = %v, want %q", collected, want)
			}
		})
	}
}

// checkSingleOwner checks source as part of a project that turns the
// collector off.
func checkSingleOwner(t *testing.T, source string) []checker.Diagnostic {
	t.Helper()
	result := parse.Parse([]byte(source), "test.ard")
	if len(result.Errors) > 0 {
		t.Fatalf("parse errors: %v", result.Errors)
	}
	c := checker.New("test.ard", result.Program, nil, checker.CheckOptions{SingleOwnerValues: true})
	c.Check()
	return c.Diagnostics()
}
