package native

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/ownership"
)

// soundnessPrelude declares what the programs below share: a struct that
// holds a string and nothing else that owns storage, so it copies
// implicitly, and functions that take or lend values of it and of lists.
const soundnessPrelude = `use ard/io

struct Tok {
  text: Str,
  n: Int,
}

fn make(i: Int) Tok {
  Tok{text: "t{i}", n: i}
}

fn sink(own t: Tok) Int {
  t.n
}

fn sinkl(own xs: [Str]) Int {
  xs.size()
}

fn sinkn(own xs: [[Int]]) Int {
  xs.size()
}

fn sinkt(own xs: [Tok]) Int {
  xs.size()
}

fn two(own t: Tok, n: Int) Int {
  t.n + n
}

fn fails(i: Int) Int!Str {
  if i > 0 {
    Result::err("bad {i}")
  } else {
    Result::ok(i)
  }
}

`

// soundCase is a program that prints the same with the collector off as
// with it on, and leaves nothing allocated when it exits.
type soundCase struct {
	name    string
	program string
	stdout  string
	// changesInPlace marks a program that changes a value through the
	// `mut` binding that holds it, which only a project without the
	// collector can do. Its stdout is what a program that does so through
	// a pointer prints with the collector.
	changesInPlace bool
	// uses is the program's imports beyond the prelude's, which come
	// before it.
	uses string
}

// runSoundCases builds each program with the collector on, and with it off
// for debugging and for release. The collector is the oracle: each build
// must print stdout, and the builds without it must free everything. A
// debug build writes over what it frees, so a value read after it was
// freed shows up in what the program prints.
func runSoundCases(t *testing.T, cases []soundCase) {
	t.Helper()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	for _, tt := range cases {
		source := tt.uses + soundnessPrelude + tt.program
		if !tt.changesInPlace {
			t.Run(tt.name+"/collector", func(t *testing.T) {
				t.Parallel()
				cmd := exec.Command(buildForTest(t, source))
				cmd.Env = virtualTime()
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("run: %v\nstdout:\n%s", err, out)
				}
				if string(out) != tt.stdout {
					t.Fatalf("stdout = %q, want %q", out, tt.stdout)
				}
			})
		}
		for _, debug := range []bool{true, false} {
			mode := "release"
			if debug {
				mode = "debug"
			}
			t.Run(tt.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				stdout, live := runFreeing(t, source, debug)
				if stdout != tt.stdout {
					t.Fatalf("stdout = %q, want %q", stdout, tt.stdout)
				}
				if live != 0 {
					t.Errorf("%d objects live at exit, want none", live)
				}
			})
		}
	}
}

// runFreeing builds source with the collector off, runs it, and returns
// what it wrote and how many objects were still allocated when it exited.
func runFreeing(t *testing.T, source string, debug bool) (string, int) {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "program")
	buildWithoutCollector(t, source, BuildOptions{Output: binary, Debug: debug})
	cmd := exec.Command(binary)
	cmd.Dir = filepath.Dir(binary)
	cmd.Env = virtualTime("ARD_GC_TRACE=1")
	var out, errs bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errs
	if err := cmd.Run(); err != nil {
		t.Fatalf("run: %v\nstdout:\n%s\nstderr:\n%s", err, out.String(), errs.String())
	}
	var collections, live int
	if _, err := fmt.Sscanf(errs.String(), "ard: %d collections, %d objects live", &collections, &live); err != nil {
		t.Fatalf("stderr = %q: %v\nstdout:\n%s", errs.String(), err, out.String())
	}
	return out.String(), live
}

// refusedCase is a program that is refused without the collector, and
// builds and prints stdout with it.
type refusedCase struct {
	name    string
	program string
	// message is the first error the ownership check gives, and line the
	// line of the program, after the prelude, it is on.
	message string
	line    int
	stdout  string
	// uses is the program's imports beyond the prelude's, which come
	// before it.
	uses string
}

func runRefusedCases(t *testing.T, cases []refusedCase) {
	t.Helper()
	for _, tt := range cases {
		offset := strings.Count(tt.uses+soundnessPrelude, "\n")
		source := tt.uses + soundnessPrelude + tt.program
		t.Run(tt.name+"/refused", func(t *testing.T) {
			program, err := singleOwnerFrontendForTest("main.ard", source)
			if err != nil {
				t.Fatalf("frontend: %v", err)
			}
			found := ownership.Check(program, ownership.Options{Include: FollowsOwnership})
			var got []string
			for _, d := range found {
				got = append(got, fmt.Sprintf("%d: %s", int(d.Pos.Line)-offset, d.Message))
			}
			want := fmt.Sprintf("%d: %s", tt.line, tt.message)
			if len(got) == 0 || got[0] != want {
				t.Fatalf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(got, "\n  "), want)
			}
		})
		t.Run(tt.name+"/collector", func(t *testing.T) {
			t.Parallel()
			if _, err := exec.LookPath("cc"); err != nil {
				t.Skip("no C compiler available")
			}
			cmd := exec.Command(buildForTest(t, source))
			cmd.Env = virtualTime()
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("run: %v\nstdout:\n%s", err, out)
			}
			if string(out) != tt.stdout {
				t.Fatalf("stdout = %q, want %q", out, tt.stdout)
			}
		})
	}
}

// A parameter given by value is the function's own copy, freed as it
// returns, so a borrow of it cannot be returned without the collector. With
// the collector the copy lives as long as the borrow does, and the program
// is valid.
func TestBorrowsOfParametersAreNotReturned(t *testing.T) {
	runRefusedCases(t, []refusedCase{
		{
			name: "a field of a parameter",
			program: `fn text_of(t: Tok) &Str {
  &t.text
}

fn main() {
  let t = Tok{text: "hello {1}", n: 1}
  let r = text_of(t)
  io::print(r.*)
  io::print(t.text)
}
`,
			line:    2,
			message: "the function returns a borrow of its parameter `t`, which does not outlive it",
			stdout:  "hello 1\nhello 1\n",
		},
		{
			name: "a field of the receiver",
			program: `impl Tok {
  fn text_ref() &Str {
    &self.text
  }
}

fn main() {
  let t = Tok{text: "hello {1}", n: 1}
  io::print(t.text_ref().*)
}
`,
			line:    3,
			message: "the method returns a borrow of `self`, which does not outlive it",
			stdout:  "hello 1\n",
		},
		{
			name: "a whole parameter",
			program: `fn whole(t: Tok) &Tok {
  &t
}

fn main() {
  let t = Tok{text: "hello {1}", n: 1}
  io::print(whole(t).text)
}
`,
			line:    2,
			message: "the function returns a borrow of its parameter `t`, which does not outlive it",
			stdout:  "hello 1\n",
		},
		{
			name: "an optional parameter",
			program: `fn some(m: Str?) &Str? {
  &m
}

fn main() {
  let m: Str? = Maybe::new("hello {1}")
  io::print(some(m).or("none"))
}
`,
			line:    2,
			message: "the function returns a borrow of its parameter `m`, which does not outlive it",
			stdout:  "hello 1\n",
		},
		{
			name: "an own parameter",
			program: `fn text_of(own t: Tok) &Str {
  &t.text
}

fn main() {
  let r = text_of(Tok{text: "hello {1}", n: 1})
  io::print(r.*)
}
`,
			line:    2,
			message: "the function returns a borrow of its parameter `t`, which does not outlive it",
			stdout:  "hello 1\n",
		},
		{
			name: "a parameter in a Maybe",
			program: `fn text_of(t: Tok) (&Str)? {
  Maybe::new(&t.text)
}

fn main() {
  let t = Tok{text: "hello {1}", n: 1}
  match text_of(t) {
    r => io::print(r.*),
    _ => (),
  }
}
`,
			line:    2,
			message: "the function returns a borrow of its parameter `t`, which does not outlive it",
			stdout:  "hello 1\n",
		},
		{
			name: "a local in a catch block",
			program: `fn text_of(n: Int) (&Str)!Str {
  let s = "local {n}"
  let v = try fails(n) -> e {
    Result::ok(&s)
  }
  Result::err("none {v}")
}

fn main() {
  match text_of(1) {
    ok(r) => io::print(r.*),
    err(e) => io::print(e),
  }
}
`,
			line:    4,
			message: "the function returns a borrow of `s`, which does not outlive it",
			stdout:  "local 1\n",
		},
	})
}

// A name a pattern binds owns the part it names only when the match owns
// its subject. A subject read where something else keeps it, a binding in
// a wrapper or a block's value, leaves the name part of that: it was
// freed by both, once with the name and once with what kept it.
func TestPatternsOverValuesTheMatchDoesNotOwn(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "a binding in a Maybe",
			program: `fn main() {
  let t = make(1)
  match Maybe::new(t) {
    s => io::print(s.text),
    _ => (),
  }
  io::print(t.text)
}
`,
			stdout: "t1\nt1\n",
		},
		{
			name: "a list in a Maybe",
			program: `fn main() {
  let xs = [make(1), make(2)]
  match Maybe::new(xs) {
    s => io::print("{s.size()}"),
    _ => (),
  }
  io::print("{xs.size()}")
}
`,
			stdout: "2\n2\n",
		},
		{
			name: "a list in a Maybe, moved",
			program: `fn main() {
  let xs = [make(1), make(2)]
  match Maybe::new(xs) {
    s => io::print("{sinkt(move s)}"),
    _ => (),
  }
}
`,
			stdout: "2\n",
		},
		{
			name: "a binding in a block",
			program: `fn main() {
  let t = make(1)
  match ({ Maybe::new(t) }) {
    s => io::print(s.text),
    _ => (),
  }
  io::print(t.text)
}
`,
			stdout: "t1\nt1\n",
		},
		{
			name: "a binding in one branch of a conditional",
			program: `fn main() {
  let t = make(1)
  let c = t.n > 0
  match ({ if c { Maybe::new(t) } else { Maybe::new(make(2)) } }) {
    s => io::print(s.text),
    _ => (),
  }
  io::print(t.text)
}
`,
			stdout: "t1\nt1\n",
		},
		{
			name: "a value unwrapped from a binding",
			program: `fn main() {
  let r: Tok?!Str = Result::ok(Maybe::new(make(1)))
  match r.or(Maybe::new()) {
    s => io::print(s.text),
    _ => (),
  }
  io::print("{r.is_ok()}")
}
`,
			stdout: "t1\ntrue\n",
		},
		{
			name: "a union in a block",
			program: `type U = Tok | Str

fn main() {
  let t = make(1)
  match ({
    let u: U = t
    u
  }) {
    Tok(s) => io::print(s.text),
    Str(s) => io::print(s),
  }
  let v: U = make(2)
  match ({ v }) {
    Tok(s) => io::print(s.text),
    Str(s) => io::print(s),
  }
  io::print(t.text)
}
`,
			stdout: "t1\nt2\nt1\n",
		},
	})
}

// madeDecl declares functions that return new collections inside a Result
// or a Maybe.
const madeDecl = `struct Bag {
  toks: [Tok],
}

fn call() [Tok]!Str {
  Result::ok([make(1), make(2)])
}

fn mcall() [Tok]? {
  Maybe::new([make(1), make(2)])
}

fn mapcall() [Str: Tok]!Str {
  Result::ok(["a": make(1), "b": make(2)])
}

fn bagcall() Bag!Str {
  Result::ok(Bag{toks: [make(1), make(2)]})
}

fn arrcall() [Tok; 2]!Str {
  Result::ok([make(1), make(2)])
}

fn paircall() ([Tok], Str)!Str {
  Result::ok(([make(1)], "s {2}"))
}

`

