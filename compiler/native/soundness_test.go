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
		source := soundnessPrelude + tt.program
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
		t.Fatalf("stderr = %q: %v", errs.String(), err)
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
}

func runRefusedCases(t *testing.T, cases []refusedCase) {
	t.Helper()
	offset := strings.Count(soundnessPrelude, "\n")
	for _, tt := range cases {
		source := soundnessPrelude + tt.program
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
