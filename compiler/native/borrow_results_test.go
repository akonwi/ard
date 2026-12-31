package native

import "testing"

// A borrow a closure returns may be of what the closure keeps. A closure
// kept in a list, a map, a struct field, a Maybe in a field or a tuple owns
// what it captured, so a borrow it returns is of the holder, wherever the
// function value is read from; one given to a call that returns a borrow
// lends the call's result where it is kept too.
func TestBorrowsAClosureReturnsAreOfWhereItIsKept(t *testing.T) {
	const decls = `struct HM {
  f: (fn() &Str)?,
}

fn junk() Str {
  let xs = ["x {7}", "y {8}", "z {9}"]
  xs[1]
}

fn mk(n: Int) fn() &Str {
  let s = "a {n}"
  fn() &Str {
    &s
  }
}

fn callit(f: fn() &Str) &Str {
  f()
}

`
	runRefusedCases(t, []refusedCase{
		{
			name: "a map entry, the map assigned while the result is held",
			program: decls + `fn main() {
  mut m: [Str: fn() &Str] = ["k": mk(1)]
  let r = m.get("k").expect("x")()
  m = [:]
  io::print(junk())
  io::print(r.*)
}
`,
			line:    24,
			message: "`m` is assigned while `r` still borrows it",
			stdout:  "y 8\na 1\n",
		},
		{
			name: "a Maybe in a field, the struct assigned while the result is held",
			program: decls + `fn main() {
  mut h = HM{f: Maybe::new(mk(1))}
  let r = h.f.expect("x")()
  h = HM{f: Maybe::new()}
  io::print(junk())
  io::print(r.*)
}
`,
			line:    24,
			message: "`h` is assigned while `r` still borrows it",
			stdout:  "y 8\na 1\n",
		},
		{
			name: "given to a call that returns a borrow, assigned while the result is held",
			program: decls + `fn main() {
  mut f = mk(1)
  let r = callit(f)
  f = mk(2)
  io::print(junk())
  io::print(r.*)
}
`,
			line:    24,
			message: "`f` is assigned while `r` still borrows it",
			stdout:  "y 8\na 1\n",
		},
	})
	runSoundCases(t, []soundCase{
		{
			name: "every holder, the result used after the holder is done with",
			program: decls + `fn main() {
  let m: [Str: fn() &Str] = ["k": mk(1)]
  let r = m.get("k").expect("x")()
  let h = HM{f: Maybe::new(mk(2))}
  let q = h.f.expect("x")()
  let fs = [mk(3)]
  let p = callit(fs[0])
  io::print(junk())
  io::print(r.*)
  io::print(q.*)
  io::print(p.*)
}
`,
			stdout: "y 8\na 1\na 2\na 3\n",
		},
	})
}

// A closure that outlives the call it is made in and captures a `mut`
// binding takes the cell the binding lives in, which it frees with itself:
// the binding cannot be given a value again.
func TestAssignAfterAClosureTookTheCell(t *testing.T) {
	runRefusedCases(t, []refusedCase{
		{
			name: "a closure kept in a list, called, then the binding assigned",
			program: `fn main() {
  mut s = "a {1}"
  let fs: [fn()] = [fn() {
    s = "c {3}"
  }]
  fs[0]()
  s = "b {2}"
  io::print(s)
}
`,
			line:    7,
			message: "`s` is assigned after a closure that outlives this call took it",
			stdout:  "b 2\n",
		},
		{
			name: "a closure given to keep",
			program: `fn keep(own f: fn()) [fn()] {
  [f]
}

fn main() {
  mut s = "a {1}"
  let fs = keep(fn() {
    s = "c {3}"
  })
  s = "b {2}"
  io::print(s)
}
`,
			line:    10,
			message: "`s` is assigned after a closure that outlives this call took it",
			stdout:  "b 2\n",
		},
		{
			name: "the reviewer's program: a borrow of the capture held across the assignment",
			program: `struct H {
  f: fn() &Str,
}

fn main() {
  mut s = "a {1}"
  let h = H{f: fn() &Str {
    &s
  }}
  let r = h.f()
  s = "b {2}"
  io::print(r.*)
}
`,
			line:    11,
			message: "`s` is assigned after a closure that outlives this call took it",
			stdout:  "b 2\n",
		},
	})
}

