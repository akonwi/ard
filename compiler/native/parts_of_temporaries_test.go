package native

import (
	"fmt"
	"strings"
	"testing"
)

// A name that reads a part of a value in place needs that value to outlive
// it. A part of a temporary, which is freed when its statement is done,
// must be taken or copied into whatever receives it, however it is
// reached and however it is received. Every place kind over a temporary
// crossed with every way a binding receives a value, for a part that
// copies implicitly (Str), which must build and match the collector, and
// one that owns storage ([Str]), which must be refused or match it. At
// 2a7251ff an element read straight out of a slice of a temporary
// (`mk().slice().expect("s")[0]`), and through `.or`, a block or a field,
// read the freed list's string once bound to a name.
func TestPartsOfTemporariesReceivedByNames(t *testing.T) {
	partsGrid(t, false)
}

// The same grid over the value a c::Handle lends (ADR 0137), which is gone
// when its statement ends as a temporary is: each `mk…()` above is the
// value() of a handle holding what it makes, and every handle is deleted
// before the name is read. At 647b17ec an element of it, or of a slice of
// it, bound to a name read freed memory once the handle was deleted; from
// c7fee347 to c6dd7c1f the verifier stopped those as an internal error.
func TestPartsOfHandleValuesReceivedByNames(t *testing.T) {
	partsGrid(t, true)
}

func partsGrid(t *testing.T, handles bool) {
	type kind struct {
		name, typ, elem, other, show, init string
	}
	kinds := []kind{
		{name: "Str", typ: "Str", elem: `"a {N}"`, other: `"d {9}"`, show: "a", init: `""`},
		{name: "[Str]", typ: "[Str]", elem: `["a {N}"]`, other: `["d {9}"]`, show: "a[0]", init: `["i"]`},
	}
	// The functions each program may call, for a part of type T made of
	// elements E (N is the element's number).
	const decls = `struct W {
  s: T,
  xs: [T],
}

fn mk() [T] {
  [E1, E2, E3]
}

fn mkw() W {
  W{s: E1, xs: [E1, E2]}
}

fn mkm() [Str: T] {
  ["k": E1]
}

fn mko() T? {
  Maybe::new(E1)
}

fn mkl() [T]? {
  Maybe::new([E1, E2])
}

fn view(l: [T]) Slice<T> {
  l.slice().expect("v")
}

fn sview(l: Slice<T>) Slice<T> {
  l
}

fn keep(own v: T) T {
  v
}

struct Box {
  v: T,
}

fn churn() Int {
  let xs = ["x {3}", "y {4}", "w {5}", "v {6}"]
  xs.size()
}

`
	places := []struct{ name, place string }{
		{"an element", "mk()[0]"},
		{"a field", "mkw().s"},
		{"an element of a field", "mkw().xs[0]"},
		{"an element of a slice", `mk().slice().expect("s")[0]`},
		{"an element of a slice from 1", `mk().slice(start: 1).expect("s")[0]`},
		{"an element of a slice of a slice", `mk().slice().expect("s").slice().expect("t")[0]`},
		{"an element of a slice of a field", `mkw().xs.slice().expect("s")[0]`},
		{"an element of a slice of a block", `{ mk() }.slice().expect("s")[0]`},
		{"an element of an or of slices", `mk().slice().or(mk().slice().expect("q"))[0]`},
		{"at", `mk().at(0).expect("e")`},
		{"at of a slice", `mk().slice().expect("s").at(0).expect("e")`},
		{"an entry", `mkm().get("k").expect("k")`},
		{"an or", "mko().or(OTHER)"},
		{"an element of a view a call returns", `sview(mk().slice().expect("s"))[0]`},
		{"an element of a view a combinator returns", `mkl().map(view).expect("v")[0]`},
	}
	receives := []struct{ name, body, decl string }{
		{"let", "let a = P", ""},
		{"mut", "mut a = P", ""},
		{"assigned", "mut a = INIT\n  a = P", ""},
		{"a pattern", "let a = match Maybe::new(P) {\n    x => x,\n    _ => INIT,\n  }", ""},
		{"a destructuring", "let a, k = (P, 1)", ""},
		{"a loop variable", "mut a = INIT\n  for x in [P] {\n    a = x\n  }", ""},
		{"an own parameter", "let a = keep(P)", ""},
		{"a struct field", "let w = Box{v: P}\n  let a = w.v", ""},
		{"a list literal", "let l = [P]\n  let a = l[0]", ""},
		{"returned", "let a = get()", "fn get() T {\n  P\n}\n\n"},
		{"Result::ok", "let r: T!Str = Result::ok(P)\n  let a = r.expect(\"r\")", ""},
		{"Maybe::new", "let m = Maybe::new(P)\n  let a = m.expect(\"m\")", ""},
	}
	for _, k := range kinds {
		elems := strings.NewReplacer("E1", strings.ReplaceAll(k.elem, "N", "1"), "E2", strings.ReplaceAll(k.elem, "N", "2"), "E3", strings.ReplaceAll(k.elem, "N", "3"))
		for _, p := range places {
			place := strings.ReplaceAll(p.place, "OTHER", k.other)
			for _, r := range receives {
				fill := func(s string) string {
					s = strings.NewReplacer("P", place, "INIT", k.init).Replace(s)
					return strings.ReplaceAll(elems.Replace(s), "T", k.typ)
				}
				program := soundnessPrelude + fill(decls) + fill(r.decl) + "fn main() {\n  " + fill(r.body) +
					"\n  let n = churn()\n  io::print(" + k.show + ")\n  io::print(\"{n}\")\n}\n"
				if handles {
					made := strings.NewReplacer("mkw()", "hw.value()", "mkm()", "hm.value()", "mko()", "ho.value()", "mkl()", "hml.value()", "mk()", "hl.value()")
					open := fill("let hl = c::handle<[T]>([E1, E2, E3])\n  let hw = c::handle<W>(W{s: E1, xs: [E1, E2]})\n  let hm = c::handle<[Str: T]>([\"k\": E1])\n  let ho = c::handle<T?>(Maybe::new(E1))\n  let hml = c::handle<[T]?>(Maybe::new([E1, E2]))\n  ")
					shut := "hl.delete()\n  hw.delete()\n  hm.delete()\n  ho.delete()\n  hml.delete()\n  "
					decl := fill(r.decl)
					if decl != "" {
						// The function makes its own handles, and deletes them
						// before it returns what it read.
						decl = fill("fn get() T {\n  ") + open + "let r = " + made.Replace(place) + "\n  " + shut + "r\n}\n\n"
					}
					body := fill(r.body)
					after := shut
					if r.decl == "" {
						body = open + made.Replace(body)
					} else {
						after = ""
					}
					program = "use ard/c\n" + soundnessPrelude + fill(decls) + decl + "fn main() {\n  " + body +
						"\n  " + after + "let n = churn()\n  io::print(" + k.show + ")\n  io::print(\"{n}\")\n}\n"
				}
				name := fmt.Sprintf("%s, %s, %s", k.name, p.name, r.name)
				copies := k.name == "Str"
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					if copies {
						checkBuildsUnlessRefusedFor(t, program, "")
						return
					}
					checkRefusedOrSound(t, program, 0)
				})
			}
		}
	}
}

