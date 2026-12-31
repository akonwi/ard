package ownership

import (
	"sort"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/air"
)

func TestPlan(t *testing.T) {
	program := lowerForTest(t, `struct Bag {
  items: [Int],
}

fn take(own xs: [Int]) Int {
  xs.size()
}

fn work(own given: [Int], lent: [Int], n: Int) Bag {
  let made = [n]
  let copied = lent.copy()
  let pointer = &made
  let rows = [[1], [2]]
  mut total = pointer.size() + take(move copied)
  for row in rows {
    total =+ row.size()
  }
  total =+ match rows.at(0) {
    first => first.size(),
    _ => 0,
  }
  let keep = fn() Int { n }
  total =+ keep()
  Bag{items: given}
}
`)
	diagnostics, plan := CheckWithPlan(program, Options{})
	if len(diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics: %v", moveLines(diagnostics))
	}
	var work *air.Function
	for i := range program.Functions {
		if program.Functions[i].Name == "work" {
			work = &program.Functions[i]
		}
	}
	facts := plan.Functions[work]
	if work == nil || facts == nil {
		t.Fatal("no plan for work")
	}
	names := func(locals []air.LocalID) string {
		out := make([]string, len(locals))
		for i, local := range locals {
			out[i] = work.Locals[local].Name
		}
		sort.Strings(out)
		return strings.Join(out, " ")
	}

	// A binding the function declares, or an `own` parameter, owns its value
	// when that value holds storage; a function value counts, because a
	// closure has an environment. A parameter that is not `own`, a pointer,
	// a number, a loop variable, and a name bound by a pattern over an
	// element do not.
	var owners []air.LocalID
	for local := range facts.Owners {
		owners = append(owners, local)
	}
	if got, want := names(owners), "copied given keep made rows"; got != want {
		t.Errorf("owners = %q, want %q", got, want)
	}

	// `copied` is given to take and `given` is stored in the result.
	var moved []air.LocalID
	for expr, locals := range facts.Moves {
		if expr.Kind != air.ExprLoadLocal {
			t.Errorf("unexpected moving expression kind %d", expr.Kind)
		}
		moved = append(moved, locals...)
	}
	if got, want := names(moved), "copied given"; got != want {
		t.Errorf("moved = %q, want %q", got, want)
	}
}

func TestPlanTemporaries(t *testing.T) {
	program := lowerForTest(t, `struct Bag {
  items: [Int],
}

fn make() [Int] {
  [1, 2]
}

fn sum(xs: [Int]) Int {
  xs.size()
}

fn take(own xs: [Int]) Int {
  xs.size()
}

fn work() Int {
  let kept = make()
  make()
  let n = sum(make()) + make().size() + take(make())
  let boxed = &mut Bag{items: make()}
  for x in make() {
    sum([x])
  }
  let wrapped: [Int]? = Maybe::new(make())
  n + kept.size() + boxed.items.size() + wrapped.or([]).size()
}
`)
	diagnostics, plan := CheckWithPlan(program, Options{})
	if len(diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics: %v", moveLines(diagnostics))
	}
	var work *air.Function
	for i := range program.Functions {
		if program.Functions[i].Name == "work" {
			work = &program.Functions[i]
		}
	}
	facts := plan.Functions[work]
	if work == nil || facts == nil {
		t.Fatal("no plan for work")
	}

	// A temporary is a new value nothing takes: a discarded result, an
	// argument to a parameter that is not `own`, the subject of a method, a
	// list built in an argument, and the fallback of an `or` whose result is
	// only read. A value that is bound, given to an `own` parameter, put in a
	// cell or a wrapper that is bound, or walked by a loop has an owner and
	// is not one.
	kinds := map[air.ExprKind]int{}
	for expr := range facts.Temporaries {
		kinds[expr.Kind]++
	}
	if kinds[air.ExprCall] != 3 || kinds[air.ExprMakeList] != 2 || len(facts.Temporaries) != 5 {
		t.Errorf("temporaries by kind = %v, want 3 calls and 2 lists", kinds)
	}

	// The list the loop walks is held by a binding the compiler made, which
	// owns it.
	owners := 0
	for local := range facts.Owners {
		if !isSourceBinding(work, local) {
			owners++
		}
	}
	if owners != 1 {
		t.Errorf("found %d compiler-made owners, want 1", owners)
	}
}