// A value unwrapped from one a call made is as new as the call's: nothing
// else holds it. A loop over it walked a list that had been freed with the
// Result it came out of, when the statement that made it was done.
func TestValuesUnwrappedFromNewOnes(t *testing.T) {
	cases := []soundCase{
		{
			name: "a loop over expect",
			program: `fn main() {
  for x in call().expect("no") {
    io::print(x.text)
  }
}
`,
			stdout: "t1\nt2\n",
		},
		{
			name: "a loop over or",
			program: `fn main() {
  for x in mcall().or([]) {
    io::print(x.text)
  }
}
`,
			stdout: "t1\nt2\n",
		},
		{
			name: "a loop over a Maybe's expect, with its index",
			program: `fn main() {
  for x, i in mcall().expect("no") {
    io::print("{i} {x.text}")
  }
}
`,
			stdout: "0 t1\n1 t2\n",
		},
		{
			name: "a loop over try",
			program: `fn walk() Int!Str {
  for x in try call() {
    io::print(x.text)
  }
  Result::ok(1)
}

fn main() {
  walk().expect("no")
}
`,
			stdout: "t1\nt2\n",
		},
		{
			name: "a loop over a field of what expect unwraps",
			program: `fn main() {
  for x in bagcall().expect("no").toks {
    io::print(x.text)
  }
}
`,
			stdout: "t1\nt2\n",
		},
		{
			name: "a loop over a map",
			program: `fn main() {
  for k, v in mapcall().expect("no") {
    io::print("{k} {v.text}")
  }
}
`,
			stdout: "a t1\nb t2\n",
		},
		{
			name: "a loop over a fixed array",
			program: `fn main() {
  for x in arrcall().expect("no") {
    io::print(x.text)
  }
}
`,
			stdout: "t1\nt2\n",
		},
		{
			name: "a loop over a block's value",
			program: `fn main() {
  for x in ({ call().expect("no") }) {
    io::print(x.text)
  }
  for x in ({ mcall().or([]).copy() }) {
    io::print(x.text)
  }
}
`,
			stdout: "t1\nt2\nt1\nt2\n",
		},
		{
			name: "a loop that leaves early",
			program: `fn main() {
  for x in call().expect("no") {
    io::print(x.text)
    break
  }
}
`,
			stdout: "t1\n",
		},
		{
			name: "a tuple taken apart",
			program: `fn main() {
  let a, b = paircall().expect("no")
  io::print("{a.size()} {b}")
}
`,
			stdout: "1 s 2\n",
		},
		{
			name: "a field bound",
			program: `fn main() {
  let toks = bagcall().expect("no").toks
  io::print("{toks.size()} {toks.at(1).or(make(0)).text}")
}
`,
			stdout: "2 t2\n",
		},
		{
			name: "read in place",
			program: `fn main() {
  io::print("{call().expect("no").size()} {bagcall().expect("no").toks.at(0).or(make(0)).text}")
  match bagcall().expect("no").toks.at(1) {
    t => io::print(t.text),
    _ => (),
  }
}
`,
			stdout: "2 t1\nt2\n",
		},
	}
	for i := range cases {
		cases[i].program = madeDecl + cases[i].program
	}
	runSoundCases(t, cases)
}

// leaveDecl declares what the programs below take and how they leave part
// way through: a Result that fails for a positive number, and a Maybe that
// is empty for one.
const leaveDecl = `struct Holder {
  tok: Tok,
  n: Int,
}

struct Lists {
  items: [Str],
  n: Int,
}

fn maybe(i: Int) Int? {
  if i > 0 {
    Maybe::new()
  } else {
    Maybe::new(i)
  }
}

fn three(own t: Tok, own u: Tok, n: Int) Int {
  t.n + u.n + n
}

fn keepl(own xs: [Str], n: Int) Int {
  xs.size() + n
}

`

// A value an expression takes is made before the operands after it. When
// one of those leaves the function with `try`, or the loop around it with
// `break`, the value is left in flight: the binding it was moved out of has
// given it up, and the expression that would have taken it never runs.
func TestValuesInFlightWhenAnOperandLeaves(t *testing.T) {
	run := func(body string) string {
		return `fn run(i: Int) Int!Str {
` + body + `
}

fn main() {
  for i in [0, 1] {
    match run(i) {
      ok(n) => io::print("ok {n}"),
      err(e) => io::print(e),
    }
  }
}
`
	}
	cases := []soundCase{
		{name: "a moved binding before a try", program: run(`  let t = make(7)
  Result::ok(two(move t, try fails(i)))`), stdout: "ok 7\nbad 1\n"},
		{name: "a new value before a try", program: run(`  Result::ok(two(make(7), try fails(i)))`), stdout: "ok 7\nbad 1\n"},
		{name: "a copy before a try", program: run(`  let t = make(7)
  let h = Holder{tok: t, n: try fails(i)}
  Result::ok(h.tok.n + t.n)`), stdout: "ok 14\nbad 1\n"},
		{name: "two values before a try", program: run(`  let t = make(7)
  Result::ok(three(move t, make(1), try fails(i)))`), stdout: "ok 8\nbad 1\n"},
		{name: "a try in a nested call", program: run(`  let t = make(7)
  Result::ok(two(move t, sink(make(try fails(i)))))`), stdout: "ok 7\nbad 1\n"},
		{name: "a field of a struct literal", program: run(`  let h = Holder{tok: make(7), n: try fails(i)}
  Result::ok(h.tok.n + h.n)`), stdout: "ok 7\nbad 1\n"},
		{name: "an element of a list literal", program: run(`  let xs = [make(7), make(try fails(i))]
  Result::ok(xs.size())`), stdout: "ok 2\nbad 1\n"},
		{name: "a list in a struct literal", program: run(`  let l = Lists{items: ["a {i}"], n: try fails(i)}
  Result::ok(l.items.size())`), stdout: "ok 1\nbad 1\n"},
		{name: "a list before a try", program: run(`  let xs = ["a {i}", "b"]
  Result::ok(keepl(move xs, try fails(i)))`), stdout: "ok 2\nbad 1\n"},
		{name: "an entry of a map literal", program: run(`  let m: [Str: Tok] = ["a": make(7), "b": make(try fails(i))]
  Result::ok(m.size())`), stdout: "ok 2\nbad 1\n"},
		{name: "an element of a tuple", program: run(`  let a, b = (make(7), try fails(i))
  Result::ok(a.n + b)`), stdout: "ok 7\nbad 1\n"},
		{name: "a try on a Maybe", program: `fn run(i: Int) Int? {
  let t = make(7)
  Maybe::new(two(move t, try maybe(i)))
}

fn main() {
  for i in [0, 1] {
    io::print("{run(i).or(-1)}")
  }
}
`, stdout: "7\n-1\n"},
		{name: "a try with a catch block", program: `fn run(i: Int) Int {
  let t = make(7)
  two(move t, try fails(i) -> e {
    -1
  })
}

fn main() {
  io::print("{run(0)} {run(1)}")
}
`, stdout: "7 -1\n"},
		{name: "a break in a block", program: `fn run() Int {
  mut s = 0
  for i in [1, 2, 3] {
    s =+ two(make(i), {
      if i == 2 {
        break
      }
      i
    })
  }
  s
}

fn main() {
  io::print("{run()}")
}
`, stdout: "2\n"},
		{name: "a function value's own parameter", program: run(`  let f = fn(own t: Tok, n: Int) Int { t.n + n }
  let t = make(7)
  Result::ok(f(move t, try fails(i)))`), stdout: "ok 7\nbad 1\n"},
	}
	for i := range cases {
		cases[i].program = leaveDecl + cases[i].program
	}
	runSoundCases(t, cases)
}

// A binding that is bound both to an element read where it is and to a
// value of its own cannot both own what it holds and not: it owns it, and
// takes a copy of an element it is bound to. It owned nothing before, and
// the values of its own it held were never freed.
func TestBindingsAssignedAnElement(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "assigned an element of a fixed array",
			program: `fn main() {
  let arr: [Str; 2] = ["a {1}", "b {2}"]
  mut x = "z {3}"
  io::print(x)
  x = arr[1]
  io::print(x)
}
`,
			stdout: "z 3\nb 2\n",
		},
		{
			name: "assigned elements in a loop",
			program: `fn main() {
  let xs = ["a {1}", "b {2}"]
  mut x = "z {3}"
  for i in [0, 1] {
    x = xs[i]
    io::print(x)
  }
  io::print(x)
}
`,
			stdout: "a 1\nb 2\nb 2\n",
		},
		{
			name: "declared from an element and assigned another value",
			program: `fn main() {
  let xs = ["a {1}", "b {2}"]
  mut x = xs[0]
  io::print(x)
  x = "q {3}"
  io::print(x)
}
`,
			stdout: "a 1\nq 3\n",
		},
		{
			name: "a struct of strings",
			program: `fn main() {
  let ts = [make(1), make(2)]
  mut x = make(3)
  x = ts[1]
  io::print(x.text)
  mut y = ts[0]
  y = make(4)
  io::print(y.text)
}
`,
			stdout: "t2\nt4\n",
		},
		{
			name: "only ever elements",
			program: `fn main() {
  let xs = ["a {1}", "b {2}"]
  mut x = xs[0]
  for i in [0, 1] {
    x = xs[i]
  }
  io::print(x)
}
`,
			stdout: "b 2\n",
		},
	})
}

// A binding that owns what it holds takes an element it is bound to, and
// an element that owns storage cannot be taken out of its collection
// without a copy. The error is where the element is read, which is where
// `.copy()` goes. With the collector the program is valid.
func TestElementsThatMoveAreNotAssigned(t *testing.T) {
	runRefusedCases(t, []refusedCase{
		{
			name: "assigned",
			program: `fn main() {
  let xs = [[1], [2, 3]]
  mut x: [Int] = [9]
  x = xs[1]
  io::print("{x.size()}")
}
`,
			line:    4,
			message: "an element cannot be moved out of the collection it is read from",
			stdout:  "2\n",
		},
		{
			name: "declared from one and assigned another value",
			program: `fn main() {
  let xs = [[1], [2, 3]]
  mut x = xs[0]
  io::print("{x.size()}")
  x = [4, 5, 6]
  io::print("{x.size()}")
}
`,
			line:    3,
			message: "an element cannot be moved out of the collection it is read from",
			stdout:  "1\n3\n",
		},
	})
}

// A name bound to part of another binding's value, of a type that copies
// implicitly, holds a value of its own in the program's terms, and reads
// it in place only as an optimisation. When the binding it reads is moved,
// reassigned or changed while the name is still in use, the name takes a
// copy where it is bound. Before, it read what had been freed.
func TestNamesReadInPlaceOutliveWhatTheyRead(t *testing.T) {
	cases := []soundCase{
		{
			name: "an element of a list that is moved",
			program: `fn main() {
  let xs = ["a {1}", "b"]
  let x = xs[0]
  let n = sinkl(move xs)
  io::print(x)
  io::print("{n}")
}
`,
			stdout: "a 1\n2\n",
		},
		{
			name: "a pattern over an element of a list that is moved",
			program: `fn main() {
  let xs = ["a {1}", "b"]
  match xs.at(0) {
    s => {
      sinkl(move xs)
      io::print(s)
    },
    _ => (),
  }
}
`,
			stdout: "a 1\n",
		},
		{
			name: "an element of a fixed array that is reassigned",
			program: `fn main() {
  mut arr: [Str; 2] = ["a {1}", "b {2}"]
  let x = arr[0]
  arr = ["c {3}", "d {4}"]
  io::print(x)
  io::print(arr[1])
}
`,
			stdout: "a 1\nd 4\n",
		},
		{
			name: "an element of a fixed array that is changed",
			program: `fn main() {
  mut arr: [Tok; 2] = [make(1), make(2)]
  let x = arr[0]
  arr[0] = make(3)
  io::print(x.text)
  io::print(arr[0].text)
}
`,
			stdout: "t1\nt3\n",
		},
		{
			name: "a struct element of a list that is moved",
			program: `fn main() {
  let xs = [make(1)]
  let x = xs[0]
  sinkt(move xs)
  io::print(x.text)
}
`,
			stdout: "t1\n",
		},
		{
			name: "an element of a list that is reassigned",
			program: `fn main() {
  mut xs = ["a {1}", "b"]
  let x = xs[0]
  xs = ["c {2}"]
  io::print(x)
}
`,
			stdout: "a 1\n",
		},
		{
			name: "an element of a list that is changed in place",
			program: `fn main() {
  mut xs = ["a {1}", "b"]
  let x = xs[0]
  xs.push("c")
  xs[0] = "z"
  io::print(x)
  io::print(xs[0])
}
`,
			stdout:         "a 1\nz\n",
			changesInPlace: true,
		},
		{
			name: "a pattern over a map's value that is set",
			program: `fn main() {
  mut m: [Str: Str] = ["k": "v {1}"]
  match m.get("k") {
    v => {
      m.set("k", "w")
      io::print(v)
    },
    _ => (),
  }
}
`,
			stdout:         "v 1\n",
			changesInPlace: true,
		},
		{
			name: "a pattern over an element of a list that is reassigned",
			program: `fn main() {
  mut xs = ["a {1}", "b"]
  match xs.at(0) {
    s => {
      xs = ["q"]
      io::print(s)
    },
    _ => (),
  }
}
`,
			stdout: "a 1\n",
		},
		{
			name: "a pattern over a field that is reassigned",
			program: `struct Opt {
  tok: Tok?,
}

fn main() {
  mut o = Opt{tok: Maybe::new(make(1))}
  match o.tok {
    s => {
      o = Opt{tok: Maybe::new(make(2))}
      io::print(s.text)
    },
    _ => (),
  }
}
`,
			stdout: "t1\n",
		},
		{
			name: "a name over a name",
			program: `fn main() {
  mut xs = [Maybe::new(make(1))]
  let m = xs[0]
  match m {
    s => {
      xs = [Maybe::new(make(2))]
      io::print(s.text)
    },
    _ => (),
  }
}
`,
			stdout: "t1\n",
		},
		{
			name: "an element of a list that is borrowed for writing",
			program: `fn grow(xs: &mut [Str]) {
  xs.push("q")
  xs[0] = "z"
}

fn main() {
  mut xs = ["a {1}", "b"]
  let x = xs[0]
  grow(&mut xs)
  io::print(x)
}
`,
			stdout: "a 1\n",
		},
		{
			name: "in a loop",
			program: `fn main() {
  mut xs = ["a {1}", "b"]
  for i in [0, 1, 2] {
    let x = xs[0]
    xs = ["c {i}", "d"]
    io::print(x)
  }
}
`,
			stdout: "a 1\nc 0\nc 1\n",
		},
		{
			name: "read only before the change",
			program: `fn main() {
  mut xs = ["a {1}", "b"]
  let x = xs[0]
  io::print(x)
  xs = ["c {2}"]
  io::print(xs[0])
}
`,
			stdout: "a 1\nc 2\n",
		},
	}
	runSoundCases(t, cases)
}

