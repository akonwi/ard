package native

import "testing"

const operandsDecls = `fn churn() Int {
  let j = ["x {3}", "y {4}", "w {5}", "v {6}"]
  j.size()
}

fn consume(own xs: [Str]) Int {
  let n = churn()
  xs.size()
}

fn takel(own xs: [Str]) Str {
  let n = churn()
  "t {xs.size()}"
}

fn clear(xs: &mut [Str]) Int {
  xs.* = ["c {1}"]
  let n = churn()
  1
}

fn grows(s: &mut Str) Str {
  s.* = "new {9} {9}"
  let n = churn()
  "r"
}

fn first(p: &[Str]) &Str {
  &p[0]
}

fn regrow(xs: &mut [Str]) Int {
  xs.* = []
  let n = churn()
  for i in 0..30 {
    xs.push("rg {i}")
  }
  1
}

fn view(p: &[Str]) Slice<Str> {
  p.slice().expect("v")
}

fn show2(x: Str, y: Int) Str {
  "{x}/{y}"
}

fn named(a: Int, b: Str) Str {
  "{a}:{b}"
}

fn lenof(s: Str) Int {
  s.size()
}

`

// An operand read in place is in use until the expression around it has
// run. At 0868b872 a later operand that moved, changed or lent for writing
// what it read freed it first, and each program below printed what was
// left in freed memory without the collector. A string is copied where it
// is evaluated instead, and each prints what it prints with the collector.
func TestOperandsReadInPlaceOutliveLaterOperands(t *testing.T) {
	main := func(body string) string {
		return operandsDecls + "fn main() {\n  mut xs = [\"a {1}\", \"b {2}\"]\n  mut s = \"s {1} {2}\"\n" + body + "\n}\n"
	}
	runSoundCases(t, []soundCase{
		{name: "an argument, then a change", program: main("  io::print(show2(xs[0], clear(&mut xs)))"), stdout: "a 1/1\n"},
		{name: "an operator, then a change", program: main("  io::print(xs[0] + \"{clear(&mut xs)}\")"), stdout: "a 11\n"},
		{name: "a binding, then a change of it", program: main("  io::print(s + grows(&mut s))"), stdout: "s 1 2r\n"},
		{name: "a change nested in a later argument", program: main("  io::print(show2(s, lenof(grows(&mut s))))"), stdout: "s 1 2/1\n"},
		{name: "a compound assignment", program: main("  s =+ grows(&mut s)\n  io::print(s)"), stdout: "s 1 2r\n"},
		{name: "named arguments", program: main("  io::print(named(b: xs[0], a: clear(&mut xs)))"), stdout: "1:a 1\n"},
		{name: "a pattern's name", program: main("  let k = match xs.at(0) {\n    v => show2(v, clear(&mut xs)),\n    _ => \"none\",\n  }\n  io::print(k)"), stdout: "a 1/1\n"},
		{name: "through a borrow done with", program: main("  let p = &xs\n  io::print(p[0] + \"{clear(&mut xs)}\")"), stdout: "a 11\n"},
		{name: "twice in one statement", program: main("  io::print(show2(xs[0], clear(&mut xs)) + xs[0])"), stdout: "a 1/1c 1\n"},
		{name: "an argument, then a move", program: main("  io::print(show2(xs[0], consume(move xs)))"), stdout: "a 1/2\n"},
		{name: "an operator, then a move", program: main("  io::print(xs[0] + \"{consume(move xs)}\")"), stdout: "a 12\n"},
		{name: "named arguments, then a move", program: main("  io::print(named(b: xs[0], a: consume(move xs)))"), stdout: "2:a 1\n"},
		{name: "through a view", program: main("  let v = xs.slice().expect(\"s\")\n  io::print(v[0] + \"{consume(move xs)}\")"), stdout: "a 12\n"},
		{name: "through a borrow, then a move", program: main("  let r = first(&xs)\n  io::print(show2(r.*, consume(move xs)))"), stdout: "a 1/2\n"},
		{name: "a combinator's callback", program: main("  io::print(xs.at(0).map(fn(v: Str) Str { \"{clear(&mut xs)}\" + v }).or(\"d\"))"), stdout: "1a 1\n"},
		// What is read through a copy of a pointer, a view or a borrow a
		// call returns is read from what they reach. At e76c94ce these read
		// a string out of storage `regrow` had freed and used again.
		{name: "a copy of a pointer, changed through the pointer", program: main("  let p = &mut xs\n  let q = p\n  io::print(show2(q[0], regrow(p)))"), stdout: "a 1/1\n"},
		{name: "an element of a view a call returns", program: main("  io::print(view(&xs)[0] + \"{regrow(&mut xs)}\")"), stdout: "a 11\n"},
		{name: "an element of a view a call returns, through a pointer", program: main("  let p = &mut xs\n  io::print(view(p)[0] + \"{regrow(p)}\")"), stdout: "a 11\n"},
		{name: "what a borrow a call returns points at", program: main("  io::print(show2(first(&xs).*, regrow(&mut xs)))"), stdout: "a 1/1\n"},
		{name: "what a borrow a call returns points at, an operator", program: main("  io::print(first(&xs).* + \"{regrow(&mut xs)}\")"), stdout: "a 11\n"},
		{name: "an element of a view a call returns, unwrapped", program: main("  io::print(show2(view(&xs).at(0).or(\"d\"), regrow(&mut xs)))"), stdout: "a 1/1\n"},
		{
			name:    "a function's result",
			program: operandsDecls + "fn f() Str {\n  mut xs = [\"a {1}\", \"b {2}\"]\n  show2(xs[0], clear(&mut xs))\n}\n\nfn main() {\n  io::print(f())\n}\n",
			stdout:  "a 1/1\n",
		},
	})
}

// The storage an assignment writes into is read before its value is worked
// out. At 0868b872 a value that moved the list being assigned into was
// accepted, and wrote into the freed list, or freed it twice.
func TestAssignmentsIntoWhatTheirValueMovesAreRefused(t *testing.T) {
	runRefusedCases(t, []refusedCase{
		{
			name:    "through a borrow of the list",
			program: operandsDecls + "fn main() {\n  mut xs = [\"a {1}\", \"b {2}\"]\n  let p = &mut xs\n  p[0] = takel(move xs)\n  io::print(\"x\")\n}\n",
			message: "`xs` is moved while `p` still borrows it for writing",
			line:    60,
			stdout:  "x\n",
		},
		{
			name:    "through a parameter",
			program: operandsDecls + "fn set(xs: &mut [Str]) {\n  xs[0] = \"{clear(xs)}\"\n}\n\nfn main() {\n  mut xs = [\"a {1}\", \"b {2}\"]\n  set(&mut xs)\n  io::print(xs[0])\n}\n",
			message: "what `xs` points at is used for writing before the assignment writes where it reads",
			line:    58,
			// The collector keeps the list `clear` replaced, and the
			// assignment writes into it, where nothing sees it.
			stdout: "c 1\n",
		},
	})
}