// A function that returns a value is adapted where one returning nothing is
// expected. The adapter is the compiler's own value: it borrows the function
// it adapts and is freed after the statement, unless the adapted function is
// new or is kept, in which case the adapter owns it.
func TestPlanAdaptedFunctions(t *testing.T) {
	const prelude = `struct Hook {
  run: fn(Int),
}

fn each(xs: [Int], f: fn(Int)) {
  for x in xs {
    f(x)
  }
}

fn keep(own f: fn(Int)) Hook {
  Hook{run: f}
}

fn double(n: Int) Int {
  n * 2
}
`
	tests := []struct {
		name      string
		body      string
		owning    bool
		temporary bool
	}{
		{
			name:      "binding lent to a call",
			body:      "let twice = fn(n: Int) Int { n * 2 }\n  each([1], twice)\n  twice(1)",
			temporary: true,
		},
		{
			name:      "new closure lent to a call",
			body:      "each([1], fn(n: Int) Int { n * 2 })\n  0",
			owning:    true,
			temporary: true,
		},
		{
			name:      "named function lent to a call",
			body:      "each([1], double)\n  0",
			temporary: true,
		},
		{
			name:   "binding given to a call that keeps it",
			body:   "let twice = fn(n: Int) Int { n * 2 }\n  let hook = keep(move twice)\n  hook.run(1)\n  0",
			owning: true,
		},
		{
			name:   "new closure stored in a value",
			body:   "let hook = Hook{run: fn(n: Int) Int { n * 2 }}\n  hook.run(1)\n  0",
			owning: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program := lowerForTest(t, prelude+"\nfn work() Int {\n  "+tt.body+"\n}\n")
			diagnostics, plan := CheckWithPlan(program, Options{})
			if len(diagnostics) != 0 {
				t.Fatalf("unexpected diagnostics: %v", moveLines(diagnostics))
			}
			var work *air.Function
			for i := range program.Functions {
				if program.Functions[i].Name == "work" {
					work = &program.Functions[i]
				}
			}
			if work == nil || plan.Functions[work] == nil {
				t.Fatal("no plan for work")
			}
			facts := plan.Functions[work]
			adapters := 0
			eachExpr(&work.Body, func(e *air.Expr) {
				if e.Kind != air.ExprDiscardingFunctionCoercion {
					return
				}
				adapters++
				if got := facts.Owning[e]; got != tt.owning {
					t.Errorf("adapter owns what it adapts = %v, want %v", got, tt.owning)
				}
				if got := facts.Temporaries[e]; got != tt.temporary {
					t.Errorf("adapter is freed after the statement = %v, want %v", got, tt.temporary)
				}
			})
			if adapters != 1 {
				t.Fatalf("found %d adapters, want 1", adapters)
			}
		})
	}
}