// A name for a part that owns storage, a list or a map, borrows what it is
// part of: the element still belongs to its collection, and a list never
// copies implicitly. Moving or changing the collection while the name is
// in use is refused. With the collector the program is valid.
func TestNamesForElementsThatMoveBorrowTheCollection(t *testing.T) {
	runRefusedCases(t, []refusedCase{
		{
			name: "an element bound to a name",
			program: `fn main() {
  let xs = [[1], [2, 3]]
  let x = xs[1]
  sinkn(move xs)
  io::print("{x.size()}")
}
`,
			line:    4,
			message: "`xs` is moved while `x` still borrows it",
			stdout:  "2\n",
		},
		{
			name: "a pattern over an element read with at",
			program: `fn main() {
  let xs = [[1], [2, 3]]
  match xs.at(1) {
    s => {
      sinkn(move xs)
      io::print("{s.size()}")
    },
    _ => (),
  }
}
`,
			line:    5,
			message: "`xs` is moved while `s` still borrows it",
			stdout:  "2\n",
		},
	})
}

// A loop lends each item to its body, so the value it walks cannot be
// changed or moved while the loop runs, whatever its type. The loan was
// only made for a list or a map, and a loop over a fixed array of strings
// walked freed strings once the body replaced the array. With the
// collector the program is valid.
func TestLoopsBorrowWhatTheyWalk(t *testing.T) {
	runRefusedCases(t, []refusedCase{
		{
			name: "a fixed array",
			program: `fn main() {
  mut arr: [Str; 2] = ["a {1}", "b {2}"]
  for x in arr {
    arr = ["c {3}", "d {4}"]
    io::print(x)
  }
  io::print(arr[0])
}
`,
			line:    4,
			message: "`arr` is assigned while the loop or match that is reading it still borrows it",
			stdout:  "a 1\nb 2\nc 3\n",
		},
		{
			name: "what a Maybe holds",
			program: `fn main() {
  mut found: [Str]? = Maybe::new(["a {1}", "b {2}"])
  for x in found.or([]) {
    found = Maybe::new(["c {3}"])
    io::print(x)
  }
}
`,
			line:    4,
			message: "`found` is assigned while the loop or match that is reading it still borrows it",
			stdout:  "a 1\nb 2\n",
		},
	})
}

// A pointer to a name that reads its value in place, or a closure that
// reads one, uses that value as long as it is in use itself. The name had
// to copy its value, or the change be refused, only while the name was
// mentioned, and a pointer or a closure read the freed value after.
func TestNamesReachedThroughPointersAndClosures(t *testing.T) {
	const decl = `fn show(s: &Str) {
  io::print(s.*)
}

fn each(f: fn()) {
  f()
}

`
	cases := []soundCase{
		{
			name: "a pointer to an element's name",
			program: decl + `fn main() {
  mut xs = ["a {1}", "b"]
  let x = xs[0]
  let p = &x
  xs = ["c {2}"]
  show(p)
}
`,
			stdout: "a 1\n",
		},
		{
			name: "a closure that reads an element's name",
			program: decl + `fn main() {
  mut xs = ["a {1}", "b"]
  let x = xs[0]
  let f = fn() { io::print(x) }
  xs = ["c {2}"]
  each(f)
}
`,
			stdout: "a 1\n",
		},
		{
			name: "a pointer to a pattern's name",
			program: decl + `fn main() {
  mut xs = ["a {1}", "b"]
  match xs.at(0) {
    s => {
      let p = &s
      xs = ["c {2}"]
      show(p)
    },
    _ => (),
  }
}
`,
			stdout: "a 1\n",
		},
	}
	runSoundCases(t, cases)
	runRefusedCases(t, []refusedCase{
		{
			name: "a pointer to the name of an element that owns storage",
			program: `fn main() {
  let xs = [[1], [2, 3]]
  let x = xs[1]
  let p = &x
  sinkn(move xs)
  io::print("{p.size()}")
}
`,
			line:    5,
			message: "`xs` is moved while `p` still borrows it",
			stdout:  "2\n",
		},
	})
}

// A `mut` binding only ever given elements names each one where it is. One
// given an element by assignment is tied to the collection as one bound to
// it is, and if it has to copy its value, every value it is given is
// copied, not only the first.
func TestNamesAssignedAnElement(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "assigned, then the collection is replaced",
			program: `fn main() {
  mut xs = ["a {1}", "b {1}"]
  let ys = ["y {1}"]
  mut x = ys[0]
  x = xs[0]
  xs = ["c {2}"]
  io::print(x)
}
`,
			stdout: "a 1\n",
		},
		{
			name: "copied, then assigned in a loop",
			program: `fn main() {
  mut xs = ["a {1}", "b {1}"]
  mut x = xs[1]
  for i in [0, 1] {
    io::print(x)
    xs = ["c {i}", "d {i}"]
    x = xs[0]
  }
  io::print(x)
}
`,
			stdout: "b 1\nc 0\nc 1\n",
		},
		{
			name: "copied, then assigned",
			program: `fn main() {
  mut xs = ["a {1}", "b"]
  mut x = xs[0]
  xs = ["c {2}"]
  io::print(x)
  x = xs[0]
  io::print(x)
}
`,
			stdout: "a 1\nc 2\n",
		},
		{
			name: "assigned in one branch",
			program: `fn main() {
  mut xs = ["a {1}", "b"]
  let ys = ["y {1}"]
  mut x = ys[0]
  let n = xs.size()
  if n > 1 {
    x = xs[0]
  }
  xs = ["c {2}"]
  io::print(x)
}
`,
			stdout: "a 1\n",
		},
		{
			name: "assigned after the collection changed",
			program: `fn main() {
  mut xs = ["a {1}", "b"]
  let ys = ["y {1}"]
  mut x = ys[0]
  xs = ["c {2}"]
  x = xs[0]
  xs = ["d {3}"]
  io::print(x)
}
`,
			stdout: "c 2\n",
		},
		{
			name: "assigned a pattern's name",
			program: `fn main() {
  mut xs = ["a {1}", "b"]
  let ys = ["y {1}"]
  mut x = ys[0]
  match xs.at(0) {
    s => { x = s },
    _ => (),
  }
  xs = ["c {2}"]
  io::print(x)
}
`,
			stdout: "a 1\n",
		},
		{
			name: "assigned a field",
			program: `fn main() {
  mut t = make(1)
  let ys = ["y {1}"]
  mut x = ys[0]
  x = t.text
  t = make(2)
  io::print(x)
}
`,
			stdout: "t1\n",
		},
	})
	runRefusedCases(t, []refusedCase{
		{
			name: "assigned an element that owns storage",
			program: `fn main() {
  let ys = [["y"]]
  mut xs = [["a {1}"], ["b"]]
  mut x = ys[0]
  x = xs[0]
  xs = [["c {2}"]]
  io::print(x.at(0).or("none"))
}
`,
			line:    6,
			message: "`xs` is assigned while `x` still borrows it",
			stdout:  "a 1\n",
		},
	})
}

// A name for a part of what a pointer reaches, an element or a field read
// through a `&mut` binding, a `&mut` parameter or `self` in a `fn mut`
// method, reads it in place as one for a part of a binding does. What the
// pointer reaches may change while the name is in use: through the pointer
// itself, a copy of it, a call it is given to for writing, a mutating
// method on it, or a closure that captured it. A part that copies
// implicitly is then copied where the name is bound; one that owns storage
// is a borrow, and the change is refused.
func TestNamesReadThroughPointers(t *testing.T) {
	const decl = `struct Bag {
  items: [Str],
}

impl Bag {
  fn mut reset() {
    self.items = ["r {2}"]
  }

  fn mut show() {
    let x = self.items[0]
    self.reset()
    io::print(x)
  }

  fn first() Str {
    self.items[0]
  }
}

fn change(xs: &mut [Str]) {
  xs[0] = "z {3}"
  xs.push("q {1}")
}

fn count(xs: &[Str]) Int {
  xs.size()
}

`
	cases := []soundCase{
		{
			name: "a pointer binding changed in a later pass",
			program: decl + `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b"]
  let x = xs[0]
  for i in [0, 1] {
    io::print(x)
    xs[0] = "c {i}"
  }
  io::print(xs[0])
}
`,
			stdout: "a 1\na 1\nc 1\n",
		},
		{
			name: "a parameter",
			program: decl + `fn read(xs: &mut [Str]) {
  let x = xs[0]
  xs[0] = "z"
  xs.push("q {1}")
  io::print(x)
}

fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b"]
  read(xs)
  io::print(xs[0])
}
`,
			stdout: "a 1\nz\n",
		},
		{
			name: "self in a mutating method",
			program: decl + `fn main() {
  let b: &mut Bag = &mut Bag{items: ["a {1}", "b"]}
  b.show()
  io::print(b.items[0])
}
`,
			stdout: "a 1\nr 2\n",
		},
		{
			name: "a pattern over an element",
			program: decl + `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b"]
  match xs.at(0) {
    s => {
      xs[0] = "z {2}"
      io::print(s)
    },
    _ => (),
  }
}
`,
			stdout: "a 1\n",
		},
		{
			name: "a pattern over a map's value",
			program: decl + `fn main() {
  let m: &mut [Str: Str] = &mut ["k": "v {1}"]
  match m.get("k") {
    v => {
      m.set("k", "w {2}")
      io::print(v)
    },
    _ => (),
  }
}
`,
			stdout: "v 1\n",
		},
		{
			name: "a field of a pointer",
			program: decl + `fn retitle(t: &mut Tok) {
  let x = t.text
  t.text = "z {2}"
  io::print(x)
  io::print(t.text)
}

fn main() {
  let t: &mut Tok = &mut make(1)
  retitle(t)
}
`,
			stdout: "t1\nz 2\n",
		},
		{
			name: "what a pointer points at, replaced",
			program: decl + `fn replace(t: &mut Tok) {
  let x = t.text
  t.* = make(2)
  io::print(x)
}

fn main() {
  let t: &mut Tok = &mut make(1)
  replace(t)
  io::print(t.text)
}
`,
			stdout: "t1\nt2\n",
		},
		{
			name: "an element of a field of a pointer",
			program: decl + `fn refill(b: &mut Bag) {
  let x = b.items[0]
  b.items = ["r {3}"]
  io::print(x)
}

fn main() {
  let b: &mut Bag = &mut Bag{items: ["a {1}", "b"]}
  refill(b)
  io::print(b.items[0])
}
`,
			stdout: "a 1\nr 3\n",
		},
		{
			name: "a call given the pointer",
			program: decl + `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b"]
  let x = xs[0]
  change(xs)
  io::print(x)
}
`,
			stdout: "a 1\n",
		},
		{
			name: "a copy of the pointer",
			program: decl + `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b"]
  let x = xs[0]
  let ys = xs
  ys[0] = "z {2}"
  io::print(x)
}
`,
			stdout: "a 1\n",
		},
		{
			name: "a closure that captured the pointer",
			program: decl + `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b"]
  let x = xs[0]
  let f = fn() { xs[0] = "z {2}" }
  f()
  io::print(x)
}
`,
			stdout: "a 1\n",
		},
		{
			name: "a binding given loop items, changed after the loop",
			program: decl + `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b {2}"]
  mut keep = xs[0]
  for s in xs {
    keep = s
  }
  xs[1] = "z {3}"
  io::print(keep)
}
`,
			stdout: "b 2\n",
		},
		{
			name: "an element read in each pass, changed in that pass",
			program: decl + `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b"]
  for i in [0, 1] {
    let x = xs[0]
    xs[0] = "c {i}"
    io::print(x)
  }
}
`,
			stdout: "a 1\nc 0\n",
		},
		{
			name: "read only through the pointer",
			program: decl + `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b"]
  let x = xs[1]
  let n = count(xs)
  let b: &mut Bag = &mut Bag{items: ["c {2}"]}
  let y = b.items[0]
  io::print("{x} {n} {y} {b.first()}")
}
`,
			stdout: "b 2 c 2 c 2\n",
		},
	}
	runSoundCases(t, cases)
	runRefusedCases(t, []refusedCase{
		{
			name: "an element that owns storage, changed through the pointer",
			program: `fn main() {
  let xs: &mut [[Int]] = &mut [[1], [2, 3]]
  let x = xs[1]
  xs[1] = [7]
  io::print("{x.size()} {x.at(1).or(-1)}")
}
`,
			line:    4,
			message: "`xs` is changed while `x` still borrows it",
			stdout:  "2 3\n",
		},
		{
			name: "an element that owns storage, changed through a parameter",
			program: `fn grow(xs: &mut [[Int]]) {
  let x = xs[1]
  xs.push([4])
  io::print("{x.size()}")
}

fn main() {
  let xs: &mut [[Int]] = &mut [[1], [2, 3]]
  grow(xs)
}
`,
			line:    3,
			message: "what `xs` points at is changed while `x` still borrows it",
			stdout:  "2\n",
		},
	})
}

