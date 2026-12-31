package native

import "testing"

// With the collector off, a c::Handle owns its value until it is deleted
// (ADR 0137), for as long as C keeps it, which no loan of the program's can
// be held for. A handle of a borrow or a view, or of a value that holds
// one, is refused, as a borrow stored in a collection, a channel or a
// field is. At 647b17ec each read freed memory. A closure given to
// `c::handle` outlives the call, so it owns what it captures, as one that
// is returned does; at 647b17ec it borrowed it, and read it after the
// function that made it returned.
func TestHandlesOfBorrowsAreRefused(t *testing.T) {
	const uses = "use ard/c\n"
	runRefusedCases(t, []refusedCase{
		{
			name: "a handle of a pointer to a local, returned",
			uses: uses,
			program: `fn mkh() c::Handle<&mut [Int32]> {
  mut xs: [Int32] = [5, 6, 7, 8]
  c::handle<&mut [Int32]>(&mut xs)
}

fn main() {
  let h = mkh()
  io::print("{h.value()[0]}")
}
`,
			message: "a borrow cannot be stored in a `c::Handle`",
			line:    3,
			stdout:  "5\n",
		},
		{
			name: "a handle of a borrowed Str",
			uses: uses,
			program: `fn mkh() c::Handle<&Str> {
  let s = "s {1}"
  c::handle<&Str>(&s)
}

fn main() {
  let h = mkh()
  io::print("{h.value().size()}")
}
`,
			message: "a borrow cannot be stored in a `c::Handle`",
			line:    3,
			stdout:  "3\n",
		},
		{
			name: "a handle reassigned to a borrow of a local in a block",
			uses: uses,
			program: `fn main() {
  mut h = c::handle<&[Str]>(&["k {1}"])
  if true {
    let ys = ["a {1}", "b {2}"]
    h = c::handle<&[Str]>(&ys)
  }
  io::print(h.value()[0])
}
`,
			message: "a borrow cannot be stored in a `c::Handle`",
			line:    2,
			stdout:  "a 1\n",
		},
		{
			// Written without type arguments: a c::Handle<Slice<Str>>, or
			// one of an optional borrow, cannot be annotated (a checker
			// limitation outside ownership).
			name: "a handle of a slice",
			uses: uses,
			program: `fn main() {
  let xs = ["a {1}", "b {2}"]
  let v = xs.slice(start: 1).expect("s")
  let h = c::handle(v)
  io::print(h.value()[0])
}
`,
			message: "a borrow cannot be stored in a `c::Handle`",
			line:    4,
			stdout:  "b 2\n",
		},
		{
			name: "a handle of a Maybe of a borrow",
			uses: uses,
			program: `fn main() {
  mut h = c::handle(Maybe::new(&["k"]))
  if true {
    let ys = ["a {1}", "b {2}"]
    h = c::handle(Maybe::new(&ys))
  }
  io::print(h.value().expect("v")[0])
}
`,
			message: "a value that holds borrows cannot be stored in a `c::Handle`",
			line:    2,
			stdout:  "a 1\n",
		},
		{
			name: "a handle of a closure that captured a borrow",
			uses: uses,
			program: `fn mk(xs: &[Str]) c::Handle<fn() Str> {
  c::handle<fn() Str>(fn() Str { xs[0] })
}

fn main() {
  mut h = c::handle<fn() Str>(fn() Str { "z" })
  if true {
    let ys = ["a {1}", "b {2}"]
    h = mk(&ys)
  }
  io::print(h.value()())
}
`,
			message: "`xs` is a borrow, and a closure that outlives this call cannot capture it",
			line:    2,
			stdout:  "a 1\n",
		},
		{
			name: "a generic handle made with a borrow",
			uses: uses,
			program: `fn wrap(own v: $T) c::Handle<$T> {
  c::handle<$T>(v)
}

fn main() {
  mut h = wrap(&["q"])
  if true {
    let ys = ["a {1}", "b {2}"]
    h = wrap(&ys)
  }
  io::print(h.value()[0])
}
`,
			message: "`wrap` cannot be used with `$T` as `&mut [Str]`: with a borrow or a view there, a value that holds borrows cannot be stored in a `c::Handle`",
			line:    6,
			stdout:  "a 1\n",
		},
	})
}

// The way out of each: the handle is given the value itself, which it
// owns, and the program reaches it through value(). A closure given to a
// handle takes what it captures, and a generic function makes a handle of
// whatever value it is given.
func TestHandlesOwnTheirValues(t *testing.T) {
	const uses = "use ard/c\n"
	const churn = `fn churn() Int {
  let xs = ["x {3}", "y {4}", "w {5}", "v {6}"]
  xs.size()
}

`
	runSoundCases(t, []soundCase{
		{
			name: "a handle of a local list, returned",
			uses: uses,
			program: churn + `fn mkh() c::Handle<[Int32]> {
  let xs: [Int32] = [5, 6, 7, 8]
  c::handle<[Int32]>(xs)
}

fn main() {
  let h = mkh()
  let n = churn()
  io::print("{h.value()[0]} {n}")
  h.delete()
}
`,
			stdout: "5 4\n",
		},
		{
			name: "a handle replaced by one of a local in a block",
			uses: uses,
			program: churn + `fn main() {
  mut h = c::handle<[Str]>(["k {1}"])
  if true {
    let ys = ["a {1}", "b {2}"]
    h.delete()
    h = c::handle<[Str]>(ys)
  }
  let n = churn()
  io::print(h.value()[0])
  h.delete()
}
`,
			stdout: "a 1\n",
		},
		{
			name: "a handle of a closure that captured a local",
			uses: uses,
			program: churn + `fn mk() c::Handle<fn() Str> {
  let ys = ["a {1}", "b {2}"]
  c::handle<fn() Str>(fn() Str { ys[0] })
}

fn main() {
  let h = mk()
  let n = churn()
  io::print(h.value()())
  h.delete()
}
`,
			stdout: "a 1\n",
		},
		{
			name: "a handle of a closure that captured a local assigned after",
			uses: uses,
			program: churn + `fn mk() c::Handle<fn() Str> {
  mut ys = ["a {1}", "b {2}"]
  let f = fn() Str { ys[0] }
  let h = c::handle<fn() Str>(f)
  ys = ["c {3}"]
  io::print(ys[0])
  h
}

fn main() {
  let h = mk()
  let n = churn()
  io::print(h.value()())
  h.delete()
}
`,
			stdout: "c 3\na 1\n",
		},
		{
			name: "a generic handle made with a value",
			uses: uses,
			program: `fn wrap(own v: $T) c::Handle<$T> {
  c::handle<$T>(v)
}

fn main() {
  for i in 0..9 {
    let ys = ["a {i}", "b {2}"]
    let h = wrap(move ys)
    let s = wrap("s {i}")
    let k = i
    let n = wrap(move k)
    if i == 9 {
      io::print("{h.value()[0]} {s.value()} {n.value()}")
    }
    h.delete()
    s.delete()
    n.delete()
  }
}
`,
			stdout: "a 9 s 9 9\n",
		},
	})
}