// A new value that nothing takes is freed when its statement is done, also
// when it is the value of a conditional or of `try`, or is put in a trait
// value or a dynamically typed value only for the statement.
func TestPlanWrappedTemporaries(t *testing.T) {
	const prelude = `use go:fmt

trait Shape {
  fn area() Int
}

struct Strip {
  cells: [Int],
}

impl Shape for Strip {
  fn area() Int {
    self.cells.size()
  }
}

fn build(n: Int) [Int] {
  [n]
}

fn parse(n: Int) [Int]!Str {
  Result::ok([n])
}

fn count(xs: [Int]) Int {
  xs.size()
}

fn peek(xs: &[Int]) Int {
  xs.size()
}

fn measure(shape: Shape) Int {
  shape.area()
}

fn show(value: Any) Int {
  1
}

fn ticker(n: Int) Chan<Int> {
  let ticks = Chan::new<Int>(1)
  ticks.send(n)
  ticks
}
`
	tests := []struct {
		name string
		body string
		// temporaries and owning count the expressions of each kind that
		// the plan marks.
		temporaries map[air.ExprKind]int
		owning      map[air.ExprKind]int
		lent        int
	}{
		{
			name:        "new value a call is given a pointer to",
			body:        "Result::ok(peek(&build(n)) + peek(&mut [n]))",
			temporaries: map[air.ExprKind]int{air.ExprCall: 1, air.ExprMakeList: 1},
			lent:        2,
		},
		{
			name: "new value a binding keeps a pointer to",
			body: "let cell = &mut build(n)\n  Result::ok(peek(cell))",
		},
		{
			name:        "arms of a conditional read in place",
			body:        "let xs = [n]\n  let size = count(match n > 0 {\n    true => build(n),\n    false => xs,\n  })\n  Result::ok(size)",
			temporaries: map[air.ExprKind]int{air.ExprCall: 1},
		},
		{
			name:        "value of try that nothing takes",
			body:        "try parse(n)\n  Result::ok(0)",
			temporaries: map[air.ExprKind]int{air.ExprTryResult: 1},
		},
		{
			name:        "string made from a list of bytes",
			body:        "let bytes = \"ab\".bytes()\n  Result::ok(Str::from(bytes).size() + n)",
			temporaries: map[air.ExprKind]int{air.ExprScalarConvert: 1},
		},
		{
			name:        "string a function outside the program made",
			body:        "Result::ok(fmt::Sprint(n).size() + n)",
			temporaries: map[air.ExprKind]int{air.ExprForeignCall: 1},
		},
		{
			name: "number converted to another number type",
			body: "let wide = Int64::from(n)\n  Result::ok(Int::try(wide).or(0))",
		},
		{
			name: "value of try that is bound",
			body: "let xs = try parse(n)\n  Result::ok(xs.size())",
		},
		{
			name:        "new value lent as a trait value",
			body:        "Result::ok(measure(Strip{cells: [n]}))",
			temporaries: map[air.ExprKind]int{air.ExprTraitUpcast: 1},
			owning:      map[air.ExprKind]int{air.ExprTraitUpcast: 1},
		},
		{
			name: "binding lent as a trait value",
			body: "let strip = Strip{cells: [n]}\n  Result::ok(measure(strip) + strip.cells.size())",
		},
		{
			name:        "channel made for one arm of a select",
			body:        "select {\n    ticker(n).recv() => Result::ok(1),\n    _ => Result::ok(0),\n  }",
			temporaries: map[air.ExprKind]int{air.ExprCall: 1},
		},
		{
			name: "binding waited on by an arm of a select",
			body: "let ticks = ticker(n)\n  select {\n    ticks.recv() => Result::ok(1),\n    _ => Result::ok(0),\n  }",
		},
		{
			name:        "new value lent as a dynamically typed value",
			body:        "Result::ok(show(build(n)))",
			temporaries: map[air.ExprKind]int{air.ExprInterfaceConversion: 1},
			owning:      map[air.ExprKind]int{air.ExprInterfaceConversion: 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program := lowerForTest(t, prelude+"\nfn work(n: Int) Int!Str {\n  "+tt.body+"\n}\n")
			diagnostics, plan := CheckWithPlan(program, Options{})
			if len(diagnostics) != 0 {
				t.Fatalf("unexpected diagnostics: %v", moveLines(diagnostics))
			}
			var work *air.Function
			for i := range program.Functions {
				if program.Functions[i].Name == "work" {
					work = &program.Functions[i]
				}
			}
			if work == nil || plan.Functions[work] == nil {
				t.Fatal("no plan for work")
			}
			facts := plan.Functions[work]
			temporaries, owning := map[air.ExprKind]int{}, map[air.ExprKind]int{}
			lent := 0
			eachExpr(&work.Body, func(e *air.Expr) {
				if facts.Temporaries[e] {
					temporaries[e.Kind]++
				}
				if facts.Owning[e] {
					owning[e.Kind]++
				}
				if facts.Lent[e] {
					lent++
				}
			})
			if lent != tt.lent {
				t.Errorf("pointers to a value the statement keeps = %d, want %d", lent, tt.lent)
			}
			compare := func(what string, got, want map[air.ExprKind]int) {
				for kind, n := range want {
					if got[kind] != n {
						t.Errorf("%s of kind %d = %d, want %d", what, kind, got[kind], n)
					}
				}
				for kind, n := range got {
					if _, ok := want[kind]; !ok {
						t.Errorf("unexpected %d %s of kind %d", n, what, kind)
					}
				}
			}
			compare("temporaries", temporaries, tt.temporaries)
			compare("owning values", owning, tt.owning)
		})
	}
}

