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

// A built-in method that keeps what it is given, as `push` does, takes a
// binding without `move`: without the collector the binding is moved by
// the call, and `move` is written only for an `own` parameter. The message
// says so rather than that the caller keeps the value. A method that does
// not keep its argument, and a function's parameter declared without
// `own`, still say the caller keeps it.
func TestMoveGivenToABuiltInMethodThatKeepsIt(t *testing.T) {
	tests := []struct {
		name, body    string
		message, help string
	}{
		{
			name:    "push",
			body:    "let xs: &mut [[Int]] = &mut []\n  let x = [1]\n  xs.push(move x)",
			message: "`move` is given to `push`, which takes its argument without it",
			help:    "remove `move`: `push` takes `x` without it",
		},
		{
			name:    "prepend",
			body:    "let xs: &mut [[Int]] = &mut []\n  let x = [1]\n  xs.prepend(move x)",
			message: "`move` is given to `prepend`, which takes its argument without it",
			help:    "remove `move`: `prepend` takes `x` without it",
		},
		{
			name:    "a list's set",
			body:    "let xs: &mut [[Int]] = &mut [[2]]\n  let x = [1]\n  xs.set(0, move x)",
			message: "`move` is given to `set`, which takes its argument without it",
			help:    "remove `move`: `set` takes `x` without it",
		},
		{
			name:    "a map's set, key and value",
			body:    "let m: &mut [Str: [Int]] = &mut [:]\n  let k = \"k\"\n  let x = [1]\n  m.set(move k, x)",
			message: "`move` is given to `set`, which takes its argument without it",
			help:    "remove `move`: `set` takes `k` without it",
		},
		{
			name:    "a Maybe's set",
			body:    "mut held: [Int]? = Maybe::new()\n  let m = &mut held\n  let x = [1]\n  m.set(move x)",
			message: "`move` is given to `set`, which takes its argument without it",
			help:    "remove `move`: `set` takes `x` without it",
		},
		{
			name:    "a slice's set",
			body:    "mut xs = [[2]]\n  let v = &mut xs.slice(start: 0).expect(\"s\")\n  let x = [1]\n  v.set(0, move x)",
			message: "`move` is given to `set`, which takes its argument without it",
			help:    "remove `move`: `set` takes `x` without it",
		},
		{
			name:    "a channel's send",
			body:    "let ch = Chan::new<[Int]>(1)\n  let x = [1]\n  ch.send(move x)",
			message: "`move` is given to `send`, which takes its argument without it",
			help:    "remove `move`: `send` takes `x` without it",
		},
		{
			name:    "a method that does not keep its argument",
			body:    "let xs = [1]\n  let i = 0\n  let _ = xs.at(move i)",
			message: "`move` is given to a parameter that does not take ownership",
			help:    "remove `move`: the caller keeps this value",
		},
		{
			name:    "a parameter declared without own",
			body:    "let xs = [1]\n  read(move xs)",
			message: "`move` is given to a parameter that does not take ownership",
			help:    "remove `move`: the caller keeps this value",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			diagnostics := checkSingleOwner(t, ownershipMarkerDecls+"\nfn main() {\n  "+tt.body+"\n}\n")
			if len(diagnostics) != 1 || diagnostics[0].Message != tt.message {
				t.Fatalf("diagnostics = %v, want %q", diagnostics, tt.message)
			}
			if diagnostics[0].Primary.Message != tt.help {
				t.Errorf("label = %q, want %q", diagnostics[0].Primary.Message, tt.help)
			}
			if diagnostics[0].Code != checker.DiagnosticCodeOwnershipMarker {
				t.Fatalf("code = %q", diagnostics[0].Code)
			}
			// With the collector the caller keeps the value too.
			collected := checkSource(t, ownershipMarkerDecls+"\nfn main() {\n  "+tt.body+"\n}\n")
			if want := "`move` is given to a parameter that does not take ownership"; len(collected) != 1 || collected[0].Message != want {
				t.Fatalf("with the collector: diagnostics = %v, want %q", collected, want)
			}
		})
	}
}