// A name for a part of what a pointer reaches that owns storage keeps
// compiling when the pointer is only read through while the name is in
// use.
func TestNamesReadThroughPointersOnlyRead(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "a read-only call",
			program: `fn total(xs: &[[Int]]) Int {
  mut n = 0
  for x in xs {
    n =+ x.size()
  }
  n
}

fn main() {
  let xs: &mut [[Int]] = &mut [[1], [2, 3]]
  let x = xs[1]
  let n = total(xs)
  io::print("{x.size()} {n}")
}
`,
			stdout: "2 3\n",
		},
	})
}

// A copy of a pointer, and a closure that captured one, reach what the
// pointer does. A change through the copy, or a call of the closure,
// changes what the names read through the pointer read, wherever the copy
// or the closure was made.
func TestChangesThroughCopiesOfPointers(t *testing.T) {
	const decl = `fn each(f: fn()) {
  f()
}

`
	runSoundCases(t, []soundCase{
		{
			name: "a copy made before the name",
			program: decl + `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b"]
  let ys = xs
  let x = xs[0]
  ys[0] = "z {2}"
  io::print(x)
}
`,
			stdout: "a 1\n",
		},
		{
			name: "a closure made before the name",
			program: decl + `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b"]
  let f = fn() { xs[0] = "z {2}" }
  let x = xs[0]
  f()
  io::print(x)
}
`,
			stdout: "a 1\n",
		},
		{
			name: "a closure given to a call",
			program: decl + `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b"]
  let f = fn() { xs[0] = "z {2}" }
  let x = xs[0]
  each(f)
  io::print(x)
}
`,
			stdout: "a 1\n",
		},
		{
			name: "two copies, each changed",
			program: decl + `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b"]
  let ys = xs
  let zs = ys
  zs.push("c")
  ys.push("d")
  io::print("{xs.size()}")
}
`,
			stdout: "4\n",
		},
	})
	runRefusedCases(t, []refusedCase{
		{
			name: "a loop over the pointer while a copy changes it",
			program: `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b"]
  let ys = xs
  for s in xs {
    ys.push("q")
    io::print(s)
  }
}
`,
			line:    5,
			message: "`xs` is changed while the loop or match that is reading it still borrows it",
			stdout:  "a 1\nb\n",
		},
		{
			name: "a borrow of an element while a copy changes it",
			program: `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b"]
  let ys = xs
  let r = &xs[0]
  ys[0] = "z {2}"
  io::print(r.*)
}
`,
			line:    5,
			message: "`xs` is changed while `r` still borrows it",
			stdout:  "z 2\n",
		},
	})
}

// A name for an element of a value nothing keeps, such as the list a call
// returns, cannot read it in place: the list is freed when the statement
// is done. An element that copies implicitly is copied; one that owns
// storage cannot be taken out of the list, as from any collection.
func TestNamesForElementsOfTemporaries(t *testing.T) {
	const decl = `struct Bag {
  toks: [Tok],
}

fn names() [Str] {
  ["n {1}", "m {2}"]
}

fn toks() [Tok] {
  [make(1), make(2)]
}

fn found() [Tok]!Str {
  Result::ok([make(3), make(4)])
}

fn missing() [Tok]? {
  Maybe::new()
}

fn bagcall() Bag!Str {
  Result::ok(Bag{toks: [make(5)]})
}

fn lists() [[Int]] {
  [[1], [2, 3]]
}

`
	runSoundCases(t, []soundCase{
		{
			name: "an element of a call's list",
			program: decl + `fn main() {
  let x = names()[1]
  io::print(x)
}
`,
			stdout: "m 2\n",
		},
		{
			name: "elements of unwrapped new values",
			program: decl + `fn main() {
  let a = found().expect("no")[1]
  let b = missing().or([make(6)])[0]
  let c = bagcall().expect("no").toks[0]
  let d = toks()[0]
  io::print("{a.text} {b.text} {c.text} {d.text}")
}
`,
			stdout: "t4 t6 t5 t1\n",
		},
		{
			name: "assigned",
			program: decl + `fn main() {
  mut x = names()[0]
  io::print(x)
  x = names()[1]
  io::print(x)
}
`,
			stdout: "n 1\nm 2\n",
		},
		{
			name: "still read in place",
			program: decl + `fn main() {
  match bagcall().expect("no").toks.at(0) {
    t => {
      let p = &t
      io::print(p.text)
    },
    _ => (),
  }
  io::print(lists()[1].copy().size().to_str())
  match lists().at(1) {
    l => io::print("{l.size()}"),
    _ => (),
  }
  for x in names() {
    io::print(x)
  }
}
`,
			stdout: "t5\n2\n2\nn 1\nm 2\n",
		},
	})
	runRefusedCases(t, []refusedCase{
		{
			name: "an element that owns storage",
			program: decl + `fn main() {
  let x = lists()[1]
  io::print("{x.size()}")
}
`,
			line:    30,
			message: "an element cannot be moved out of the collection it is read from",
			stdout:  "2\n",
		},
	})
}

// An argument read in place is lent to the call while it runs. When
// another argument of the same call lends what it is read from for
// writing, the call can change it under the first: an argument that copies
// implicitly is copied for the call, and one that owns storage is refused.
func TestArgumentsReadFromWhatTheCallChanges(t *testing.T) {
	const decl = `struct Box {
  items: [Str],
}

impl Box {
  fn mut swap_first(s: Str) {
    self.items[0] = "z {3}"
    io::print(s)
  }
}

fn f(s: Str, xs: &mut [Str]) {
  xs[0] = "z {2}"
  xs.push("q")
  io::print(s)
}

fn g(t: Tok, ts: &mut [Tok]) {
  ts[0] = make(9)
  io::print(t.text)
}

fn h(own s: Str, xs: &mut [Str]) {
  xs[0] = "z {2}"
  io::print(s)
}

`
	runSoundCases(t, []soundCase{
		{
			name: "an element and the list",
			program: decl + `fn main() {
  mut xs = ["a {1}", "b"]
  f(xs[0], &mut xs)
  io::print(xs[0])
}
`,
			stdout:         "a 1\nz 2\n",
			changesInPlace: true,
		},
		{
			name: "through a pointer",
			program: decl + `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b"]
  f(xs[0], xs)
  let ts: &mut [Tok] = &mut [make(1)]
  g(ts[0], ts)
}
`,
			stdout: "a 1\nt1\n",
		},
		{
			name: "a field of the receiver",
			program: decl + `fn main() {
  let b: &mut Box = &mut Box{items: ["a {1}"]}
  b.swap_first(b.items[0])
  io::print(b.items[0])
}
`,
			stdout: "a 1\nz 3\n",
		},
		{
			name: "an own parameter",
			program: decl + `fn main() {
  let xs: &mut [Str] = &mut ["a {1}", "b"]
  h(xs[0], xs)
}
`,
			stdout: "a 1\n",
		},
		{
			name: "pushed onto its own list",
			program: decl + `fn main() {
  let xs: &mut [Str] = &mut ["a {1}"]
  xs.push(xs[0])
  io::print("{xs[0]} {xs[1]}")
}
`,
			stdout: "a 1 a 1\n",
		},
	})
	runRefusedCases(t, []refusedCase{
		{
			name: "an element that owns storage",
			program: `fn n(s: [Int], xs: &mut [[Int]]) {
  xs[0] = [9]
  io::print("{s.size()}")
}

fn main() {
  let xs: &mut [[Int]] = &mut [[1, 2], [3]]
  n(xs[0], xs)
}
`,
			line:    8,
			message: "`xs` is lent for writing while another argument of the call still borrows it",
			stdout:  "2\n",
		},
	})
}

// A borrow returned through an `or`'s default, out of a binding that holds
// one, or as one result of a match, is a borrow the function returns.
func TestBorrowsOfParametersReturnedThroughOtherValues(t *testing.T) {
	runRefusedCases(t, []refusedCase{
		{
			name: "an or's default",
			program: `fn text_of(t: Tok, m: (&Str)?) &Str {
  m.or(&t.text)
}

fn main() {
  let t = make(1)
  io::print(text_of(t, Maybe::new()).*)
}
`,
			line:    2,
			message: "the function returns a borrow of its parameter `t`, which does not outlive it",
			stdout:  "t1\n",
		},
		{
			name: "a binding that holds a borrow",
			program: `fn text_of(t: Tok) &Str {
  let p: (&Str)? = Maybe::new(&t.text)
  p.expect("there")
}

fn main() {
  let t = make(1)
  io::print(text_of(t).*)
}
`,
			line:    3,
			message: "the function returns a borrow of its parameter `t`, which does not outlive it",
			stdout:  "t1\n",
		},
		{
			name: "one result of a match",
			program: `fn text_of(t: Tok, d: &Str) &Str {
  match t.n > 0 {
    true => &t.text,
    false => d,
  }
}

fn main() {
  let t = make(1)
  let d = "d"
  io::print(text_of(t, &d).*)
}
`,
			line:    2,
			message: "the function returns a borrow of its parameter `t`, which does not outlive it",
			stdout:  "t1\n",
		},
	})
}