// A Maybe of a type that contains it keeps its value in storage of its own.
// The plan says which expressions make a Maybe that owns that storage, and
// which take a Maybe apart and leave the storage with nothing to hold it.
func TestPlanMaybesThatKeepTheirValueElsewhere(t *testing.T) {
	const prelude = `struct Node {
  value: Int,
  next: Node?,
}

fn cons(value: Int) Node {
  Node{value: value, next: Maybe::new()}
}

fn find(n: Int) Node? {
  Maybe::new(cons(n))
}

fn length(node: Node?) Int {
  match node {
    found => 1 + length(found.next),
    _ => 0,
  }
}
`
	tests := []struct {
		name      string
		body      string
		owning    map[air.ExprKind]int
		unwrapped map[air.ExprKind]int
	}{
		{
			name:   "a new value wrapped",
			body:   "let held = Maybe::new(cons(n))\n  Maybe::new(length(held))",
			owning: map[air.ExprKind]int{air.ExprMakeMaybeSome: 1},
		},
		{
			name: "a binding wrapped to be read",
			body: "let node = cons(n)\n  Maybe::new(length(Maybe::new(node)) + node.value)",
		},
		{
			name:   "a binding wrapped and stored",
			body:   "let node = cons(n)\n  let pair = Node{value: n, next: Maybe::new(node)}\n  Maybe::new(pair.value)",
			owning: map[air.ExprKind]int{air.ExprMakeMaybeSome: 1},
		},
		{
			name:      "a value taken out of a new Maybe",
			body:      "let node = find(n).expect(\"there\")\n  Maybe::new(node.value)",
			unwrapped: map[air.ExprKind]int{air.ExprMaybeExpect: 1},
		},
		{
			// The value is new, and kept until the statement is done; the
			// Maybe it came out of is done with where it is unwrapped.
			name:      "a value read out of a new Maybe",
			body:      "Maybe::new(find(n).expect(\"there\").value)",
			unwrapped: map[air.ExprKind]int{air.ExprMaybeExpect: 1},
		},
		{
			name:      "a value taken out of a binding",
			body:      "let found = find(n)\n  let node = found.or(cons(n))\n  Maybe::new(node.value)",
			unwrapped: map[air.ExprKind]int{air.ExprMaybeOr: 1},
		},
		{
			name: "a value read out of a binding",
			body: "let found = find(n)\n  Maybe::new(found.expect(\"there\").value + length(found))",
		},
		{
			name:      "the value of try that is bound",
			body:      "let node = try find(n)\n  Maybe::new(node.value)",
			unwrapped: map[air.ExprKind]int{air.ExprTryMaybe: 1},
		},
		{
			name:      "the value of try on a new Maybe that is read",
			body:      "Maybe::new((try find(n)).value)",
			unwrapped: map[air.ExprKind]int{air.ExprTryMaybe: 1},
		},
		{
			name: "the value of try on a binding that is read",
			body: "let found = find(n)\n  Maybe::new((try found).value + length(found))",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program := lowerForTest(t, prelude+"\nfn work(n: Int) Int? {\n  "+tt.body+"\n}\n")
			diagnostics, plan := CheckWithPlan(program, Options{})
			if len(diagnostics) != 0 {
				t.Fatalf("unexpected diagnostics: %v", moveLines(diagnostics))
			}
			var work *air.Function
			for i := range program.Functions {
				if program.Functions[i].Name == "work" {
					work = &program.Functions[i]
				}
			}
			if work == nil || plan.Functions[work] == nil {
				t.Fatal("no plan for work")
			}
			facts := plan.Functions[work]
			owning, unwrapped := map[air.ExprKind]int{}, map[air.ExprKind]int{}
			eachExpr(&work.Body, func(e *air.Expr) {
				if facts.Owning[e] {
					owning[e.Kind]++
				}
				if facts.Unwrapped[e] {
					unwrapped[e.Kind]++
				}
			})
			// The Maybe the function returns wraps a number.
			owning[air.ExprMakeMaybeSome]--
			if owning[air.ExprMakeMaybeSome] == 0 {
				delete(owning, air.ExprMakeMaybeSome)
			}
			compare := func(what string, got, want map[air.ExprKind]int) {
				for kind, n := range want {
					if got[kind] != n {
						t.Errorf("%s of kind %d = %d, want %d", what, kind, got[kind], n)
					}
				}
				for kind, n := range got {
					if _, ok := want[kind]; !ok {
						t.Errorf("unexpected %d %s of kind %d", n, what, kind)
					}
				}
			}
			compare("owning values", owning, tt.owning)
			compare("unwrapped values", unwrapped, tt.unwrapped)
		})
	}
}