// Advice to remove a `move` a built-in method does not need, to walk a
// list with `for own`, or to declare a parameter `own`, builds only while
// the binding is not used again, the function is not used as a value, and
// the binding is not given up in a loop it is declared outside of. Each
// case here breaks one of those, so the advice is the copy alone, which
// builds; its twin keeps the other way out. At c5742b3f and e1a912aa each
// gave advice that, followed, failed with another error.
func TestAdviceThatHoldsOnlyWhileABindingIsNotUsedAgain(t *testing.T) {
	const decls = ownershipMarkerDecls + `fn keepl(own xs: [Str]) Int {
  xs.size()
}

let G = ["g {1}"]

`
	tests := []struct{ name, src, help string }{
		{"for own, the list used after the loop", `fn f() Int {
  let ls = [["a {1}"], ["b"]]
  for xs in ls {
    keepl(xs)
  }
  ls.size()
}`, "pass `xs.copy()`"},
		{"for own, the list changed after the loop", `fn f() {
  mut ls = [["a {1}"], ["b"]]
  for xs in ls {
    keepl(xs)
  }
  ls.push(["c"])
}`, "pass `xs.copy()`"},
		{"for own, the list used in the loop", `fn f() Int {
  let ls = [["a {1}"], ["b"]]
  mut n = 0
  for xs in ls {
    n =+ keepl(xs) + ls.size()
  }
  n
}`, "pass `xs.copy()`"},
		{"for own, in a loop the list is declared outside of", `fn f() Int {
  let ls = [["a {1}"], ["b"]]
  mut n = 0
  for i in 0..2 {
    for xs in ls {
      n =+ keepl(xs)
    }
  }
  n
}`, "pass `xs.copy()`"},
		{"for own, the list not used again", `fn f() Int {
  let ls = [["a {1}"], ["b"]]
  mut n = 0
  for xs in ls {
    n =+ keepl(xs)
  }
  n
}`, "pass `xs.copy()`, or walk the list with `for own` and write `move xs`"},
		{"own, of a function used as a value", `fn g(xs: [Str]) Int {
  keepl(xs)
}

fn applyl(f: fn([Str]) Int) Int {
  f(["a {1}"])
}

fn f() Int {
  applyl(g)
}`, "pass `xs.copy()`"},
		{"own, of a function used as a value before it", `fn applyl(f: fn([Str]) Int) Int {
  f(["a {1}"])
}

fn f() Int {
  applyl(g)
}

fn g(xs: [Str]) Int {
  keepl(xs)
}`, "pass `xs.copy()`"},
		{"own, of a function only called", `fn g(xs: [Str]) Int {
  keepl(xs)
}

fn f() Int {
  g(["a {1}"])
}`, "pass `xs.copy()`, or declare the parameter `own` and write `move xs`"},
		{"remove move, a parameter", `fn f(x: [Str]) Int {
  mut ls: [[Str]] = []
  ls.push(move x)
  ls.size()
}`, "pass `x.copy()`: `push` takes its argument without `move`"},
		{"remove move, a module binding", `fn f() Int {
  mut ls: [[Str]] = []
  ls.push(move G)
  ls.size()
}`, "pass `G.copy()`: `push` takes its argument without `move`"},
		{"remove move, an element a loop walks", `fn f() Int {
  mut ls: [[Str]] = []
  let src = [["a {1}"]]
  for x in src {
    ls.push(move x)
  }
  ls.size()
}`, "pass `x.copy()`: `push` takes its argument without `move`"},
		{"remove move, a binding used after", `fn f() Int {
  mut ls: [[Str]] = []
  let x = ["a {1}"]
  ls.push(move x)
  ls.size() + x.size()
}`, "pass `x.copy()`: `push` takes its argument without `move`"},
		{"remove move, a capture", `fn f() Int {
  mut ls: [[Str]] = []
  let x = ["a {1}"]
  let c = fn() Int {
    ls.push(move x)
    1
  }
  c()
}`, "pass `x.copy()`: `push` takes its argument without `move`"},
		{"remove move, in a loop the binding is declared outside of", `fn f() Int {
  mut ls: [[Str]] = []
  let x = ["a {1}"]
  for i in 0..2 {
    ls.push(move x)
  }
  ls.size()
}`, "pass `x.copy()`: `push` takes its argument without `move`"},
		{"remove move, a binding not used again", `fn f() Int {
  mut ls: [[Str]] = []
  let x = ["a {1}"]
  ls.push(move x)
  ls.size()
}`, "remove `move`: `push` takes `x` without it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			diagnostics := checkSingleOwner(t, decls+tt.src+"\n")
			if len(diagnostics) == 0 {
				t.Fatalf("no diagnostics")
			}
			if diagnostics[0].Primary.Message != tt.help {
				t.Errorf("label = %q, want %q (%s)", diagnostics[0].Primary.Message, tt.help, diagnostics[0].Message)
			}
		})
	}
}