// A view is a borrow of the storage of the list it is of: given to a call
// that returns a borrow, or returned, a slice of a temporary list is
// refused as `&` of a temporary is, and so is a borrow of a temporary
// inside a Maybe, given to a call or bound to a name.
func TestBorrowsOfTemporariesGivenToCalls(t *testing.T) {
	const decls = `fn view(xs: Slice<Str>) Slice<Str> {
  xs
}

fn viewm(xs: Slice<Str>?) Slice<Str> {
  xs.expect("v")
}

fn un(m: (&Str)?) &Str {
  m.expect("x")
}

fn mk() [Str] {
  ["a {1}", "b {2}", "c"]
}

`
	const gone = "the call returns a borrow, and one of its arguments is a value that is gone after this statement"
	runRefusedCases(t, []refusedCase{
		{
			name: "a slice of a list literal",
			program: decls + `fn main() {
  let r = view(["a {1}", "b {2}", "c"].slice(start: 1).expect("s"))
  let junk = ["x {3}", "y {4}"]
  io::print(r[0])
}
`,
			line: 18, message: gone, stdout: "b 2\n",
		},
		{
			name: "a slice of a call's result",
			program: decls + `fn main() {
  let r = view(mk().slice(start: 1).expect("s"))
  let junk = ["x {3}", "y {4}"]
  io::print(r[0])
}
`,
			line: 18, message: gone, stdout: "b 2\n",
		},
		{
			name: "a Maybe of a slice of a list literal",
			program: decls + `fn main() {
  let r = viewm(["a {1}", "b {2}", "c"].slice(start: 1))
  let junk = ["x {3}", "y {4}"]
  io::print(r[0])
}
`,
			line: 18, message: gone, stdout: "b 2\n",
		},
		{
			name: "a Maybe of a borrow of a temporary",
			program: decls + `fn main() {
  let r = un(Maybe::new(&"t {1}"))
  io::print(r.*)
}
`,
			line: 18, message: gone, stdout: "t 1\n",
		},
		{
			name: "a Maybe of a borrow of a temporary, bound",
			program: `fn main() {
  let m = Maybe::new(&"t {1}")
  io::print(m.expect("x").*)
}
`,
			line:    2,
			message: "`m` holds a borrow of a value that is freed when the statement that makes it is done",
			stdout:  "t 1\n",
		},
		{
			name: "a function returning a slice of a call's result",
			program: `fn mk() [Str] {
  ["a {1}", "b {2}", "c"]
}

fn bad() Slice<Str> {
  mk().slice(start: 1).expect("s")
}

fn main() {
  let r = bad()
  let junk = ["x {3}", "y {4}"]
  io::print(r[0])
}
`,
			line:    6,
			message: "the function returns a borrow of a value it creates",
			stdout:  "b 2\n",
		},
		{
			name: "a function value's view of a list it is given",
			program: `fn main() {
  let f = fn(xs: [Str]) Slice<Str> {
    xs.slice(start: 1).expect("s")
  }
  mut ys = ["a {1}", "b {2}", "c {3}"]
  let r = f(ys)
  ys = ["q {4}"]
  io::print(r[0])
}
`,
			line:    7,
			message: "`ys` is assigned while `r` still borrows it",
			stdout:  "b 2\n",
		},
	})
	runSoundCases(t, []soundCase{
		{
			name: "slices of named lists, and a value read out of a slice of a temporary",
			program: decls + `fn first(xs: Slice<Str>) Str {
  xs[0]
}

fn main() {
  let xs = ["a {1}", "b {2}", "c"]
  let r = view(xs.slice(start: 1).expect("s"))
  let ys = mk()
  let q = viewm(ys.slice(start: 2))
  let f = first(["d {3}", "e"].slice(start: 0).expect("s"))
  io::print(r[0])
  io::print(q[0])
  io::print(f)
}
`,
			stdout: "b 2\nc\nd 3\n",
		},
	})
}

// An element of a list read through a slice of it is copied when the list
// changes under it: a push may move the list's storage, and an element
// replaced through another slice, or through the slice itself, may be the
// one the name reads in place.
func TestElementOfASliceWhenTheListChanges(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "pushed to",
			program: `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b {2}", "c {3}"]
  let s = xs.slice(start: 1).expect("t")
  let e = s[0]
  xs.push("p {4}")
  io::print(e)
}
`,
			stdout: "b 2\n",
		},
		{
			name: "the element replaced through another slice",
			program: `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b {2}", "c {3}"]
  let s = xs.slice(start: 1).expect("t")
  let e = s[0]
  mut u = xs.slice(start: 0).expect("u")
  let w = &mut u
  w[1] = "q {5}"
  io::print(e)
  io::print(xs[1])
}
`,
			stdout: "b 2\nq 5\n",
		},
		{
			name: "the element set through another slice",
			program: `fn main() {
  mut xs = ["a {1}", "b {2}", "c {3}"]
  let s = xs.slice(start: 1).expect("t")
  let e = s[0]
  mut u = xs.slice(start: 0).expect("u")
  let w = &mut u
  w.set(1, "q {5}")
  io::print(e)
  io::print(xs[1])
}
`,
			stdout: "b 2\nq 5\n",
		},
		{
			name: "the element replaced through the slice it is read through",
			program: `fn main() {
  mut xs = ["a {1}", "b {2}", "c {3}"]
  mut s = xs.slice(start: 1).expect("t")
  let e = s[0]
  let w = &mut s
  w[0] = "q {5}"
  io::print(e)
  io::print(xs[1])
}
`,
			stdout: "b 2\nq 5\n",
		},
	})
}