// A loop that changes what it walks and leaves at once reads nothing of it
// after the change, so the change is not refused.
func TestLoopsThatLeaveAfterAChange(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "a fixed array",
			program: `fn main() {
  mut xs: [Str; 2] = ["a {1}", "b {1}"]
  for x in xs {
    if x == "a 1" {
      xs = ["c {2}", "d"]
      break
    }
  }
  io::print(xs[0])
}
`,
			stdout: "c 2\n",
		},
		{
			name: "a list",
			program: `fn main() {
  mut xs = ["a {1}", "b {1}"]
  for x in xs {
    if x == "b 1" {
      xs = ["c {2}"]
      break
    }
    io::print(x)
  }
  io::print(xs[0])
}
`,
			stdout: "a 1\nc 2\n",
		},
	})
	runRefusedCases(t, []refusedCase{
		{
			name: "a change on a path that goes on",
			program: `fn main() {
  mut xs: [Str; 2] = ["a {1}", "b {1}"]
  for x in xs {
    if x == "a 1" {
      xs = ["c {2}", "d"]
    } else {
      break
    }
  }
  io::print(xs[0])
}
`,
			line:    5,
			message: "`xs` is assigned while the loop or match that is reading it still borrows it",
			stdout:  "c 2\n",
		},
	})
}

// A closure that outlives the call that made it owns copies of what it
// captured, and a borrow it returns may be of one of them: the borrow is
// tied to the closure value as one returned from a `&` parameter is tied to
// the argument.
func TestBorrowsReturnedByClosures(t *testing.T) {
	const decl = `struct Keeper {
  f: fn() &Str,
}

fn mk(n: Int) fn() &Str {
  let s = "cap {n}"
  fn() &Str { &s }
}

fn call_it(f: fn() &Str) &Str {
  f()
}

`
	runSoundCases(t, []soundCase{
		{
			name: "read while the closure is kept",
			program: decl + `fn main() {
  let f = mk(1)
  let r = f()
  io::print(r.*)
  let k = Keeper{f: mk(2)}
  io::print(k.f().*)
  let fs = [mk(3)]
  io::print(fs[0]().*)
}
`,
			stdout: "cap 1\ncap 2\ncap 3\n",
		},
		{
			name: "passed on by a function given the closure",
			program: decl + `fn main() {
  let f = mk(4)
  io::print(call_it(f).*)
}
`,
			stdout: "cap 4\n",
		},
	})
	runRefusedCases(t, []refusedCase{
		{
			name: "the closure replaced",
			program: decl + `fn main() {
  mut f = mk(1)
  let r = f()
  f = mk(3)
  io::print(r.*)
}
`,
			line:    17,
			message: "`f` is assigned while `r` still borrows it",
			stdout:  "cap 1\n",
		},
		{
			name: "the closure a temporary",
			program: decl + `fn main() {
  let r2 = mk(2)()
  io::print(r2.*)
}
`,
			line:    15,
			message: "the call returns a borrow, and the function value it calls is gone after this statement",
			stdout:  "cap 2\n",
		},
		{
			name: "what a closure that stays in the call reads, replaced",
			program: decl + `fn main() {
  mut s = "a {1}"
  let f = fn() &Str { &s }
  let r = f()
  s = "b {2}"
  io::print(r.*)
}
`,
			line:    18,
			message: "`s` is assigned while `r` still borrows it for writing",
			stdout:  "b 2\n",
		},
		{
			name: "the list that keeps the closure replaced",
			program: decl + `fn main() {
  mut fs = [mk(3)]
  let r = fs[0]()
  fs = [mk(4)]
  io::print(r.*)
}
`,
			line:    17,
			message: "`fs` is assigned while `r` still borrows it",
			stdout:  "cap 3\n",
		},
		{
			name: "a closure given to keep",
			program: decl + `fn take(own f: fn() &Str) &Str {
  f()
}

fn main() {
  let f = mk(1)
  let r = take(move f)
  io::print(r.*)
}
`,
			line:    15,
			message: "the function returns a borrow of its parameter `f`, which does not outlive it",
			stdout:  "cap 1\n",
		},
		{
			name: "a closure that calls one it captured, which is assigned",
			program: decl + `fn main() {
  mut f = mk(1)
  let g = fn() &Str {
    f()
  }
  let r = g()
  f = mk(2)
  io::print(r.*)
}
`,
			line:    20,
			message: "`f` is assigned while `r` still borrows it",
			stdout:  "cap 1\n",
		},
		{
			name: "a closure that calls one it copied, which is assigned",
			program: decl + `fn main() {
  mut f = mk(1)
  let g = fn() &Str {
    f()
  }
  io::print(g().*)
  f = mk(2)
  io::print(g().*)
}
`,
			line:    20,
			message: "`f` is assigned while `g` still borrows it",
			stdout:  "cap 1\ncap 1\n",
		},
		{
			name: "a closure that assigns the one it calls, which is assigned again",
			program: decl + `fn main() {
  mut f = mk(1)
  let g = fn() &Str {
    f = mk(3)
    f()
  }
  let r = g()
  f = mk(2)
  io::print(r.*)
}
`,
			line:    21,
			message: "`f` is assigned while `r` still borrows it",
			stdout:  "cap 3\n",
		},
	})
	runSoundCases(t, []soundCase{
		{
			name: "a closure that calls one it captured",
			program: decl + `fn main() {
  let f = mk(1)
  let g = fn() &Str {
    f()
  }
  let r = g()
  io::print(r.*)
  io::print(g().*)
}
`,
			stdout: "cap 1\ncap 1\n",
		},
		{
			name: "a closure that assigns the one it calls",
			program: decl + `fn main() {
  mut f = mk(1)
  let g = fn() &Str {
    f = mk(3)
    f()
  }
  io::print(g().*)
  f = mk(2)
  io::print(f().*)
  io::print(g().*)
}
`,
			stdout: "cap 3\ncap 2\ncap 3\n",
		},
	})
}

// A `mut` module binding owns what it holds: assigning it frees the value
// it replaces. A name that reads part of one in place, a loop over one, or
// a borrow of one, is then tied to it, and a call that may assign it,
// directly or through what it calls, is a change to it.
func TestModuleBindingsThatAreAssigned(t *testing.T) {
	const decl = `mut G: [Str] = ["g {1}", "h"]
mut T: [Tok] = [Tok{text: "t {1}", n: 1}]
mut N: [[Int]] = [[1, 2], [3]]

fn reset() {
  G = ["r {2}"]
  T = [make(2)]
  N = [[9]]
}

fn later() {
  reset()
}

fn show(s: Str) {
  later()
  io::print(s)
}

`
	cases := []soundCase{
		{
			name: "names read in place, across a call that assigns",
			program: decl + `fn main() {
  let x = G[0]
  let t = T[0]
  later()
  io::print(x)
  io::print(t.text)
  match G.at(0) {
    s => {
      reset()
      io::print(s)
    },
    _ => (),
  }
}
`,
			stdout: "g 1\nt 1\nr 2\n",
		},
		{
			name: "an argument read in place",
			program: decl + `fn main() {
  show(G[0])
  io::print(G[0])
}
`,
			stdout: "g 1\nr 2\n",
		},
		{
			name: "a loop over it that only reads",
			program: decl + `fn main() {
  for s in G {
    io::print(s)
  }
  reset()
}
`,
			stdout: "g 1\nh\n",
		},
	}
	// What the module bindings hold at the end is all that is left, and
	// every program calls reset: G's list and its string, T's list and
	// its Tok's string, N's list and the list in it.
	runModuleCases(t, cases, 6)
	t.Run("assigned again and again", func(t *testing.T) {
		count := func(resets int) int {
			_, live := runFreeing(t, soundnessPrelude+decl+"fn main() {\n"+strings.Repeat("  reset()\n", resets)+"  io::print(G[0])\n}\n", true)
			return live
		}
		if once, thrice := count(1), count(3); once != thrice {
			t.Errorf("%d objects live after one assignment and %d after three: the values replaced are not freed", once, thrice)
		}
	})
	runRefusedCases(t, []refusedCase{
		{
			name: "a loop over it across a call that assigns",
			program: decl + `fn main() {
  for s in G {
    later()
    io::print(s)
  }
}
`,
			line:    22,
			message: "`G` is changed by the call while the loop or match that is reading it still borrows it",
			stdout:  "g 1\nh\n",
		},
		{
			name: "an element that owns storage",
			program: decl + `fn main() {
  let n = N[0]
  reset()
  io::print("{n.size()}")
}
`,
			line:    22,
			message: "`N` is changed by the call while `n` still borrows it",
			stdout:  "2\n",
		},
		{
			name: "a borrow of an element",
			program: decl + `fn main() {
  let p = &N[0]
  later()
  io::print("{p.size()}")
}
`,
			line:    22,
			message: "`N` is changed by the call while `p` still borrows it",
			stdout:  "2\n",
		},
	})
}

// runModuleCases is runSoundCases for programs with `mut` module bindings,
// whose values are not freed at exit: exactly live objects are left, which
// is what the bindings hold. An initializer's temporaries are freed as a
// function's are; at f530ad7b they were not, and were counted as the
// bindings' own.
func runModuleCases(t *testing.T, cases []soundCase, live int) {
	t.Helper()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	for _, tt := range cases {
		source := soundnessPrelude + tt.program
		for _, debug := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/debug=%v", tt.name, debug), func(t *testing.T) {
				t.Parallel()
				stdout, left := runFreeing(t, source, debug)
				if stdout != tt.stdout {
					t.Fatalf("stdout = %q, want %q", stdout, tt.stdout)
				}
				if left != live {
					t.Errorf("%d objects live at exit, want the %d the module bindings hold", left, live)
				}
			})
		}
		t.Run(tt.name+"/collector", func(t *testing.T) {
			t.Parallel()
			out, err := exec.Command(buildForTest(t, source)).Output()
			if err != nil || string(out) != tt.stdout {
				t.Fatalf("stdout = %q (%v), want %q", out, err, tt.stdout)
			}
		})
	}
}

// A `mut` module binding is lent, pointed into and read in place by the
// same rules as a binding of the function, and a borrow of one is not
// handed to a call that may assign it.
func TestModuleBindingsLentLikeBindings(t *testing.T) {
	const decl = `mut G: [Str] = ["g {1}", "h"]

fn reset() {
  G = ["r {2}"]
}

fn put(xs: &mut [Str], s: Str) {
  xs.push(s)
  io::print(s)
}

`
	// As many as a program that only calls `reset` leaves.
	runModuleCases(t, []soundCase{
		{
			name: "a name read in place before a borrow for writing",
			program: decl + `fn main() {
  let x = G[0]
  let p = &mut G
  p.* = ["w {3}"]
  io::print(x)
  io::print(G[0])
  reset()
}
`,
			stdout: "g 1\nw 3\n",
		},
		{
			name: "an element passed beside a borrow for writing",
			program: decl + `fn main() {
  put(&mut G, G[0])
  io::print("{G.size()}")
  reset()
}
`,
			stdout: "g 1\n3\n",
		},
		{
			name: "a borrow returned and used before any assignment",
			program: decl + `fn first() &Str {
  &G[0]
}

fn main() {
  let r = first()
  io::print(r.*)
  reset()
  io::print(first().*)
}
`,
			stdout: "g 1\nr 2\n",
		},
		{
			name: "a name read through a returned borrow, then assigned",
			program: decl + `fn gp() &mut [Str] {
  &mut G
}

fn main() {
  let p = gp()
  let x = p[0]
  G = ["r {2}"]
  io::print(x)
}
`,
			stdout: "g 1\n",
		},
		// G's list and the one string it holds that is not a constant:
		// "g 1", or "r 2" once it is assigned.
	}, 2)
	offset := strings.Count(decl, "\n")
	runRefusedCases(t, []refusedCase{
		{
			name: "read while borrowed for writing",
			program: decl + `fn main() {
  let p = &mut G
  let x = G[0]
  p.* = ["w {3}"]
  io::print(x)
}
`,
			line:    offset + 3,
			message: "`G` is read while `p` still borrows it for writing",
			stdout:  "g 1\n",
		},
		{
			name: "read while borrowed for writing, then changed in place",
			program: decl + `fn main() {
  let p = &mut G
  let x = G[0]
  p.push("v")
  p[0] = "w {3}"
  io::print(x)
}
`,
			line:    offset + 3,
			message: "`G` is read while `p` still borrows it for writing",
			stdout:  "g 1\n",
		},
		{
			name: "lent to a function that assigns it",
			program: decl + `fn first(xs: &[Str]) {
  let x = xs[0]
  reset()
  io::print(x)
}

fn main() {
  first(&G)
}
`,
			line:    offset + 8,
			message: "`G` is lent to a call that may assign it",
			stdout:  "g 1\n",
		},
		{
			name: "lent for writing to a function that assigns it",
			program: decl + `fn first(xs: &mut [Str]) {
  let x = xs[0]
  reset()
  io::print(x)
}

fn main() {
  let p = &mut G
  first(p)
}
`,
			line:    offset + 9,
			message: "`G` is lent to a call that may assign it",
			stdout:  "g 1\n",
		},
		{
			name: "captured through a pointer by a closure that assigns it",
			program: decl + `fn main() {
  let p = &G
  let f = fn() {
    let x = p[0]
    reset()
    io::print(x)
  }
  f()
}
`,
			line:    offset + 8,
			message: "`G` is lent to a call that may assign it",
			stdout:  "g 1\n",
		},
		{
			name: "lent to a function that assigns it two calls down",
			program: `mut G: [Str] = ["g {1}", "h"]

fn reset() {
  G = ["r {2}"]
}

fn log(xs: &[Str]) {
  let x = xs[0]
  reset()
  io::print(x)
  io::print(xs[0])
}

fn main() {
  log(&G)
}
`,
			line:    15,
			message: "`G` is lent to a call that may assign it",
			stdout:  "g 1\nr 2\n",
		},
		{
			name: "an element that owns storage passed to a function that assigns it",
			program: `mut N: [[Int]] = [[1, 2], [3]]

fn reset() {
  N = [[9]]
}

fn count(row: [Int]) {
  reset()
  io::print("{row.size()}")
}

fn main() {
  count(N[0])
}
`,
			line:    13,
			message: "`N` may be assigned by the call while an argument of it reads it in place",
			stdout:  "2\n",
		},
		{
			name: "a borrow returned, then assigned",
			program: decl + `fn first() &Str {
  &G[0]
}

fn main() {
  let r = first()
  reset()
  io::print(r.*)
}
`,
			line:    offset + 7,
			message: "`G` is changed by the call while `r` still borrows it",
			stdout:  "g 1\n",
		},
		{
			name: "a borrow returned two calls down, then assigned",
			program: decl + `fn first() &Str {
  &G[0]
}

fn again() &Str {
  first()
}

fn main() {
  let r = again()
  reset()
  io::print(r.*)
}
`,
			line:    offset + 11,
			message: "`G` is changed by the call while `r` still borrows it",
			stdout:  "g 1\n",
		},
		{
			name: "a Maybe of a borrow returned, then assigned",
			program: decl + `fn first() (&Str)? {
  Maybe::new(&G[0])
}

fn main() {
  let m = first()
  reset()
  match m {
    s => io::print(s.*),
    _ => (),
  }
}
`,
			line:    offset + 7,
			message: "`G` is changed by the call while `m` still borrows it",
			stdout:  "g 1\n",
		},
	})
}

