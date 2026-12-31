package native

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/ownership"
)

// A borrow derived from a copy of a pointer is a reader of what the pointer
// points at, not a copy of the pointer: a change made through another copy
// may free what it reads. Only a value that can hold the pointer itself (a
// copy of it, a Maybe of one, a function value that captured one) is still
// right after a change through another copy.
//
// The reviewer's matrix: a closure returning a borrow of an element, or a
// slice, of a list a captured pointer points at; held bare or in a Maybe;
// a copy of the pointer made before or after the closure; one of five
// changes through the copy while the call's result is held. Each program is
// refused, or prints what it prints with the collector and frees
// everything.
func TestResultsOfClosuresOverAPointerAcrossAChangeThroughACopy(t *testing.T) {
	type result struct{ name, typ, body, show string }
	results := []result{
		{"an element", "&Str", "&p[0]", "io::print(r.*)"},
		{"a slice", "Slice<Str>", `p.slice(start: 0).expect("s")`, "io::print(r[0])"},
	}
	type holder struct{ name, decl, call string }
	holders := []holder{
		{"bare", "let f = CLOSURE", "f()"},
		{"in a Maybe", "let mf: (fn() T)? = Maybe::new(CLOSURE)", `mf.expect("f")()`},
	}
	changes := []struct{ name, code string }{
		{"assigned", `q.* = ["z {2}"]`},
		{"emptied", `q.* = []`},
		{"pushed to", `q.push("p {3}")`},
		{"given to a callee that assigns it", `set(q)`},
		{"an element replaced", `q[0] = "w {4}"`},
	}
	for _, r := range results {
		for _, h := range holders {
			for _, before := range []bool{true, false} {
				for _, c := range changes {
					closure := "fn() " + r.typ + " {\n    " + r.body + "\n  }"
					decl := strings.ReplaceAll(strings.ReplaceAll(h.decl, "CLOSURE", closure), "T", r.typ)
					lines := []string{`let p: &mut [Str] = &mut ["a {1}", "b"]`}
					if before {
						lines = append(lines, "let q = p", decl)
					} else {
						lines = append(lines, decl, "let q = p")
					}
					lines = append(lines, "let r = "+h.call, c.code, `let junk = ["x {7}", "y {8}"]`, "io::print(junk[0])", r.show)
					program := soundnessPrelude + `fn set(x: &mut [Str]) {
  x.* = ["s {5}"]
}

fn main() {
  ` + strings.Join(lines, "\n  ") + "\n}\n"
					copy := "after"
					if before {
						copy = "before"
					}
					t.Run(fmt.Sprintf("%s %s, the copy made %s, %s", r.name, h.name, copy, c.name), func(t *testing.T) {
						t.Parallel()
						checkRefusedOrSound(t, program, 0)
					})
				}
			}
		}
	}
}