// A rule that reasons from what a binding is bound to sees only the
// function's own `let`s and assignments. A binding a closure assigns, or
// one a writable pointer is taken to, may be given a value none of them
// shows, so its values are unknown (knownDefs): a callback held in it may
// borrow what it is given, a function value held in it may change any
// module binding, and a name bound to an element in it holds a copy. At
// 2a7251ff the first two read freed memory or were an internal error, and
// a write through `&mut a` to a name for an element wrote the element.
func TestBindingsGivenValuesOutOfSight(t *testing.T) {
	const decls = `fn mkl() [Str]? {
  Maybe::new(["a {1}", "b"])
}

fn churn() Int {
  let xs = ["x {3}", "y {4}", "w {5}", "v {6}"]
  xs.size()
}

fn first(p: &[Str]) &Str {
  &p[0]
}

fn noop() {
  let x = 1
}

struct Acct {
  age: Int,
  tags: [Str],
}

fn bump(n: &mut Int) {
  n.* = n.* + 1
}

fn tag(t: &mut [Str]) {
  t.push("t {7}")
}

`
	// A module binding lives until the program ends.
	const global = "mut GL: [Str] = [\"g {1}\"]\n\n"
	const receiver = "the call returns a borrow, and the value it is called on is gone after this statement"
	cases := []struct{ name, body, want string }{
		{"a callback reassigned in a closure", `let xs = ["c {1}", "d {2}"]
  mut f = fn(l: [Str]) Slice<Str> { xs.slice().expect("s") }
  let g = fn() {
    f = fn(l: [Str]) Slice<Str> { l.slice().expect("t") }
  }
  g()
  let v = mkl().map(f)
  let n = churn()
  io::print(v.expect("v")[0])`, receiver},
		{"a callback reassigned in a closure called through a Maybe", `let xs = ["c {1}", "d {2}"]
  mut f = fn(l: [Str]) Slice<Str> { xs.slice().expect("s") }
  let g = Maybe::new(fn() {
    f = fn(l: [Str]) Slice<Str> { l.slice().expect("t") }
  })
  g.expect("g")()
  let v = mkl().map(f)
  let n = churn()
  io::print(v.expect("v")[0])`, receiver},
		// Hazard-free: the closure gives `f` another callback that borrows
		// only a capture. Every value `f` may hold is in the function's
		// text, the closure's assignment included (everyDef).
		{"a callback reassigned in a closure to one that borrows a capture", `let xs = ["c {1}", "d {2}"]
  mut f = fn(l: [Str]) Slice<Str> { xs.slice().expect("s") }
  let g = fn() {
    f = fn(l: [Str]) Slice<Str> { xs.slice(start: 1).expect("t") }
  }
  g()
  let v = mkl().map(f)
  let n = churn()
  io::print(v.expect("v")[0])`, ""},
		// Hazard-free: a closure assigns `f`, but only a function that
		// changes no module binding. At 9a00319c `f` was taken to change
		// every one.
		{"a function value reassigned in a closure to one that changes nothing", `mut f = noop
  let g = fn() {
    f = noop
  }
  g()
  let r = first(&GL)
  f()
  let n = churn()
  io::print(r.*)`, ""},
		// The verifier took a borrow a call returns of a module binding,
		// `&GL`, for one of a value nothing keeps, from round ten until
		// this round: an internal error on ordinary code.
		{"a borrow a call returns of a module binding", `let r = first(&GL)
  let n = churn()
  io::print(r.*)`, ""},
		{"a borrow a call returns of a module binding, which is then assigned", `let r = first(&GL)
  GL = ["z {2}"]
  io::print(r.*)`, "`GL` is assigned while `r` still borrows it"},
		{"a borrow a call returns of a module binding, which is then changed", `let r = first(&GL)
  GL.push("q")
  io::print(r.*)`, "`GL` is changed while `r` still borrows it"},
		{"a function value reassigned in a nested closure to one that changes a module binding", `mut f = noop
  let g = fn() {
    let h = fn() {
      f = fn() { GL = ["z {2}"] }
    }
    h()
  }
  g()
  let r = first(&GL)
  f()
  let n = churn()
  io::print(r.*)`, "`GL` is changed by the call while `r` still borrows it"},
		{"a function value reassigned in a closure to one that changes a module binding", `mut f = fn() { io::print("noop") }
  let g = fn() {
    f = fn() { GL = ["z {2}"] }
  }
  g()
  let r = first(&GL)
  f()
  let n = churn()
  io::print(r.*)`, "`GL` is changed by the call while `r` still borrows it"},
		// A pointer to a part of what a pointer points at leaves the
		// binding that holds the pointer as it is: it still owns the cell
		// it was bound to.
		{"parts of a cell lent for writing", `let acct = &mut Acct{age: 1, tags: ["a {1}"]}
  bump(&mut acct.age)
  tag(&mut acct.tags)
  let n = churn()
  io::print("{acct.age} {acct.tags.size()} {n}")`, ""},
		{"a name for an element written through a pointer to it", `let src = ["s {1}", "t"]
  mut a = src[0]
  let pa = &mut a
  pa.* = "q {5}"
  let n = churn()
  io::print(a)
  io::print(src[0])`, ""},
	}
	for _, c := range cases {
		program := soundnessPrelude + decls + "fn main() {\n  " + c.body + "\n}\n"
		// The module binding's list and string, and the list's storage,
		// are live at exit.
		live := 0
		if strings.Contains(c.body, "GL") {
			program = soundnessPrelude + global + decls + "fn main() {\n  " + c.body + "\n}\n"
			live = 3
		}
		want := c.want
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if want == "" {
				checkBuildsAndSound(t, program, live)
				return
			}
			checkBuildsUnlessRefusedFor(t, program, want)
		})
	}
}