// A binding a closure assigns owns what it holds, and the assignment
// through the closure frees the value it replaces.
func TestBindingsAssignedByClosures(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "a string",
			program: `fn main() {
  mut s = "a {1}"
  let f = fn() { s = "c {2}" }
  f()
  f()
  io::print(s)
}
`,
			stdout: "c 2\n",
		},
		{
			name: "a list",
			program: `fn main() {
  mut xs = ["a {1}"]
  let f = fn() { xs = ["c {2}", "d"] }
  f()
  io::print("{xs.size()}")
}
`,
			stdout: "2\n",
		},
		{
			name: "a name given an element",
			program: `fn main() {
  let ys = ["y {1}", "z"]
  mut s = ys[0]
  let f = fn() { s = "c {2}" }
  f()
  io::print(s)
  io::print(ys[0])
}
`,
			stdout: "c 2\ny 1\n",
		},
	})
}

// A binding that receives a pointer, or a value that holds one, holds what
// the pointer borrows however it receives it, and a write through it is a
// write through the pointer: a name for an element read through the
// pointer keeps the value it read. Each way of receiving is crossed with
// each wrapper the pointer can be in, a pointer that owns its cell and one
// that borrows a binding, and a change to an element and to the whole.
func TestPointersReceivedAnyWay(t *testing.T) {
	origins := []struct{ name, source string }{
		{"a pointer that owns its cell", "  let p: &mut [Str] = &mut [\"a {1}\", \"b\"]\n"},
		{"a pointer to a binding", "  mut xs = [\"a {1}\", \"b\"]\n  let p = &mut xs\n"},
	}
	writes := []struct{ name, source string }{
		{"an element", `q[0] = "z {2}"`},
		{"the whole", `q.* = ["w {4}"]`},
	}
	receives := []struct {
		name string
		// fn declares a function the program calls, and body is what main
		// does with p; both write through q with w.
		fn, body string
	}{
		{name: "a declaration", body: "  let q = p\n  w\n"},
		{name: "an assignment", body: "  let o: &mut [Str] = &mut [\"o\"]\n  mut q = o\n  q = p\n  w\n"},
		{name: "an assignment of an unwrapped Maybe", body: "  let o: &mut [Str] = &mut [\"o\"]\n  mut q = o\n  let mp: (&mut [Str])? = Maybe::new(p)\n  q = mp.expect(\"x\")\n  w\n"},
		{name: "a Maybe's expect", body: "  let mp: (&mut [Str])? = Maybe::new(p)\n  let q = mp.expect(\"there\")\n  w\n"},
		{name: "a Maybe's or", body: "  let o: &mut [Str] = &mut [\"o\"]\n  let mp: (&mut [Str])? = Maybe::new(p)\n  let q = mp.or(o)\n  w\n"},
		{name: "a Maybe's value unbound", body: "  let mp: (&mut [Str])? = Maybe::new(p)\n  W\n"},
		{name: "a block's value", body: "  let q = {\n    let mp: (&mut [Str])? = Maybe::new(p)\n    mp.expect(\"t\")\n  }\n  w\n"},
		{name: "a match on a Maybe", body: "  let mp: (&mut [Str])? = Maybe::new(p)\n  match mp {\n    q => {\n      w\n    },\n    _ => (),\n  }\n"},
		{name: "a match on a new Maybe", body: "  match Maybe::new(p) {\n    q => {\n      w\n    },\n    _ => (),\n  }\n"},
		{name: "a match on a Result's ok", body: "  let r: (&mut [Str])!Str = Result::ok(p)\n  match r {\n    ok(q) => {\n      w\n    },\n    err(e) => io::print(e),\n  }\n"},
		{name: "a match on a Result's err", body: "  let r: Int!(&mut [Str]) = Result::err(p)\n  match r {\n    ok(n) => io::print(\"{n}\"),\n    err(q) => {\n      w\n    },\n  }\n"},
		{
			name: "a parameter matched",
			fn:   "fn wm(m: (&mut [Str])?) {\n  match m {\n    q => {\n      w\n    },\n    _ => (),\n  }\n}\n\n",
			body: "  let mp: (&mut [Str])? = Maybe::new(p)\n  wm(mp)\n",
		},
		{
			name: "a try's catch",
			fn:   "fn wr(r: Int!(&mut [Str])) Int {\n  let n = try r -> q {\n    w\n    0\n  }\n  n\n}\n\n",
			body: "  let r: Int!(&mut [Str]) = Result::err(p)\n  wr(r)\n",
		},
	}
	var cases []soundCase
	for _, origin := range origins {
		for _, write := range writes {
			for _, receive := range receives {
				fill := strings.NewReplacer("  w\n", "  "+write.source+"\n", "  W\n", "  "+strings.Replace(write.source, "q", `mp.expect("t")`, 1)+"\n")
				cases = append(cases, soundCase{
					name:    fmt.Sprintf("%s, %s, %s", origin.name, receive.name, write.name),
					program: fill.Replace(receive.fn) + "fn main() {\n" + origin.source + "  let x = p[0]\n" + fill.Replace(receive.body) + "  io::print(x)\n}\n",
					stdout:  "a 1\n",
				})
			}
		}
	}
	runSoundCases(t, cases)
}

// A named function given to a binding is a function value that keeps
// nothing, and a binding that held one and is given another frees
// nothing for it.
func TestNamedFunctionsInBindings(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "named, then a closure, then named again",
			program: `fn bump(i: Int) {
  io::print("bump {i}")
}

fn main() {
  for i in [0, 1] {
    let f = bump
    f(i)
  }
  mut g = bump
  g(5)
  g = fn(i: Int) {
    io::print("anon {i}")
  }
  g(6)
  let s = "kept {7}"
  mut h = fn(i: Int) {
    io::print("{s} {i}")
  }
  h(7)
  h = bump
  h(8)
}
`,
			stdout: "bump 0\nbump 1\nbump 5\nanon 6\nkept 7 7\nbump 8\n",
		},
	})
}

// A call that returns a value holding a borrow, as a Maybe of one, carries
// the loans a call that returns the borrow itself does.
func TestBorrowsReturnedInsideValues(t *testing.T) {
	runRefusedCases(t, []refusedCase{
		{
			name: "a Maybe of a borrow of an element of a parameter",
			program: `fn pick(xs: &[Str]) (&Str)? {
  Maybe::new(&xs[0])
}

fn main() {
  mut xs = ["a {1}", "b"]
  let m = pick(&xs)
  xs = ["z"]
  match m {
    s => io::print(s.*),
    _ => (),
  }
}
`,
			line:    8,
			message: "`xs` is assigned while `m` still borrows it",
			stdout:  "a 1\n",
		},
		{
			name: "a Maybe of a borrow passed through",
			program: `fn pass(m: (&Str)?) (&Str)? {
  m
}

fn main() {
  mut s = "a {1}"
  let m = pass(Maybe::new(&s))
  s = "z"
  match m {
    t => io::print(t.*),
    _ => (),
  }
}
`,
			line:    8,
			message: "`s` is assigned while `m` still borrows it",
			stdout:  "z\n",
		},
	})
}

