package native

import "testing"

// A binding moved or lent for writing part way through a statement is in
// the way of a binding holding a loan of it used later in that statement.
// At 2f96ab4f each hazard below was accepted, and without the collector
// read what had been freed: `r` read `s` after `consume` freed it, and
// `first` an element `set0` had replaced. Each twin does the same in the
// other order. A name that copies implicitly copies the element instead.
func TestAccessesWithinAStatementFollowTheOrderItRuns(t *testing.T) {
	const decls = `fn consume(own xs: [Int]) Int {
  xs.size()
}

fn total(xs: &[Int]) Int {
  mut t = 0
  for x in xs.* {
    t =+ x
  }
  t
}

fn both(own xs: [Int], v: Int) Int {
  xs.size() + v
}

fn both2(v: Int, own xs: [Int]) Int {
  xs.size() + v
}

fn set0(xs: &mut [[Int]]) Int {
  xs[0] = [9, 9, 9, 9, 9]
  1
}

fn sets0(xs: &mut [Str]) Int {
  xs[0] = "z {9}"
  1
}

fn churn() Int {
  let ys: &mut [[Int]] = &mut []
  for i in 0..50 {
    ys.push([i, i, i, i])
  }
  ys.size()
}

`
	runRefusedCases(t, []refusedCase{
		{
			name: "a move, then a use of a borrow of it",
			program: decls + `fn main() {
  let s = [1, 2]
  let r = &s
  let n = consume(move s) + churn() + total(r)
  io::print("{n}")
}
`,
			message: "`s` is moved while `r` still borrows it",
			line:    42,
			stdout:  "56\n",
		},
		{
			name: "named arguments, evaluated in the order written",
			program: decls + `fn main() {
  let s = [1, 2]
  let r = &s
  io::print("{both2(xs: move s, v: churn() + r.*[0])}")
}
`,
			message: "`s` is moved while `r` still borrows it",
			line:    42,
			stdout:  "54\n",
		},
		{
			name: "a lend for writing, then a name for an element",
			program: decls + `fn main() {
  mut xs = [[1, 2], [3]]
  let first = xs[0]
  let n = set0(&mut xs) + churn() + first[0] + first[1]
  io::print("{n} {xs[0].size()}")
}
`,
			message: "`xs` is borrowed for writing while `first` still borrows it",
			line:    42,
			stdout:  "55 5\n",
		},
	})
	runSoundCases(t, []soundCase{
		{
			// The function returns a catch block's value: what follows
			// the try does not run after it.
			name: "a move in a catch block, a use of a borrow after the try",
			program: decls + `fn may(c: Bool) Int!Str {
  match c {
    true => Result::err("no"),
    false => Result::ok(1),
  }
}

fn f(c: Bool) Int {
  let s = [1, 2]
  let r = &s
  let n = try may(c) -> _ {
    let k = consume(move s)
    k + churn()
  }
  n + total(r)
}

fn main() {
  io::print("{f(true)} {f(false)}")
}
`,
			stdout: "53 4\n",
		},
		{
			name: "a use of a borrow, then a move",
			program: decls + `fn main() {
  let s = [1, 2]
  let r = &s
  let n = total(r) + consume(move s)
  io::print("{n}")
}
`,
			stdout: "5\n",
		},
		{
			name: "named arguments, the borrow's use written first",
			program: decls + `fn main() {
  let s = [1, 2]
  let r = &s
  io::print("{both(v: r.*[0], xs: move s)}")
}
`,
			stdout: "3\n",
		},
		{
			name: "a name for an element, then a lend for writing",
			program: decls + `fn main() {
  mut xs = [[1, 2], [3]]
  let first = xs[0]
  let n = first[0] + first[1] + set0(&mut xs)
  io::print("{n} {xs[0].size()}")
}
`,
			stdout: "4 5\n",
		},
		{
			name: "a name that copies, after a lend for writing",
			program: decls + `fn main() {
  mut xs = ["a {1}", "b {2}"]
  let first = xs[0]
  let n = sets0(&mut xs) + churn() + "{first}".size()
  io::print("{n} {xs[0]}")
}
`,
			stdout: "55 z 9\n",
		},
	})
}