// The reviewer's four programs, and the other ways a loan is derived from a
// copy of a pointer: an element, a field, a slice or a pattern taken
// through the copy, and a call given the copy. Each derived value reads
// what the pointer points at, and a change through another copy is refused
// while it is in use.
func TestBorrowsDerivedFromAPointerCopy(t *testing.T) {
	const decls = `struct Box {
  items: [Str],
}

fn first(xs: &[Str]) &Str {
  &xs[0]
}

fn set(x: &mut [Str]) {
  x.* = ["s {5}"]
}

fn same(x: &mut [Str]) &mut [Str] {
  x
}

`
	cases := map[string]string{
		"the reviewer's program": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let f = fn() &Str {
    &p[0]
  }
  let r = f()
  let q = p
  q.* = ["z {2}"]`,
		"a Maybe closure, the copy made after": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let mf: (fn() &Str)? = Maybe::new(fn() &Str {
    &p[0]
  })
  let r = mf.expect("f")()
  let q = p
  q.* = ["z {2}"]`,
		"a Maybe closure, the copy made before": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let q = p
  let mf: (fn() &Str)? = Maybe::new(fn() &Str {
    &p[0]
  })
  let r = mf.expect("f")()
  q.* = ["z {2}"]`,
		"a closure bound by a pattern": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let mf: (fn() &Str)? = Maybe::new(fn() &Str {
    &p[0]
  })
  let q = p
  let r = match mf {
    g => g(),
    _ => &p[1],
  }
  q.* = ["z {2}"]`,
		"a borrow of an element through the copy": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let q = p
  let r = &q[0]
  p.* = ["z {2}"]`,
		"a borrow of a field's element through the copy": `let p: &mut Box = &mut Box{items: ["a {1}", "b"]}
  let q = p
  let r = &q.items[0]
  p.items = ["z {2}"]`,
		"a slice through the copy": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let q = p
  let s = q.slice(start: 0).expect("s")
  let r = &s[0]
  p.push("p {3}")
  set(p)`,
		"a call given the copy": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let q = p
  let r = first(q)
  set(p)`,
		"a pattern over a Maybe of the copy": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let m: (&mut [Str])? = Maybe::new(p)
  let r = match m {
    q => &q[0],
    _ => &p[1],
  }
  p.* = ["z {2}"]`,
		"a copy of the pointer itself, read after a change through another": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let q = p
  let mq: (&mut [Str])? = Maybe::new(q)
  p.* = ["z {2}"]
  let r = &mq.expect("q")[0]`,
	}
	// Two steps: a copy of the pointer however it is obtained, then a borrow
	// taken through that copy, held across a change through another copy.
	copies := map[string]string{
		"a closure's result":     "let f = fn() &mut [Str] {\n    p\n  }\n  let c = f()",
		"a function's result":    "let c = same(p)",
		"a Maybe's":              "let m: (&mut [Str])? = Maybe::new(p)\n  let c = m.expect(\"m\")",
		"a pattern name's":       "let m: (&mut [Str])? = Maybe::new(p)\n  let c = match m {\n    v => v,\n    _ => p,\n  }",
		"a block's":              "let c = {\n    let v = p\n    v\n  }",
		"a closure's in a Maybe": "let mf: (fn() &mut [Str])? = Maybe::new(fn() &mut [Str] {\n    p\n  })\n  let c = mf.expect(\"f\")()",
	}
	for how, copy := range copies {
		for _, change := range []string{"let q = p\n  q.* = [\"z {2}\"]", "p.* = [\"z {2}\"]", "set(p)"} {
			cases["a borrow through "+how+" copy, "+strings.Split(change, "\n")[0]] = "let p: &mut [Str] = &mut [\"a {1}\", \"b\"]\n  " + copy + "\n  let r = &c[0]\n  " + change
		}
	}
	for name, body := range cases {
		program := soundnessPrelude + decls + "fn main() {\n  " + body + `
  let junk = ["x {7}", "y {8}"]
  io::print(junk[0])
  io::print(r.*)
}
`
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkRefusedOrSound(t, program, 0)
		})
	}
}

// What a call may return a borrow of is asked of the types at the call: a
// generic function whose result is a bare `$T` returns a borrow, a view or
// a function value when `$T` is one. For `$T` a borrow, a view, a function
// value returning a borrow, a Maybe of a borrow, a struct of strings (no
// borrow at all) and a list, given as a temporary or as a binding then
// changed, through an identity, a wrapper into a Maybe and a writer through
// `&mut $T`, each program is refused, or prints what it prints with the
// collector and frees everything.
func TestGenericResultsInstantiatedToBorrows(t *testing.T) {
	const decls = `fn mk() [Str] {
  ["a {1}", "b {2}", "c"]
}

fn mkc(n: Int) fn() &Str {
  let s = "k {n}"
  fn() &Str {
    &s
  }
}

fn idv(own x: $T) $T {
  x
}

fn wrap(own x: $T) $T? {
  Maybe::new(x)
}

fn put(x: &mut $T, own v: $T) {
  x.* = v
}

`
	type instance struct {
		name, temporary, setup, named, change, show string
	}
	instances := []instance{
		{"a borrow", `&"t {1}"`, `mut s = "a {1}"`, `&s`, `s = "z {2}"`, "io::print(r.*)"},
		{"a view", `mk().slice(start: 1).expect("s")`, `mut xs = ["a {1}", "b {2}"]`, `xs.slice(start: 1).expect("s")`, `xs = ["z {2}"]`, "io::print(r[0])"},
		{"a function value returning a borrow", `mkc(1)`, `mut f = mkc(1)`, `move f`, `f = mkc(2)`, "io::print(r().*)"},
		{"a Maybe of a borrow", `Maybe::new(&"t {1}")`, `mut s = "a {1}"`, `Maybe::new(&s)`, `s = "z {2}"`, `io::print(r.expect("m").*)`},
		{"a struct of strings", `make(1)`, `mut k = make(1)`, `k.copy()`, `k = make(2)`, "io::print(r.text)"},
		{"a list", `mk()`, `mut xs = mk()`, `xs.copy()`, `xs = ["z {2}"]`, "io::print(r[0])"},
	}
	calls := []struct{ name, call, after string }{
		{"through an identity", "idv(ARG)", ""},
		{"wrapped in a Maybe", "wrap(ARG)", `.expect("w")`},
	}
	for _, in := range instances {
		for _, c := range calls {
			for _, named := range []bool{false, true} {
				var lines []string
				arg := in.temporary
				if named {
					lines = append(lines, in.setup)
					arg = in.named
				}
				lines = append(lines, "let r = "+strings.ReplaceAll(c.call, "ARG", arg)+c.after)
				if named {
					lines = append(lines, in.change)
				}
				lines = append(lines, `let junk = ["x {3}", "y {4}", "w {5}"]`, "io::print(junk[0])", in.show)
				program := soundnessPrelude + decls + "fn main() {\n  " + strings.Join(lines, "\n  ") + "\n}\n"
				given := "a temporary"
				if named {
					given = "a binding then changed"
				}
				t.Run(fmt.Sprintf("%s %s, given %s", in.name, c.name, given), func(t *testing.T) {
					t.Parallel()
					checkRefusedOrSound(t, program, 0)
				})
			}
		}
	}
	// A writer through `&mut $T` changes what a name reads in place.
	for name, body := range map[string]string{
		"a list": `mut xs = ["a {1}", "b"]
  let x = xs[0]
  put(&mut xs, ["z {2}"])
  io::print(x)
  io::print(xs[0])`,
		"a struct of strings": `mut k = make(1)
  let x = k.text
  put(&mut k, make(2))
  io::print(x)
  io::print(k.text)`,
	} {
		program := soundnessPrelude + decls + "fn main() {\n  " + body + "\n}\n"
		t.Run("a writer through &mut $T, "+name, func(t *testing.T) {
			t.Parallel()
			checkRefusedOrSound(t, program, 0)
		})
	}
}

// A generic body is checked once for every instantiation, first as if each
// `$T` were a borrow. One that returns what a function value makes of a
// borrow of the body's own binding is sound only for a `$T` that is no
// borrow: a use of it with one is refused where it is made, and a use with
// a plain type is built (TestGenericBodiesUsedWithPlainTypes).
func TestGenericBodiesReturningWhatABorrowMakes(t *testing.T) {
	runRefusedCases(t, []refusedCase{
		{
			name: "a borrow of a local given to a function value",
			program: `fn h(f: fn(&Str) $T) $T {
  let s = "local {1}"
  f(&s)
}

fn main() {
  let id = fn(p: &Str) &Str {
    p
  }
  let r = h(id)
  let junk = ["x {7}", "y {8}", "z {9}"]
  io::print(r.*)
}
`,
			line:    10,
			message: "`h` cannot be used with `$T` as `&mut Str`: with a borrow or a view there, the function returns a borrow of `s`, which does not outlive it",
			stdout:  "local 1\n",
		},
		{
			name: "a view of a local list given to a function value",
			program: `fn h(f: fn(Slice<Str>) $T) $T {
  let xs = ["l {1}", "m {2}"]
  f(xs.slice(start: 0).expect("s"))
}

fn main() {
  let id = fn(s: Slice<Str>) Slice<Str> {
    s
  }
  let r = h(id)
  let junk = ["x {7}", "y {8}", "z {9}"]
  io::print(r[0])
}
`,
			line:    10,
			message: "`h` cannot be used with `$T` as `Slice<Str>`: with a borrow or a view there, the function returns a borrow of `xs`, which does not outlive it",
			stdout:  "l 1\n",
		},
		{
			name: "a borrow of a local made in a block",
			program: `fn h(f: fn(&Str) $T) $T {
  let v = {
    let s = "local {1}"
    f(&s)
  }
  v
}

fn main() {
  let id = fn(p: &Str) &Str {
    p
  }
  let r = h(id)
  let junk = ["x {7}", "y {8}", "z {9}"]
  io::print(r.*)
}
`,
			line:    13,
			message: "`h` cannot be used with `$T` as `&mut Str`: with a borrow or a view there, the function returns a borrow of `s`, which does not outlive it",
			stdout:  "local 1\n",
		},
	})
}

// The bodies TestGenericBodiesReturningWhatABorrowMakes refuses with a
// borrow for `$T` are sound with a type that is no borrow, and built.
func TestGenericBodiesUsedWithPlainTypes(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "what a function value makes of a borrow of a local",
			program: `fn h(f: fn(&Str) $T) $T {
  let s = "local {1}"
  f(&s)
}

fn main() {
  let size = fn(p: &Str) Int {
    p.size()
  }
  let copy = fn(p: &Str) Str {
    p.*
  }
  io::print("{h(size)}")
  io::print(h(copy))
}
`,
			stdout: "7\nlocal 1\n",
		},
		{
			name: "what a function value makes of a view of a local list",
			program: `fn h(f: fn(Slice<Str>) $T) $T {
  let xs = ["l {1}", "m {2}"]
  f(xs.slice(start: 1).expect("s"))
}

fn main() {
  let first = fn(s: Slice<Str>) Str {
    s[0]
  }
  io::print(h(first))
}
`,
			stdout: "m 2\n",
		},
		{
			name: "a list of what it is given",
			program: `fn twice(own x: $T) [$T] {
  [x.copy(), x]
}

fn main() {
  let xs = twice("t {1}")
  io::print(xs[1])
  let ns = twice([1, 2])
  io::print("{ns[0][1]}")
}
`,
			stdout: "t 1\n2\n",
		},
	})
}

// A function given a list by value that hands it to a function value, or
// to a generic function that does, may return a view of it the function
// value made: a call to it borrows the list. Changing the list while the
// view is in use, or giving the call a list nothing keeps, is refused.
// At 647b17ec the first read freed memory.
func TestViewsAFunctionValueMakesOfAListGivenByValue(t *testing.T) {
	const whole = `fn whole(d: [Str]) Slice<Str> {
  d.slice().expect("w")
}

fn mk() [Str] {
  ["m {1}", "n"]
}

`
	for _, apply := range []struct{ name, decl string }{
		{"a function", `fn apply(x: [Str], f: fn([Str]) Slice<Str>) Slice<Str> {
  f(x)
}
`},
		{"a generic function", `fn apply(x: $T, f: fn($T) $U) $U {
  f(x)
}
`},
	} {
		runRefusedCases(t, []refusedCase{
			{
				name: "changed while the view is in use, through " + apply.name,
				program: whole + apply.decl + `
fn main() {
  mut xs = ["a {1}", "b"]
  let s = apply(xs, whole)
  xs = ["z {2}"]
  let junk = ["x {7}", "y {8}"]
  io::print(junk[0])
  io::print(s[0])
}
`,
				line:    16,
				message: "`xs` is assigned while `s` still borrows it",
				stdout:  "x 7\na 1\n",
			},
			{
				name: "given a list nothing keeps, through " + apply.name,
				program: whole + apply.decl + `
fn main() {
  let s = apply(mk(), whole)
  let junk = ["x {7}", "y {8}"]
  io::print(junk[0])
  io::print(s[0])
}
`,
				line:    14,
				message: "the call returns a borrow, and one of its arguments is a value that is gone after this statement",
				stdout:  "x 7\nm 1\n",
			},
		})
	}
	// list::map keeps what the function value returns in the list it
	// makes, which a view cannot be put in.
	program, err := singleOwnerFrontendForTest("main.ard", `use ard/io
use ard/list

fn whole(d: [Str]) Slice<Str> {
  d.slice().expect("w")
}

fn main() {
  mut xs = [["a {1}", "b"], ["c {2}"]]
  let views = list::map(xs, whole)
  xs = [["z {2}"]]
  io::print(views[0][0])
}
`)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	found := ownership.Check(program, ownership.Options{Include: FollowsOwnership})
	const want = "`map` cannot be used with `$B` as `Slice<Str>`: with a borrow or a view there, a value that holds borrows cannot be stored in a collection"
	if len(found) == 0 || found[0].Pos.Line != 10 || !strings.HasPrefix(found[0].Message, want) {
		t.Fatalf("diagnostics: %v\nwant first at line 10: %s", found, want)
	}
}

// A generic function that hands its own type parameter on to one sound only
// for a plain type is sound only for one itself, and so is a closure made
// in it. Each use with a borrow is refused where it is made, and a use
// with a plain type is built.
func TestGenericFunctionsUsingOnesSoundOnlyForPlainTypes(t *testing.T) {
	const decls = `fn h(f: fn(&Str) $T) $T {
  let s = "local {1}"
  f(&s)
}

fn outer(f: fn(&Str) $T) $T {
  h(f)
}

fn later(f: fn(&Str) $T) $T {
  let g = fn() $T {
    h(f)
  }
  g()
}

fn id(p: &Str) &Str {
  p
}

fn size(p: &Str) Int {
  p.size()
}

`
	runRefusedCases(t, []refusedCase{
		{
			name:    "through another generic function",
			program: decls + "fn main() {\n  let r = outer(id)\n  io::print(r.*)\n}\n",
			line:    26,
			message: "`outer` cannot be used with `$T` as `&mut Str`: with a borrow or a view there, `h` cannot be used with `$T` as `$T`: with a borrow or a view there, the function returns a borrow of `s`, which does not outlive it",
			stdout:  "local 1\n",
		},
		{
			name:    "through a closure made in one",
			program: decls + "fn main() {\n  let r = later(id)\n  io::print(r.*)\n}\n",
			line:    26,
			message: "`later` cannot be used with `$T` as `&mut Str`: with a borrow or a view there, the function returns a borrow of `g`, which does not outlive it",
			stdout:  "local 1\n",
		},
	})
	runSoundCases(t, []soundCase{
		{
			name:    "with a plain type",
			program: decls + "fn main() {\n  io::print(\"{outer(size)} {later(size)}\")\n}\n",
			stdout:  "7 7\n",
		},
	})
}

// Every generic function of the standard and native libraries and of the
// test programs that may be used only with plain types is so for a rule
// its body breaks when a type parameter is a borrow, not because the
// compiler's plan for the body disagrees with itself: a disagreement
// would refuse sound uses for a limitation of the compiler's. The list is
// logged, with each reason.
func TestGenericsArePlainOnlyForARule(t *testing.T) {
	var sources []string
	for _, pattern := range []string{"testdata/nogc/*.ard", "testdata/cases/*.ard", "../samples/native/*.ard", "../samples/*.ard"} {
		found, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, found...)
	}
	seen := map[string]bool{}
	checked := 0
	for _, path := range sources {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		program, err := singleOwnerFrontendForTest("main.ard", string(source))
		if err != nil {
			// A program for the collector only, or one that needs files
			// beside it.
			continue
		}
		checked++
		for _, p := range ownership.PlainOnlyGenerics(program, ownership.Options{Include: FollowsOwnership}) {
			file := p.File
			if file == "main.ard" {
				file = path
			}
			key := fmt.Sprintf("%s:%d %s", file, p.Line, p.Function)
			if seen[key] {
				continue
			}
			seen[key] = true
			if p.Disagreement {
				t.Errorf("%s is plain only because its plan disagrees with itself: %s", key, p.Reason)
			} else {
				t.Logf("%s: %s", key, p.Reason)
			}
		}
	}
	if checked < 100 {
		t.Fatalf("checked %d programs, want at least 100", checked)
	}
}

// A borrow of a part of a value an expression yields, not a binding, as
// `&pass(p)[0]` or `&mp.or(p)[0]`, is of whatever that value is read from:
// a change through any copy of the pointer it came from is refused while
// the borrow is in use. At 647b17ec and 15186f02 such a borrow took no
// loan, and every program below that changes the list read freed memory.
func TestBorrowsOfPartsOfWhatAnExpressionYields(t *testing.T) {
	const decls = `fn same(x: &mut [Str]) &mut [Str] {
  x
}

fn pair(x: &mut [Str]) &mut [Str] {
  x
}

`
	routes := []struct{ name, code string }{
		{"a copy", "let p2 = p"},
		{"a Maybe", `let mp2 = Maybe::new(p)
  let p2 = mp2.expect("p")`},
		{"a function's result", "let p2 = same(p)"},
		{"a closure's result", `let g = fn() &mut [Str] {
    p
  }
  let p2 = g()`},
	}
	derivations := []struct{ name, code string }{
		{"an element of an or", `let mp: (&mut [Str])? = Maybe::new()
  let r = &mp.or(p2)[0]`},
		{"an element of a call's result", "let r = &pair(p2)[0]"},
	}
	changes := []struct{ name, code string }{
		{"assigned", `p.* = ["z {2}"]`},
		{"pushed to", `p.push("q {3}")`},
		{"emptied", "p.* = []"},
	}
	for _, route := range routes {
		for _, d := range derivations {
			for _, c := range changes {
				program := soundnessPrelude + decls + "fn main() {\n  " + strings.Join([]string{
					`let p: &mut [Str] = &mut ["a {1}", "b"]`, route.code, d.code, c.code,
					`let junk = ["x {7}", "y {8}", "w {9}"]`, "io::print(junk[0])", "io::print(r.*)",
				}, "\n  ") + "\n}\n"
				t.Run(fmt.Sprintf("%s through %s, %s", d.name, route.name, c.name), func(t *testing.T) {
					t.Parallel()
					checkRefusedOrSound(t, program, 0)
				})
			}
		}
	}
	const parts = `struct Pair {
  left: Str,
  right: Str,
}

fn get(xs: &[Str]) &[Str] {
  xs
}

fn getm(xs: &mut [Str]) &mut [Str] {
  xs
}

fn pairof(k: &Pair) &Pair {
  k
}

`
	for name, body := range map[string]string{
		"an element of a call's result": `mut xs = ["a {1}", "b"]
  let r = &get(&xs)[0]
  xs = ["z {2}"]`,
		"a field of a call's result": `mut k = Pair{left: "l {1}", right: "r"}
  let r = &pairof(&k).left
  k = Pair{left: "z {2}", right: "w"}`,
		"an element of a call's result, for writing": `mut xs = ["a {1}", "b"]
  let r = &mut getm(&mut xs)[0]
  xs = ["z {2}"]`,
		"an element of a block's value": `mut xs = ["a {1}", "b"]
  let ys = ["c {1}"]
  let c = xs.size() > 1
  let r = &{ if c { get(&xs) } else { get(&ys) } }[0]
  xs = ["z {2}"]`,
	} {
		program := soundnessPrelude + parts + "fn main() {\n  " + body + "\n  let junk = [\"x {7}\", \"y {8}\", \"w {9}\"]\n  io::print(junk[0])\n  io::print(r.*)\n}\n"
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkRefusedOrSound(t, program, 0)
		})
	}
}

// Generic and higher-order functions that 647b17ec built correctly and the
// first check of generic bodies refused: each builds, prints what it
// prints with the collector and frees everything.
func TestGenericsPassingTheirOwnValuesOn(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "a recursive generic given a view",
			program: `fn down(own x: $T, n: Int) $T {
  if n == 0 {
    x
  } else {
    down(move x, n - 1)
  }
}

fn even(own x: $T, n: Int) $T? {
  if n == 0 {
    Maybe::new(x)
  } else {
    odd(move x, n - 1)
  }
}

fn odd(own x: $T, n: Int) $T? {
  if n == 0 {
    Maybe::new()
  } else {
    even(move x, n - 1)
  }
}

fn main() {
  mut xs = ["a {1}", "b"]
  let r = down(xs.slice(start: 0).expect("s"), 3)
  io::print(r[0])
  let e = even(xs.slice(start: 1).expect("s"), 4)
  io::print(e.expect("e")[0])
  io::print("{down(5, 2)}")
}
`,
			stdout: "a 1\nb\n5\n",
		},
		{
			name: "a generic handing its value to another",
			program: `fn idv(own x: $T) $T {
  x
}

fn pass(own x: $T) $T {
  idv(move x)
}

fn idm(own x: (&Str)?) (&Str)? {
  x
}

fn passm(own x: (&Str)?) (&Str)? {
  idm(move x)
}

fn main() {
  let xs = ["a {1}", "b"]
  let s = "s {2}"
  io::print(pass(xs.slice(start: 1).expect("s"))[0])
  io::print(pass(&s).*)
  io::print(passm(Maybe::new(&s)).expect("m").*)
}
`,
			stdout: "b\ns 2\ns 2\n",
		},
		{
			name: "a payload taken out of an owned wrapper",
			program: `fn pm(own a: $T?) $T {
  match a {
    v => v,
    _ => panic("none"),
  }
}

fn pe(own a: $T?) $T {
  a.expect("e")
}

fn pr(own a: $T!Str) $T {
  match a {
    ok(v) => v,
    err(e) => panic(e),
  }
}

fn pt(own t: ($T, Int)) $T {
  let x, n = t
  x
}

fn main() {
  let ys = ["c {1}", "d"]
  let s = "s {2}"
  io::print(pm(Maybe::new(ys.slice().expect("y")))[0])
  io::print(pm(Maybe::new(&s)).*)
  io::print(pe(Maybe::new(&s)).*)
  io::print(pr(Result::ok(&s)).*)
  io::print(pr(Result::ok(ys.slice().expect("y")))[1])
  io::print(pt((ys.copy(), 1))[1])
  io::print(pm(Maybe::new(ys.copy()))[0])
}
`,
			stdout: "c 1\ns 2\ns 2\ns 2\nd\nd\nc 1\n",
		},
		{
			name: "a view a function value kept in a field of a parameter makes",
			program: `struct Holder {
  f: fn([Str]) Slice<Str>,
}

fn whole(d: [Str]) Slice<Str> {
  d.slice().expect("w")
}

fn go(h: Holder, l: [Str]) Slice<Str> {
  h.f(l)
}

struct HF {
  f: fn() &Str,
}

fn mkc(n: Int) fn() &Str {
  let s = "k {n}"
  fn() &Str {
    &s
  }
}

fn call(h: HF) &Str {
  h.f()
}

fn main() {
  let h = Holder{f: whole}
  let xs = ["a {1}", "b"]
  let r = go(h, xs)
  io::print(r[0])
  let hf = HF{f: mkc(1)}
  io::print(call(hf).*)
}
`,
			stdout: "a 1\nk 1\n",
		},
	})
	// What those rules allow is still refused where it is not sound.
	runRefusedCases(t, []refusedCase{
		{
			name: "the list a function value in a field viewed, changed",
			program: `struct Holder {
  f: fn([Str]) Slice<Str>,
}

fn whole(d: [Str]) Slice<Str> {
  d.slice().expect("w")
}

fn go(h: Holder, l: [Str]) Slice<Str> {
  h.f(l)
}

fn main() {
  let h = Holder{f: whole}
  mut xs = ["a {1}", "b"]
  let r = go(h, xs)
  xs = ["z {2}"]
  io::print(r[0])
}
`,
			line:    17,
			message: "`xs` is assigned while `r` still borrows it",
			stdout:  "a 1\n",
		},
		{
			name: "the holder of a function value in a field, replaced",
			program: `struct HF {
  f: fn() &Str,
}

fn mkc(n: Int) fn() &Str {
  let s = "k {n}"
  fn() &Str {
    &s
  }
}

fn call(h: HF) &Str {
  h.f()
}

fn main() {
  mut hf = HF{f: mkc(1)}
  let r = call(hf)
  hf = HF{f: mkc(2)}
  let junk = ["x {7}", "y {8}"]
  io::print(r.*)
}
`,
			line:    19,
			message: "`hf` is assigned while `r` still borrows it",
			stdout:  "k 1\n",
		},
		{
			name: "the holder of a function value in a field, nothing keeps it",
			program: `struct HF {
  f: fn() &Str,
}

fn mkc(n: Int) fn() &Str {
  let s = "k {n}"
  fn() &Str {
    &s
  }
}

fn call(h: HF) &Str {
  h.f()
}

fn main() {
  let r = call(HF{f: mkc(1)})
  io::print(r.*)
}
`,
			line:    17,
			message: "the call returns a borrow, and one of its arguments is a value that is gone after this statement",
			stdout:  "k 1\n",
		},
		{
			name: "the holder of a function value given own",
			program: `struct HF {
  f: fn() &Str,
}

fn callo(own h: HF) &Str {
  h.f()
}

fn main() {
  let s = "s"
  io::print(s)
}
`,
			line:    6,
			message: "the function returns a borrow of its parameter `h`, which does not outlive it",
			stdout:  "s\n",
		},
		{
			name: "a payload of an owned wrapper borrowed and returned",
			program: `fn pf(own a: [Str]?) Slice<Str> {
  match a {
    v => v.slice().expect("v"),
    _ => panic("none"),
  }
}

fn main() {
  let s = "s"
  io::print(s)
}
`,
			line:    2,
			message: "the function returns a borrow of its parameter `a`, which does not outlive it",
			stdout:  "s\n",
		},
	})
}