// A slice of a list is a view: it reads the list's storage and owns none,
// so it borrows the list for as long as it is in use, however it is
// received. A slice of text or of bytes made into text is a copy.
func TestSlicesAreViews(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "read before the list is assigned",
			program: `fn main() {
  mut xs = ["a {1}", "b {2}", "c"]
  let s = xs.slice(start: 0, end: 2).expect("bounds")
  io::print(s[1])
  xs = ["z"]
  io::print(xs[0])
}
`,
			stdout: "b 2\nz\n",
		},
		{
			name: "returned from a function given a borrow of the list",
			program: `fn firsts(xs: &[Str]) Slice<Str> {
  xs.slice(start: 0, end: 1).expect("b")
}

fn main() {
  mut xs = ["a {1}", "b"]
  let s = firsts(&xs)
  io::print(s[0])
  xs = ["z"]
  io::print(xs[0])
}
`,
			stdout: "a 1\nz\n",
		},
		{
			name: "of a value nothing keeps, used in its statement",
			program: `fn mk() [Str] {
  ["m {1}", "n {2}"]
}

fn main() {
  io::print("{mk().slice(start: 1).expect("b").size()}")
}
`,
			stdout: "1\n",
		},
		{
			name: "of text, and of bytes made into text",
			program: `fn main() {
  mut line = "name = {1}"
  let key = line.slice(0, 4).or("")
  line = "other"
  io::print(key)
  let bytes = "hello world {2}".bytes()
  let w = Str::from(bytes.slice(start: 6, end: 11).expect("bounds"))
  io::print(w)
}
`,
			stdout: "name\nworld\n",
		},
		{
			name: "returned from a function given the list by value",
			program: `fn whole(data: [Str]) Slice<Str> {
  data.slice().expect("the whole list")
}

fn main() {
  mut xs = ["a {1}", "b"]
  let s = whole(xs)
  io::print(s[0])
  xs = ["z"]
  io::print(xs[0])
}
`,
			stdout: "a 1\nz\n",
		},
		{
			name: "written through a borrow of the slice, of a list behind a pointer",
			program: `fn main() {
  let values = &mut [10, 20, 30, 40]
  mut view = values.slice(start: 1, end: 3).expect("bounds")
  let writable = &mut view
  writable.set(0, 99)
  writable.swap(0, 1)
  io::print("{values.at(1).or(0)} {values.at(2).or(0)} {view.size()}")
}
`,
			stdout: "30 99 2\n",
		},
		{
			name: "written through a borrow of the slice, of a list a binding owns",
			program: `fn main() {
  mut xs = ["a {1}", "b {2}", "c"]
  mut view = xs.slice(start: 0, end: 2).expect("bounds")
  let w = &mut view
  w.set(1, "d {3}")
  io::print(view[1])
  io::print(xs[1])
}
`,
			stdout: "d 3\nd 3\n",
		},
		{
			name: "written through the slice while a name reads an element of the list",
			program: `fn main() {
  mut xs = ["a {1}", "b {2}", "c"]
  mut view = xs.slice(start: 0, end: 2).expect("bounds")
  let e = xs[1]
  let w = &mut view
  w.set(1, "d {3}")
  io::print(e)
}
`,
			stdout: "b 2\n",
		},
		{
			name: "written through a borrow of a slice nothing names, another view read after",
			program: `fn main() {
  mut xs = ["a {1}", "b {2}", "c"]
  let r = xs.slice(start: 0, end: 2).expect("bounds")
  let w = &mut xs.slice(start: 0, end: 2).expect("bounds")
  w.set(0, "z {9}")
  io::print(r[0])
}
`,
			stdout: "z 9\n",
		},
		{
			name: "written through a slice while a pattern names an element of the list",
			program: `fn main() {
  mut xs = ["a {1}", "b {2}", "c"]
  let w = &mut xs.slice(start: 0, end: 2).expect("bounds")
  match xs.at(0) {
    x => {
      w.set(0, "z {9}")
      io::print(x)
    },
    _ => io::print("none"),
  }
}
`,
			stdout: "a 1\n",
		},
	})
	runRefusedCases(t, []refusedCase{
		{
			name: "returned from a function given the list by value, the list assigned",
			program: `fn whole(data: [Str]) Slice<Str> {
  data.slice().expect("the whole list")
}

fn main() {
  mut xs = ["a {1}", "b"]
  let s = whole(xs)
  xs = ["z"]
  io::print(s[0])
}
`,
			line:    8,
			message: "`xs` is assigned while `s` still borrows it",
			stdout:  "a 1\n",
		},
		{
			name: "returned from a function given a value nothing keeps",
			program: `fn whole(data: [Str]) Slice<Str> {
  data.slice().expect("the whole list")
}

fn mk() [Str] {
  ["m {1}", "n {2}"]
}

fn main() {
  let s = whole(mk())
  io::print(s[0])
}
`,
			line:    10,
			message: "the call returns a borrow, and one of its arguments is a value that is gone after this statement",
			stdout:  "m 1\n",
		},
		{
			name: "returned from a function given the list to keep",
			program: `fn whole(own data: [Str]) Slice<Str> {
  data.slice().expect("the whole list")
}

fn main() {
  let s = whole(["a {1}"])
  io::print(s[0])
}
`,
			line:    2,
			message: "the function returns a borrow of its parameter `data`, which does not outlive it",
			stdout:  "a 1\n",
		},
		{
			name: "the list assigned while the slice is in use",
			program: `fn main() {
  mut xs = ["a {1}", "b {2}", "c"]
  let s = xs.slice(start: 0, end: 2).expect("bounds")
  xs = ["z"]
  io::print("{s.size()}")
  for e in s {
    io::print(e)
  }
}
`,
			line:    4,
			message: "`xs` is assigned while `s` still borrows it",
			stdout:  "2\na 1\nb 2\n",
		},
		{
			name: "a pattern over a slice, the list assigned",
			program: `fn main() {
  mut xs = ["a {1}", "b {2}", "c"]
  match xs.slice(start: 1) {
    s => {
      xs = ["z"]
      io::print(s.at(0).or("none"))
    },
    _ => (),
  }
}
`,
			line:    5,
			message: "`xs` is assigned while `s` still borrows it",
			stdout:  "b 2\n",
		},
		{
			name: "a slice of a slice, the list assigned",
			program: `fn main() {
  mut xs = ["a {1}", "b {2}", "c"]
  let s = xs.slice(start: 0, end: 2).expect("bounds")
  let t = s.slice(start: 1).expect("inner")
  xs = ["z"]
  io::print(t[0])
}
`,
			line:    5,
			message: "`xs` is assigned while `t` still borrows it",
			stdout:  "b 2\n",
		},
		{
			name: "of a value nothing keeps",
			program: `fn mk() [Str] {
  ["m {1}", "n {2}"]
}

fn main() {
  let s = mk().slice(start: 0).expect("bounds")
  io::print(s[0])
}
`,
			line:    6,
			message: "`s` is a slice of a value that is freed when the statement that makes it is done",
			stdout:  "m 1\n",
		},
		{
			name: "a loop over a slice of a value nothing keeps",
			program: `fn mk() [Str] {
  ["m {1}", "n {2}"]
}

fn main() {
  for e in mk().slice(start: 0).expect("bounds") {
    io::print(e)
  }
}
`,
			line:    6,
			message: "the loop walks a slice of a value that is freed when the statement that makes it is done",
			stdout:  "m 1\nn 2\n",
		},
		{
			name: "of a module binding a call assigns",
			program: `mut G: [Str] = ["g {1}", "h"]

fn reset() {
  G = ["r {2}"]
}

fn main() {
  let s = G.slice(start: 0).expect("bounds")
  reset()
  io::print(s[0])
}
`,
			line:    9,
			message: "`G` is changed by the call while `s` still borrows it",
			stdout:  "g 1\n",
		},
		{
			name: "returned from a function given the list by a borrow, the list assigned",
			program: `fn firsts(xs: &[Str]) Slice<Str> {
  xs.slice(start: 0, end: 1).expect("b")
}

fn main() {
  mut xs = ["a {1}", "b"]
  let s = firsts(&xs)
  xs = ["z"]
  io::print(s[0])
}
`,
			line:    8,
			message: "`xs` is assigned while `s` still borrows it",
			stdout:  "a 1\n",
		},
		{
			name: "written through a slice while a loop walks the list",
			program: `fn main() {
  mut xs = ["a {1}", "b {2}", "c"]
  let w = &mut xs.slice(start: 0, end: 2).expect("bounds")
  for x in xs {
    w.set(0, "z {9}")
    io::print(x)
  }
}
`,
			line:    5,
			message: "`xs` is changed while the loop or match that is reading it still borrows it",
			stdout:  "a 1\nb 2\nc\n",
		},
		{
			name: "written through a slice while a slice of an element is in use",
			program: `fn main() {
  mut xs = [["a {1}"], ["b {2}"]]
  let inner = xs[0].slice(start: 0).expect("b")
  let w = &mut xs.slice(start: 0).expect("bounds")
  w.set(0, ["q {3}"])
  io::print(inner[0])
}
`,
			line:    5,
			message: "`xs` is changed while `inner` still borrows it",
			stdout:  "a 1\n",
		},
	})
}

// A call given a pointer changes only the fields the function may write
// through it, directly or through the functions it gives the pointer to.
// A name for a part of another field is neither copied nor refused; one
// for a part of a field the call may write is, as is one when the function
// may write anything: it writes the whole value, gives the pointer to a
// function value, or lets it escape.
func TestCallsChangeOnlyTheFieldsTheyWrite(t *testing.T) {
	const decl = `struct Store {
  items: [Str],
  rows: [[Int]],
  hits: Int,
}

fn keep(f: fn()) {
  f()
}

impl Store {
  fn mut bump() {
    self.hits =+ 1
  }

  fn mut grow() {
    self.rows = [[7]]
    self.items = ["new {9}"]
  }

  fn mut deep() {
    self.bump()
    self.grow()
  }

  fn mut whole() {
    self.* = Store{items: ["w {8}"], rows: [[8]], hits: 0}
  }

  fn mut handoff() {
    let me = self
    me.rows.push([5])
  }

  fn mut work() Int {
    let row = self.rows[0]
    self.bump()
    row.size()
  }
}

`
	runSoundCases(t, []soundCase{
		{
			name: "a method that counts, called on self",
			program: decl + `fn main() {
  let s = &mut Store{items: ["i {1}"], rows: [[1, 2]], hits: 0}
  let n = s.work()
  io::print("{n} {s.hits}")
}
`,
			stdout: "2 1\n",
		},
		{
			name: "a loop over a field, a method that counts",
			program: decl + `fn walk(s: &mut Store) {
  for r in s.rows {
    s.bump()
    io::print("{r.size()}")
  }
}

fn main() {
  let s = &mut Store{items: ["i {1}"], rows: [[1, 2], [3]], hits: 0}
  walk(s)
  io::print("{s.hits}")
}
`,
			stdout: "2\n1\n2\n",
		},
		{
			name: "a binding lent to a function that counts",
			program: decl + `fn bump2(s: &mut Store) {
  s.hits =+ 1
}

fn main() {
  mut st = Store{items: ["i {1}"], rows: [[1, 2]], hits: 0}
  let row = st.rows[0]
  let x = st.items[0]
  bump2(&mut st)
  io::print("{row.size()} {st.hits} {x}")
}
`,
			stdout: "2 1 i 1\n",
		},
		{
			name: "a name for an implicit copy of a field the call writes",
			program: decl + `fn work(s: &mut Store) {
  let x = s.items[0]
  s.grow()
  io::print(x)
}

fn main() {
  let s = &mut Store{items: ["i {1}"], rows: [[1, 2]], hits: 0}
  work(s)
  io::print(s.items[0])
}
`,
			stdout: "i 1\nnew 9\n",
		},
	})
	refused := func(name, call string) refusedCase {
		return refusedCase{
			name: name,
			program: decl + `fn work(s: &mut Store) {
  let row = s.rows[0]
  ` + call + `
  io::print("{row.size()}")
}

fn main() {
  let s = &mut Store{items: ["i {1}"], rows: [[1, 2]], hits: 0}
  work(s)
}
`,
			line:    44,
			message: "what `s` points at is used for writing while `row` still borrows it",
			stdout:  "2\n",
		}
	}
	runRefusedCases(t, []refusedCase{
		refused("a call that writes the field", "s.grow()"),
		refused("a call that writes the field two calls down", "s.deep()"),
		refused("a call that writes the whole value", "s.whole()"),
		refused("a call that lets the pointer escape", "s.handoff()"),
		{
			name: "a function value that writes the field",
			program: decl + `fn main() {
  let s = &mut Store{items: ["i {1}"], rows: [[1, 2]], hits: 0}
  let row = s.rows[0]
  keep(fn() {
    s.grow()
  })
  io::print("{row.size()}")
}
`,
			line:    45,
			message: "`s` is used for writing while `row` still borrows it",
			stdout:  "2\n",
		},
	})
}

// A loop over an `or` whose default is a binding's value walks a copy of
// that value, made only when the default is what is walked, and leaves
// the binding to be read afterwards. The new value an `or` unwraps is the
// loop's to free.
func TestLoopsOverAnOrWithABindingsDefault(t *testing.T) {
	const decl = `fn none() [Str]? {
  Maybe::new()
}

fn some() [Str]? {
  Maybe::new(["s {1}"])
}

struct Bag {
  items: [Str],
}

`
	runSoundCases(t, []soundCase{
		{
			name: "the default walked",
			program: decl + `fn main() {
  let d = ["d {1}", "e"]
  for x in none().or(d) {
    io::print(x)
  }
  io::print(d[0])
}
`,
			stdout: "d 1\ne\nd 1\n",
		},
		{
			name: "the new value walked",
			program: decl + `fn main() {
  let d = ["d {1}", "e"]
  for x in some().or(d) {
    io::print(x)
  }
  io::print(d[0])
}
`,
			stdout: "s 1\nd 1\n",
		},
		{
			name: "a field for the default",
			program: decl + `fn main() {
  let b = Bag{items: ["b {2}"]}
  for x in none().or(b.items) {
    io::print(x)
  }
  for x in some().or(b.items) {
    io::print(x)
  }
  io::print(b.items[0])
}
`,
			stdout: "b 2\ns 1\nb 2\n",
		},
	})
}