// A binding declared in a block is done with when the block ends, unless the
// block's value may refer to it or deferred work reads it.
func TestPlanScopedBindings(t *testing.T) {
	const prelude = `fn build(n: Int) [Int] {
  [n]
}

fn note(n: Int) {}
`
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "bindings of a branch",
			body: "mut total = 0\n  if n > 0 {\n    let made = build(n)\n    let size = made.size()\n    total =+ size\n  }\n  total",
			want: "made size",
		},
		{
			name: "bindings of a loop body",
			body: "mut total = 0\n  for i in n {\n    let made = build(i)\n    total =+ made.size()\n  }\n  total",
			want: "i made",
		},
		{
			name: "a value that leaves its block takes nothing with it",
			body: "let kept = match n > 0 {\n    true => {\n      let made = build(n)\n      let spare = build(n)\n      note(spare.size())\n      made\n    },\n    false => build(0),\n  }\n  kept.size()",
			want: "made spare",
		},
		{
			name: "a block whose value is a pointer keeps its bindings",
			body: "let first = [n]\n  let view = match n > 0 {\n    true => {\n      let made = build(n)\n      note(made.size())\n      &first\n    },\n    false => &first,\n  }\n  view.size()",
		},
		{
			name: "a binding that deferred work reads outlasts its block",
			body: "mut total = 0\n  if n > 0 {\n    let held = build(n)\n    let spare = build(n)\n    defer note(held.size())\n    total =+ spare.size()\n  }\n  total",
			want: "spare",
		},
		{
			name: "the function's own bindings are left to its return",
			body: "let made = build(n)\n  made.size()",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program := lowerForTest(t, prelude+"\nfn work(n: Int) Int {\n  "+tt.body+"\n}\n")
			diagnostics, plan := CheckWithPlan(program, Options{})
			if len(diagnostics) != 0 {
				t.Fatalf("unexpected diagnostics: %v", moveLines(diagnostics))
			}
			var work *air.Function
			for i := range program.Functions {
				if program.Functions[i].Name == "work" {
					work = &program.Functions[i]
				}
			}
			if work == nil || plan.Functions[work] == nil {
				t.Fatal("no plan for work")
			}
			var names []string
			for _, locals := range plan.Functions[work].Scoped {
				for _, local := range locals {
					if isSourceBinding(work, local) {
						names = append(names, work.Locals[local].Name)
					}
				}
			}
			sort.Strings(names)
			if got := strings.Join(names, " "); got != tt.want {
				t.Errorf("bindings that end with their block = %q, want %q", got, tt.want)
			}
		})
	}
}

