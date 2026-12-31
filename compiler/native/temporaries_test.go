package native

import "testing"

// A borrow a call returns may be of an argument given by value: a slice
// of the list it is given. When some value the argument may be, not every
// one, is a temporary (the default of an `or`, one branch of a
// conditional, the result of a block), the borrow may outlast it, and the
// call is refused where it is made, for every shape of borrow returned.
func TestBorrowsOfArgumentsThatMayBeTemporaries(t *testing.T) {
	const decl = `fn whole(data: [Str]) Slice<Str> {
  data.slice().expect("the whole list")
}

fn maybe_view(data: [Str]) Slice<Str>? {
  data.slice(start: 0)
}

fn maybe_list(i: Int) [Str]? {
  if i == 0 {
    Maybe::new(["m {i}"])
  } else {
    Maybe::new()
  }
}

fn pick(xs: &[Str]) &[Str] {
  xs
}

`
	const message = "the call returns a borrow, and one of its arguments is a value that is gone after this statement"
	runRefusedCases(t, []refusedCase{
		{
			name: "an or with a new default",
			program: decl + `fn main() {
  for i in [0, 1] {
    let m = maybe_list(i)
    let v = whole(m.or(["d {i}", "e"]))
    io::print(v[0])
  }
}
`,
			line:    24,
			message: message,
			stdout:  "m 0\nd 1\n",
		},
		{
			name: "a conditional with a new value in one branch",
			program: decl + `fn main() {
  let keep = ["k {1}"]
  for i in [0, 1] {
    let v = whole(match i == 0 {
      true => keep,
      false => ["d {i}", "e"],
    })
    io::print(v[0])
  }
}
`,
			line:    24,
			message: message,
			stdout:  "k 1\nd 1\n",
		},
		{
			name: "a block whose value is new",
			program: decl + `fn main() {
  let v = whole({
    let n = 2
    ["b {n}"]
  })
  io::print(v[0])
}
`,
			line:    22,
			message: message,
			stdout:  "b 2\n",
		},
		{
			name: "a Maybe of a borrow",
			program: decl + `fn main() {
  for i in [0, 1] {
    let m = maybe_list(i)
    let v = maybe_view(m.or(["d {i}", "e"])).expect("b")
    io::print(v[0])
  }
}
`,
			line:    24,
			message: message,
			stdout:  "m 0\nd 1\n",
		},
		{
			name: "a closure's result",
			program: decl + `fn main() {
  let f = fn(data: [Str]) Slice<Str> {
    data.slice().expect("w")
  }
  for i in [0, 1] {
    let m = maybe_list(i)
    let v = f(m.or(["d {i}", "e"]))
    io::print(v[0])
  }
}
`,
			line:    27,
			message: message,
			stdout:  "m 0\nd 1\n",
		},
		{
			name: "a pointer to an or with a new default",
			program: decl + `fn main() {
  for i in [0, 1] {
    let m = maybe_list(i)
    let v = pick(&m.or(["d {i}", "e"]))
    io::print(v[0])
  }
}
`,
			line:    24,
			message: message,
			stdout:  "m 0\nd 1\n",
		},
		{
			name: "a closure made in the call that returns a borrow of what it keeps",
			program: decl + `fn mkf(n: Int) fn() &Str {
  let s = "cap {n}"
  fn() &Str {
    &s
  }
}

fn call(f: fn() &Str) &Str {
  f()
}

fn main() {
  let v = call(mkf(1))
  io::print(v.*)
}
`,
			line:    33,
			message: message,
			stdout:  "cap 1\n",
		},
		{
			name: "a slice of an or with a new default",
			program: decl + `fn main() {
  for i in [0, 1] {
    let m = maybe_list(i)
    let v = m.or(["d {i}", "e"]).slice(start: 0).expect("b")
    io::print(v[0])
  }
}
`,
			line:    24,
			message: "`v` is a slice of a value that is freed when the statement that makes it is done",
			stdout:  "m 0\nd 1\n",
		},
	})
	runSoundCases(t, []soundCase{
		{
			name: "a lookup with a key made in the call",
			program: decl + `fn get(xs: &[Str], key: Str) &Str {
  &xs[key.size() % 2]
}

fn main() {
  let xs = ["a {1}", "b {2}"]
  let k = 1
  let v = get(&xs, "k {k}")
  io::print(v.*)
}
`,
			stdout: "b 2\n",
		},
		{
			name: "an or whose default a binding holds",
			program: decl + `fn main() {
  let d = ["d {1}", "e"]
  for i in [0, 1] {
    let m = maybe_list(i)
    let v = whole(m.or(d))
    io::print(v[0])
  }
}
`,
			stdout: "m 0\nd 1\n",
		},
		{
			name: "a Maybe of a borrow of a value nothing ties it to",
			program: decl + `fn first_of(xs: &[Str], key: Str) Str? {
  if key.size() > 0 {
    xs.at(0)
  } else {
    Maybe::new()
  }
}

fn main() {
  let xs = ["a {1}"]
  let k = 3
  io::print(first_of(&xs, "k {k}").or("none"))
}
`,
			stdout: "a 1\n",
		},
	})
}
