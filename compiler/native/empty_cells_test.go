package native

import "testing"

// `&mut` of an empty Maybe or a literal is a cell the statement owns
// outright. At 80d25882 `&mut Maybe::new<Note>()` was refused as `&mut` of
// a value the statement does not own. Bound, the cell frees what is
// written into it; given to a call, what the call writes is freed with the
// statement. A value another owner holds on some path stays refused.
func TestWritableCellsOfValuesWithNoStorage(t *testing.T) {
	const decls = `struct Note {
  title: Str,
}

fn put(m: &mut Note?) {
  m.* = Maybe::new(Note{title: "put {1}"})
}

fn setp(m: &mut Note?) {
  m.set(Note{title: "set {2}"})
}

fn restr(s: &mut Str) {
  s.* = "r {3}"
}

fn add(xs: &mut [Str]) {
  for i in 0..20 {
    xs.push("p {i}")
  }
}

`
	runSoundCases(t, []soundCase{
		{
			name: "bound",
			program: decls + `fn main() {
  let b: &mut Int? = &mut Maybe::new<Int>()
  b.* = Maybe::new(3)
  let c: &mut Note? = &mut Maybe::new<Note>()
  c.* = Maybe::new(Note{title: "x {1}"})
  setp(c)
  let l: &mut [Str]? = &mut Maybe::new<[Str]>()
  l.* = Maybe::new(["a {1}"])
  let s = &mut "lit"
  restr(s)
  io::print("{b.*.or(0)} {c.*.expect("t").title} {l.*.expect("l").size()} {s.*}")
}
`,
			stdout: "3 set 2 1 r 3\n",
		},
		{
			name: "given to a call that replaces the value",
			program: decls + `fn main() {
  put(&mut Maybe::new<Note>())
  setp(&mut Maybe::new<Note>())
  put(&mut { Maybe::new<Note>() })
  restr(&mut "lit")
  io::print("ok")
}
`,
			stdout: "ok\n",
		},
	})
	runRefusedCases(t, []refusedCase{
		{
			name: "a binding's value in a block",
			program: decls + `fn main() {
  let xs = ["a {1}", "b {2}"]
  add(&mut { xs })
  io::print("{xs.size()} {xs[0]}")
}
`,
			message: "`&mut` of a value this statement does not own cannot be written through",
			line:    25,
			stdout:  "2 a 1\n",
		},
		{
			name: "an empty Maybe or a binding's value",
			program: decls + `fn main() {
  let m = Maybe::new(Note{title: "m {1}"})
  let c = m.is_some()
  put(&mut (match c {
    true => m,
    false => Maybe::new<Note>(),
  }))
  io::print(m.expect("t").title)
}
`,
			message: "`&mut` of a value this statement does not own cannot be written through",
			line:    26,
			stdout:  "m 1\n",
		},
	})
}