// The elements a destructuring names are taken out of the tuple the compiler
// keeps, which goes on owning the rest: what is copied out of it, and what
// nothing names.
func TestPlanEmptiesTheTakenPartsOfATuple(t *testing.T) {
	const prelude = `
fn pair(n: Int) ([Int], Str) {
  ([n], "s")
}

fn lists(n: Int) ([Int], [Int]) {
  ([n], [n])
}
`
	tests := []struct {
		name    string
		body    string
		emptied int
	}{
		{name: "one element moves and one is copied", body: "let xs, s = pair(n)\n  xs.size() + s.size()", emptied: 1},
		{name: "the element that moves is not named", body: "let _, s = pair(n)\n  s.size()"},
		{name: "the element that is copied is not named", body: "let xs, _ = pair(n)\n  xs.size()", emptied: 1},
		{name: "both elements move", body: "let xs, ys = lists(n)\n  xs.size() + ys.size()", emptied: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program := lowerForTest(t, prelude+"\nfn work(n: Int) Int {\n  "+tt.body+"\n}\n")
			diagnostics, plan := CheckWithPlan(program, Options{})
			if len(diagnostics) != 0 {
				t.Fatalf("unexpected diagnostics: %v", moveLines(diagnostics))
			}
			var work *air.Function
			for i := range program.Functions {
				if program.Functions[i].Name == "work" {
					work = &program.Functions[i]
				}
			}
			if work == nil || plan.Functions[work] == nil {
				t.Fatal("no plan for work")
			}
			facts := plan.Functions[work]
			emptied := 0
			eachExpr(&work.Body, func(e *air.Expr) {
				if facts.Emptied[e] {
					emptied++
				}
			})
			if emptied != tt.emptied {
				t.Errorf("parts taken out of the tuple = %d, want %d", emptied, tt.emptied)
			}
			for i, local := range work.Locals {
				if strings.HasSuffix(local.Name, "$tuple") && !facts.Owners[air.LocalID(i)] {
					t.Errorf("the tuple `%s` does not own what is left of it", local.Name)
				}
			}
		})
	}
}

