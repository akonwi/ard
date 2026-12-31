package native

import (
	"strings"
	"testing"
)

// Every cell of the holder table that does not refuse (verdictOf: a copy
// of a pointer against a read, a hand-on, a change through another copy or
// a replacement through a slice; a writing copy against a change through
// another copy; a view against a read or a replacement of elements
// through another slice; a view of an element and a reader against a read;
// a name that copies against every change), and every class of verdict
// that went from refused to accepted since fd58c941 (a call that writes
// only some fields beside a loop over another; several copies of a pointer
// a binding owns; a closure over a pointer kept in a Maybe; a temporary a
// returned borrow cannot be of), has a program here that tries to break
// it: the holder is used after the access, in each of the forms it can
// take. Each must be refused, or print what it prints with the collector
// and free everything.
func TestLooseVerdictsHoldUp(t *testing.T) {
	const decls = `struct Store {
  rows: [Str],
  count: Int,
  label: Str,
}

impl Store {
  fn mut bump() {
    self.count = self.count + 1
  }

  fn mut relabel(n: Int) {
    self.label = "l {n}"
  }

  fn mut rerow(n: Int) {
    self.rows = ["r {n}"]
  }
}

fn set(x: &mut [Str]) {
  x.* = ["s {5}"]
}

fn grow(x: &mut [Str]) {
  x.push("g {6}")
}

fn first(xs: &[Str], key: Str) &Str {
  &xs[0]
}

fn junk() Str {
  let xs = ["x {7}", "y {8}", "z {9}"]
  xs[1]
}

`
	cases := map[string]string{
		// A copy of a pointer the binding owns, in a name, a Maybe, a
		// closure: a read, a hand-on, a change through another copy, a
		// replacement through a slice; the copy read after.
		"copy, read": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let q = p
  io::print(p[0])
  io::print(junk())
  io::print(q[0])`,
		"copy, hand-on then a change through the new copy": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let q = p
  let w = p
  w.* = ["z {2}"]
  io::print(junk())
  io::print(q[0])`,
		"copy, push through another copy": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let q = p
  p.push("p {3}")
  io::print(junk())
  io::print(q[2])`,
		"copy in a Maybe, emptied through another copy": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let mq: (&mut [Str])? = Maybe::new(p)
  let w = p
  w.* = []
  io::print(junk())
  io::print("{mq.expect("q").size()}")`,
		"copy in a closure, assigned through another copy, called after": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let f = fn() Str {
    p[0]
  }
  let w = p
  set(w)
  io::print(junk())
  io::print(f())`,
		"copy in a Maybe closure, grown through another copy, its result taken after": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let mf: (fn() &Str)? = Maybe::new(fn() &Str {
    &p[0]
  })
  let w = p
  w.* = ["z {2}"]
  grow(w)
  let r = mf.expect("f")()
  io::print(junk())
  io::print(r.*)`,
		"copy, an element replaced through a slice": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let q = p
  mut s = p.slice(start: 0).expect("s")
  let w = &mut s
  w[0] = "w {4}"
  io::print(junk())
  io::print(q[0])`,
		// A copy of a pointer that can be written through: a change
		// through another copy.
		"writing copy, change through another copy": `fn copies(p: &mut [Str]) {
  let q = p
  p[0] = "z {2}"
  p[1] = "w {4}"
  io::print(junk())
  io::print(q[0])
}
---
mut xs = ["a {1}", "b"]
  copies(&mut xs)
  io::print(xs[1])`,
		"writing copy in a closure, change through another copy": `fn copies(p: &mut [Str]) {
  let f = fn() Str {
    p[0]
  }
  p[0] = "z {2}"
  io::print(junk())
  io::print(f())
}
---
mut xs = ["a {1}", "b"]
  copies(&mut xs)`,
		// A view: a read, a replacement of elements through another view.
		"view, read": `mut xs = ["a {1}", "b"]
  let s = xs.slice(start: 0).expect("s")
  io::print(xs[0])
  io::print(junk())
  io::print(s[0])`,
		"view, an element replaced through another view": `mut xs = ["a {1}", "b"]
  let s = xs.slice(start: 0).expect("s")
  mut u = xs.slice(start: 0).expect("u")
  let w = &mut u
  w.set(0, "w {4}")
  io::print(junk())
  io::print(s[0])`,
		"view in a Maybe, an element replaced through another view": `mut xs = ["a {1}", "b"]
  let ms = xs.slice(start: 0)
  mut u = xs.slice(start: 0).expect("u")
  let w = &mut u
  w[0] = "w {4}"
  io::print(junk())
  io::print(ms.expect("s")[0])`,
		"a closure's view, an element replaced through another view": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let f = fn() Slice<Str> {
    p.slice(start: 0).expect("s")
  }
  let r = f()
  mut u = p.slice(start: 0).expect("u")
  let w = &mut u
  w.set(0, "w {4}")
  io::print(junk())
  io::print(r[0])`,
		// A view of an element: a read.
		"view of an element, read": `mut xs = [["a {1}", "b"], ["c"]]
  let s = xs[0].slice(start: 0).expect("s")
  io::print(xs[0][0])
  io::print(junk())
  io::print(s[0])`,
		// A reader: a read.
		"reader, read": `mut xs = ["a {1}", "b"]
  for x in xs {
    io::print(xs[0])
    io::print(x)
  }`,
		// A name that copies: every change.
		"copying reader, assigned": `mut xs = ["a {1}", "b"]
  let e = xs[0]
  xs = ["z {2}"]
  io::print(junk())
  io::print(e)`,
		"copying reader, through a pointer, pushed": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let e = p[0]
  grow(p)
  set(p)
  io::print(junk())
  io::print(e)`,
		"copying reader, handed on and changed": `let p: &mut [Str] = &mut ["a {1}", "b"]
  let e = p[0]
  let w = p
  w.* = []
  io::print(junk())
  io::print(e)`,
		"copying reader of a slice's element, replaced through another slice": `mut xs = ["a {1}", "b"]
  let s = xs.slice(start: 0).expect("s")
  let e = s[0]
  mut u = xs.slice(start: 0).expect("u")
  let w = &mut u
  w.set(0, "w {4}")
  io::print(junk())
  io::print(e)`,
		"copying reader through a pattern, changed": `mut xs = ["a {1}", "b"]
  match xs.at(0) {
    x => {
      xs = ["z {2}"]
      io::print(junk())
      io::print(x)
    },
    _ => (),
  }`,
		// A call that writes only some fields, beside a loop over another.
		"a loop over a field, a call that writes others": `let st: &mut Store = &mut Store{rows: ["a {1}", "b"], count: 0, label: "x"}
  for row in st.rows {
    st.bump()
    st.relabel(1)
    io::print(row)
  }
  io::print(junk())`,
		"a name for a field's element, a call that writes others": `let st: &mut Store = &mut Store{rows: ["a {1}", "b"], count: 0, label: "x"}
  let row = st.rows[0]
  st.bump()
  st.relabel(2)
  io::print(junk())
  io::print(row)`,
		"a name for a field's element, a call that writes that field": `let st: &mut Store = &mut Store{rows: ["a {1}", "b"], count: 0, label: "x"}
  let row = st.rows[0]
  st.rerow(3)
  io::print(junk())
  io::print(row)`,
		"a view of a field, a call that writes another through a pointer": `let st: &mut Store = &mut Store{rows: ["a {1}", "b"], count: 0, label: "x"}
  let s = st.rows.slice(start: 0).expect("s")
  st.relabel(4)
  st.bump()
  io::print(junk())
  io::print(s[0])`,
		// A temporary a returned borrow cannot be of.
		"a computed key given by value": `let xs = ["a {1}", "b"]
  let r = first(&xs, "k {junk()}")
  io::print(junk())
  io::print(r.*)`,
	}
	for name, body := range cases {
		extra := ""
		if before, after, ok := strings.Cut(body, "\n---\n"); ok {
			extra, body = before+"\n\n", "  "+after
		} else {
			body = "  " + body
		}
		program := soundnessPrelude + decls + extra + "fn main() {\n" + body + "\n}\n"
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkRefusedOrSound(t, program, 0)
		})
	}
}