// Fibers run at once, so two that use a `mut` module binding race. A use
// of one in code a started fiber may run is warned about, and the program
// is still built: by the closure `async::start` is given and what it
// calls, by an export C may call from a thread of its own, and by a
// handler a library runs in a fiber of its own. A module binding that is
// not `mut` holding a `sync::Mutex` is the way to share a value.
func TestModuleBindingsFibersUse(t *testing.T) {
	const decl = `mut G: [Str] = ["g {1}", "h"]

fn reset() {
  G = ["r {2}"]
}

`
	warnings := func(t *testing.T, source string) []string {
		t.Helper()
		program, err := singleOwnerFrontendForTest("main.ard", source)
		if err != nil {
			t.Fatalf("frontend: %v", err)
		}
		offset := 0
		var got []string
		for _, d := range ownership.Check(program, ownership.Options{Include: FollowsOwnership}) {
			if !d.Warning {
				t.Fatalf("error: %s at line %d", d.Message, int(d.Pos.Line)-offset)
			}
			line := fmt.Sprintf("%d: %s", int(d.Pos.Line)-offset, d.Message)
			if d.Related.Line > 0 {
				line += fmt.Sprintf(" [%d: %s]", int(d.Related.Line)-offset, d.RelatedNote)
			}
			got = append(got, line)
		}
		return got
	}
	tests := []struct {
		name, program string
		want          []string
	}{
		{
			name: "assigned by the closure a fiber runs",
			program: `use ard/async
use ard/io

` + decl + `fn main() {
  let done = Chan::new<Bool>()
  let x = G[0]
  async::start(fn() {
    G = ["r {2}"]
    done.send(true)
  })
  done.recv()
  io::print(x)
}
`,
			want: []string{"14: `G` is a `mut` module binding, and code a fiber runs assigns it [13: a fiber that can reach this starts here]"},
		},
		{
			name: "assigned by a function the fiber calls, read by main",
			program: `use ard/async
use ard/io

` + decl + `fn main() {
  let done = Chan::new<Bool>()
  async::start(fn() {
    reset()
    done.send(true)
  })
  done.recv()
  io::print(G[0])
}
`,
			want: []string{"7: `G` is a `mut` module binding, and code a fiber runs assigns it [12: a fiber that can reach this starts here]"},
		},
		{
			name: "read by an export",
			program: decl + `#export
fn poke() {
  reset()
}

fn main() {
  reset()
}
`,
			want: []string{"4: `G` is a `mut` module binding, and code a fiber runs assigns it (C may call `poke`, which reaches it, from a thread of its own)"},
		},
		{
			name: "read by a handler a library runs in a fiber",
			program: `use ard/http

` + decl + `fn handle(req: http::Request, res: &mut http::Response) {
  res.body = G[0].bytes()
}

fn main() {
  let _ = http::serve("127.0.0.1:0", fn() fn(http::Request, &mut http::Response) {
    handle
  })
}
`,
			want: []string{"10: `G` is a `mut` module binding, and code a fiber runs reads it (a fiber started in `ard/http` reaches it)"},
		},
		{
			name: "used by main alone",
			program: `use ard/io

` + decl + `fn main() {
  let x = G[0]
  reset()
  io::print(x)
  io::print(G[0])
}
`,
		},
		{
			name: "read in the last expression of a function a fiber calls",
			program: `use ard/async
use ard/io

` + decl + `fn show() Str {
  "{G[0]}"
}

fn main() {
  let done = Chan::new<Bool>()
  async::start(fn() {
    io::print(show())
    done.send(true)
  })
  done.recv()
  reset()
}
`,
			want: []string{"11: `G` is a `mut` module binding, and code a fiber runs reads it [16: a fiber that can reach this starts here]"},
		},
		{
			name: "a closure given to a helper, while a spawn helper starts another",
			program: `use ard/async
use ard/io

` + decl + `fn spawn(own f: fn()) {
  async::start(f)
}

fn apply(f: fn()) {
  f()
}

fn main() {
  let done = Chan::new<Bool>()
  spawn(fn() {
    done.send(true)
  })
  done.recv()
  apply(fn() {
    io::print(G[0])
  })
  G = ["main {2}"]
}
`,
		},
		{
			name: "a closure a spawn helper starts, two helpers down",
			program: `use ard/async
use ard/io

` + decl + `fn spawn(own f: fn()) {
  async::start(f)
}

fn go(own f: fn()) {
  spawn(move f)
}

fn main() {
  let done = Chan::new<Bool>()
  go(fn() {
    io::print(G[0])
    done.send(true)
  })
  done.recv()
  G = ["main {2}"]
}
`,
			want: []string{"21: `G` is a `mut` module binding, and code a fiber runs reads it [11: a fiber that can reach this starts here]"},
		},
		{
			name: "a closure a fiber runs calls a function value it was given",
			program: `use ard/async
use ard/io

` + decl + `fn spawn(own f: fn()) {
  async::start(fn() {
    f()
  })
}

fn main() {
  let done = Chan::new<Bool>()
  let show = fn() {
    io::print(G[0])
    done.send(true)
  }
  spawn(move show)
  done.recv()
  G = ["main {2}"]
}
`,
			want: []string{"19: `G` is a `mut` module binding, and code a fiber runs reads it [11: a fiber that can reach this starts here]"},
		},
		{
			name: "a mutex held by a module binding that is not mut",
			program: `use ard/async
use ard/sync

let counter = sync::Mutex::new(0)

fn main() {
  let done = Chan::new<Bool>(4)
  for i in 0..3 {
    async::start(fn() {
      counter.use(fn(n: &mut Int) {
        n.* = n.* + 1
      })
      done.send(true)
    })
  }
}
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := warnings(t, tt.program)
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Fatalf("warnings:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(tt.want, "\n  "))
			}
		})
	}
	// Warned about, and built as before; and the mutex shared by fibers
	// on one thread and on four, with the collector and without it.
	mutex := `use ard/async
use ard/io
use ard/sync

let counter = sync::Mutex::new(0)
let names = sync::Mutex::new(["start"])

fn main() {
  let done = Chan::new<Bool>(8)
  for i in 0..7 {
    async::start(fn() {
      for k in 0..99 {
        counter.use(fn(n: &mut Int) {
          n.* = n.* + 1
        })
      }
      names.use(fn(xs: &mut [Str]) {
        xs.push("f {i}")
      })
      done.send(true)
    })
  }
  for i in 0..7 {
    done.recv()
  }
  io::print("{counter.get()}")
  io::print("{names.get().size()}")
}
`
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	for _, threads := range []string{"1", "4"} {
		for _, debug := range []bool{true, false} {
			t.Run(fmt.Sprintf("a mutex, %s threads, debug=%v", threads, debug), func(t *testing.T) {
				t.Parallel()
				binary := filepath.Join(t.TempDir(), "program")
				buildWithoutCollector(t, mutex, BuildOptions{Output: binary, Debug: debug})
				cmd := exec.Command(binary)
				cmd.Env = virtualTime("ARD_THREADS="+threads, "ARD_GC_TRACE=1")
				var stdout bytes.Buffer
				cmd.Stdout = &stdout
				if err := cmd.Run(); err != nil {
					t.Fatalf("run: %v", err)
				}
				if got, want := stdout.String(), "800\n9\n"; got != want {
					t.Fatalf("stdout = %q, want %q", got, want)
				}
			})
		}
		t.Run("a mutex, "+threads+" threads, collector", func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(buildForTest(t, mutex))
			cmd.Env = virtualTime("ARD_THREADS=" + threads)
			out, err := cmd.Output()
			if err != nil || string(out) != "800\n9\n" {
				t.Fatalf("stdout = %q (%v)", out, err)
			}
		})
	}
	for _, debug := range []bool{true, false} {
		t.Run(fmt.Sprintf("assigned by a fiber, built and run, debug=%v", debug), func(t *testing.T) {
			t.Parallel()
			stdout, _ := runFreeing(t, `use ard/async
use ard/io

`+decl+`fn main() {
  let done = Chan::new<Bool>()
  async::start(fn() {
    reset()
    done.send(true)
  })
  done.recv()
  io::print(G[0])
}
`, debug)
			if stdout != "r 2\n" {
				t.Fatalf("stdout = %q", stdout)
			}
		})
	}
}

// A local function that calls itself keeps the cell of its own binding in
// its environment, and the cell is freed with the frame of the function
// that declares it: it may be called there, passed to a call, and
// captured by a closure that stays there, and may not be moved out.
func TestLocalFunctionsThatCallThemselves(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "called where it is declared",
			program: `fn main() {
  let prefix = "n {1}"
  fn count(n: Int) Int {
    if n == 0 {
      0
    } else {
      1 + count(n - 1)
    }
  }
  io::print("{prefix} {count(3)}")
}
`,
			stdout: "n 1 3\n",
		},
		{
			name: "assigning a binding it captured",
			program: `fn main() {
  mut out = ""
  let label = "x {2}"
  fn walk(n: Int) {
    if n > 0 {
      out = out + label
      walk(n - 1)
    }
  }
  walk(2)
  io::print(out)
}
`,
			stdout: "x 2x 2\n",
		},
		{
			name: "passed to a call and captured by a closure that stays",
			program: `fn twice(f: fn(Int) Int) Int {
  f(1) + f(2)
}

fn main() {
  fn go(n: Int) Int {
    if n == 0 {
      0
    } else {
      go(n - 1) + 1
    }
  }
  io::print("{twice(go)}")
  let h = fn() Int {
    go(4)
  }
  io::print("{h()}")
}
`,
			stdout: "3\n4\n",
		},
	})
	runRefusedCases(t, []refusedCase{
		{
			name: "returned",
			program: `fn counter(tag: Str) fn(Int) Int {
  fn go(n: Int) Int {
    if n == 0 {
      0
    } else {
      go(n - 1) + 1
    }
  }
  go
}

fn main() {
  let f = counter("t")
  io::print("{f(2)}")
}
`,
			line:    9,
			message: "`go` calls itself, and cannot be moved out of the binding it is declared in",
			stdout:  "2\n",
		},
		{
			name: "captured by a closure that is returned",
			program: `fn counter() fn() Int {
  fn go(n: Int) Int {
    if n == 0 {
      0
    } else {
      go(n - 1) + 1
    }
  }
  fn() Int {
    go(3)
  }
}

fn main() {
  let f = counter()
  io::print("{f()}")
}
`,
			line:    9,
			message: "`go` calls itself, and cannot be moved out of the binding it is declared in",
			stdout:  "3\n",
		},
	})
}

// Deferred work that assigns a binding, run when a `try` leaves with
// values in flight, and a `select` that receives values that own storage
// into `mut` bindings, free each value once.
func TestDeferAndSelectWithValuesInFlight(t *testing.T) {
	runSoundCases(t, []soundCase{
		{
			name: "deferred work that assigns, a try leaving",
			program: `fn work(i: Int) Int!Str {
  mut s = "a {i}"
  defer {
    s = "d {i}"
    io::print(s)
  }
  let n = try fails(i)
  let xs = [s, "{n}", "z"]
  Result::ok(xs.size())
}

fn main() {
  io::print("{work(0).or(-1)}")
  io::print("{work(1).or(-1)}")
}
`,
			stdout: "d 0\n3\nd 1\n-1\n",
		},
		{
			name: "deferred work that assigns a list, a try leaving a tuple in flight",
			program: `fn work(i: Int) Int!Str {
  mut xs = ["a {i}"]
  defer {
    xs = ["d {i}"]
    io::print(xs[0])
  }
  let t = ("t {i}", try fails(i))
  let a, b = t
  io::print(a)
  Result::ok(b)
}

fn main() {
  io::print("{work(0).or(-1)}")
  io::print("{work(2).or(-1)}")
}
`,
			stdout: "t 0\nd 0\n0\nd 2\n-1\n",
		},
		{
			name: "a select receiving into mut bindings",
			program: `fn main() {
  let a = Chan::new<Str>(1)
  let b = Chan::new<[Str]>(1)
  a.send("a {1}")
  b.send(["b {2}", "c"])
  mut got = "none"
  mut seen: [Str] = []
  for i in 0..1 {
    select {
      let v = a.recv() => {
        got = v.or("closed")
      },
      let xs = b.recv() => {
        seen = xs.or([])
      },
    }
  }
  io::print(got)
  io::print("{seen.size()}")
}
`,
			stdout: "a 1\n2\n",
		},
		{
			name: "a select matching what it receives",
			program: `fn main() {
  let a = Chan::new<[Str]>(2)
  a.send(["x {1}"])
  mut keep: [Str] = ["k {2}"]
  let first = keep[0]
  select {
    let v = a.recv() => match v {
      xs => {
        keep = xs
      },
      _ => (),
    },
  }
  io::print(first)
  io::print(keep[0])
}
`,
			stdout: "k 2\nx 1\n",
		},
	})
}