// TestPlanMovesAValueThatCopiesAtItsLastUse checks which reads that take a
// value that copies implicitly are planned as moves, because nothing reads
// the binding afterwards, and which stay copies.
func TestPlanMovesAValueThatCopiesAtItsLastUse(t *testing.T) {
	program := lowerForTest(t, `struct Tok {
  text: Str,
  n: Int,
}

struct Holder {
  tok: Tok,
}

fn make(i: Int) Tok {
  Tok{text: "t{i}", n: i}
}

fn keep(own kept: Tok) Holder {
  Holder{tok: kept}
}

fn text_of(t: &Tok) &Str {
  &t.text
}

fn returned() Tok {
  let a = make(1)
  let b = a
  b
}

fn stored() [Tok] {
  mut list: [Tok] = []
  let a = make(1)
  list.push(a)
  let s = "s"
  list.push(Tok{text: s, n: 1})
  list
}

fn arms(c: Bool) Tok {
  if c {
    let a = make(1)
    a
  } else {
    let b = make(2)
    b
  }
}

fn carried() [Tok] {
  mut list: [Tok] = []
  mut a = make(0)
  for mut i = 0; i < 3; i =+ 1 {
    list.push(a)
    a = make(i)
  }
  list
}

fn read_again() Int {
  mut list: [Tok] = []
  let a = make(1)
  list.push(a)
  a.n
}

fn every_pass() [Tok] {
  mut list: [Tok] = []
  let a = make(1)
  for mut i = 0; i < 3; i =+ 1 {
    list.push(a)
  }
  list
}

fn pointed() Str {
  mut list: [Tok] = []
  let a = make(1)
  let p = text_of(&a)
  list.push(a)
  p.*
}

fn captured() Str {
  mut list: [Tok] = []
  let a = make(1)
  let f = fn() Str { a.text }
  list.push(a)
  f()
}

fn twice() [Holder] {
  mut list: [Holder] = []
  let a = make(1)
  list.push(Holder{tok: a})
  list.push(Holder{tok: a})
  let b = make(2)
  list.push(keep(move b))
  list
}

fn lend_own(a: Tok, own b: Tok) Int {
  a.n + b.n
}

fn nested() Int {
  let a = make(1)
  lend_own(a, {
    a
  })
}

fn deferred() [Tok] {
  mut list: [Tok] = []
  let a = make(1)
  defer {
    a.n
  }
  list.push(a)
  list
}
`)
	diagnostics, plan := CheckWithPlan(program, Options{})
	if len(diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics: %v", moveLines(diagnostics))
	}
	tests := []struct {
		function string
		moved    string
		copied   string
	}{
		// The last use of a binding, returned, bound, stored, or given to
		// an own parameter, moves it.
		{"returned", "a b", ""},
		{"keep", "kept", ""},
		{"stored", "a s", ""},
		{"arms", "a b", ""},
		// Bound again before the loop reads it next.
		{"carried", "a", ""},
		// Read after it is taken, on this pass or the next.
		{"read_again", "", "a"},
		{"every_pass", "", "a"},
		// Something else may read the binding later: a pointer, a closure,
		// or deferred work.
		{"pointed", "", "a"},
		{"captured", "", "a"},
		{"deferred", "", "a"},
		// The first of two takes copies; the second is the last.
		{"twice", "a b", "a"},
		// Taken in a block while the call around it has it on loan.
		{"nested", "", "a"},
	}
	for _, tt := range tests {
		t.Run(tt.function, func(t *testing.T) {
			var fn *air.Function
			for i := range program.Functions {
				if program.Functions[i].Name == tt.function {
					fn = &program.Functions[i]
				}
			}
			facts := plan.Functions[fn]
			if fn == nil || facts == nil {
				t.Fatalf("no plan for %s", tt.function)
			}
			reads := func(exprs map[*air.Expr]bool) string {
				var names []string
				for e := range exprs {
					// The list each function returns moves as any list does.
					if local, ok := localOf(e); ok && fn.Locals[local].Name != "list" {
						names = append(names, fn.Locals[local].Name)
					}
				}
				sort.Strings(names)
				return strings.Join(names, " ")
			}
			moved := map[*air.Expr]bool{}
			for e := range facts.Moves {
				moved[e] = true
			}
			if got := reads(moved); got != tt.moved {
				t.Errorf("moved = %q, want %q", got, tt.moved)
			}
			if got := reads(facts.Copies); got != tt.copied {
				t.Errorf("copied = %q, want %q", got, tt.copied)
			}
		})
	}
}

// A name that reads an element of a type that copies implicitly where its
// collection keeps it copies the element only when the collection is
// changed, moved or done with while the name is still in use.
func TestPlanCopiesANameOnlyWhenWhatItReadsChanges(t *testing.T) {
	const prelude = `fn sink(own xs: [Str]) Int {
  xs.size()
}

fn show(s: Str) {}
`
	tests := []struct {
		name   string
		body   string
		copied []string
	}{
		{
			name: "read before the change",
			body: "mut xs = [\"a\"]\n  let x = xs[0]\n  show(x)\n  xs = [\"b\"]\n  show(xs[0])",
		},
		{
			name:   "read after the change",
			body:   "mut xs = [\"a\"]\n  let x = xs[0]\n  xs = [\"b\"]\n  show(x)",
			copied: []string{"x"},
		},
		{
			name:   "read after a move",
			body:   "let xs = [\"a\"]\n  let x = xs[0]\n  sink(move xs)\n  show(x)",
			copied: []string{"x"},
		},
		{
			name: "read after a read",
			body: "let xs = [\"a\"]\n  let x = xs[0]\n  show(xs[0])\n  show(x)",
		},
		{
			name: "assigned again before it is read",
			body: "mut ys = [\"a\"]\n  mut y = ys[0]\n  for i in [0, 1] {\n    show(y)\n    ys = [\"b\"]\n    y = ys[0]\n  }",
		},
		{
			name:   "assigned again from what it read",
			body:   "mut ys = [\"a\"]\n  mut y = ys[0]\n  for i in [0, 1] {\n    ys = [\"b\"]\n    show(y)\n    y = ys[0]\n  }",
			copied: []string{"y"},
		},
		{
			name:   "a pattern read after the change",
			body:   "mut xs = [\"a\"]\n  match xs.at(0) {\n    s => {\n      xs = [\"b\"]\n      show(s)\n    },\n    _ => (),\n  }",
			copied: []string{"s"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program := lowerForTest(t, prelude+"\nfn work() {\n  "+tt.body+"\n}\n")
			diagnostics, plan := CheckWithPlan(program, Options{})
			if len(diagnostics) != 0 {
				t.Fatalf("unexpected diagnostics: %v", moveLines(diagnostics))
			}
			for i := range program.Functions {
				fn := &program.Functions[i]
				if fn.Name != "work" {
					continue
				}
				var got []string
				for local := range plan.Functions[fn].Copied {
					got = append(got, fn.Locals[local].Name)
				}
				sort.Strings(got)
				if strings.Join(got, ",") != strings.Join(tt.copied, ",") {
					t.Errorf("copied = %v, want %v", got, tt.copied)
				}
			}
		})
	}
}

// A call given a pointer changes only the fields the function may write
// through it, so a name for a part of another field keeps reading in place.
func TestPlanCopiesOnlyWhatACallMayWrite(t *testing.T) {
	const prelude = `struct Store {
  items: [Str],
  hits: Int,
}

fn bump(s: &mut Store) {
  s.hits =+ 1
}

fn renew(s: &mut Store) {
  s.items = ["n"]
}

fn later(s: &mut Store) {
  bump(s)
  renew(s)
}

fn show(s: Str) {}
`
	tests := []struct {
		name   string
		body   string
		copied []string
	}{
		{
			name: "a call that writes another field",
			body: "let x = s.items[0]\n  bump(s)\n  show(x)",
		},
		{
			name:   "a call that writes the field",
			body:   "let x = s.items[0]\n  renew(s)\n  show(x)",
			copied: []string{"x"},
		},
		{
			name:   "a call that writes the field two calls down",
			body:   "let x = s.items[0]\n  later(s)\n  show(x)",
			copied: []string{"x"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program := lowerForTest(t, prelude+"\nfn work(s: &mut Store) {\n  "+tt.body+"\n}\n")
			diagnostics, plan := CheckWithPlan(program, Options{})
			if len(diagnostics) != 0 {
				t.Fatalf("unexpected diagnostics: %v", moveLines(diagnostics))
			}
			for i := range program.Functions {
				fn := &program.Functions[i]
				if fn.Name != "work" {
					continue
				}
				var got []string
				for local := range plan.Functions[fn].Copied {
					got = append(got, fn.Locals[local].Name)
				}
				sort.Strings(got)
				if strings.Join(got, ",") != strings.Join(tt.copied, ",") {
					t.Errorf("copied = %v, want %v", got, tt.copied)
				}
			}
		})
	}
}
