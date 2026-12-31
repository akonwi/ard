package ownership

import (
	"strings"
	"testing"
)

// A binding moved, changed or lent for writing part way through a statement
// is in the way of a binding holding a loan of it used later in that
// statement. At 2f96ab4f a move or a change was judged against what is in
// use after the statement alone, and each hazard below was accepted: `r`
// read the list `s` after it was freed (`consume(move s) + total(r)`
// printed 2 without the collector and 5 with it), and `first` read an
// element after it was replaced. Each twin does the same in the other
// order, and is what the program means.
func TestAccessesWithinAStatement(t *testing.T) {
	const decl = `fn consume(own xs: [Int]) Int {
  xs.size()
}

fn total(xs: &[Int]) Int {
  xs.size()
}

fn both(own xs: [Int], v: Int) Int {
  xs.size() + v
}

fn both2(v: Int, own xs: [Int]) Int {
  xs.size() + v
}

fn pass(own m: [Int]?) [Int]? {
  m
}

fn totalm(m: &[Int]?) Int {
  match m.* {
    xs => xs.size(),
    _ => 0,
  }
}

fn set0(xs: &mut [[Int]]) Int {
  xs[0] = [9]
  1
}

fn set0b(xs: &mut [[Int]], v: Int) Int {
  xs[0] = [v]
  1
}

fn sets0(xs: &mut [Str]) Int {
  xs[0] = "z {9}"
  1
}

fn fails(c: Bool) Int!Str {
  match c {
    true => Result::err("no"),
    false => Result::ok(1),
  }
}
`
	offset := strings.Count(decl, "\n")
	tests := []struct {
		name   string
		hazard string
		want   string
		twin   string
	}{
		{
			name: "a move, then a use of a borrow of it",
			hazard: `fn main() {
  let s = [1, 2]
  let r = &s
  let n = consume(move s) + total(r)
}`,
			want: "4: `s` is moved while `r` still borrows it [3: borrowed here]",
			twin: `fn main() {
  let s = [1, 2]
  let r = &s
  let n = total(r) + consume(move s)
}`,
		},
		{
			name: "holes of an interpolation",
			hazard: `fn main() {
  let s = [1, 2]
  let r = &s
  let t = "{consume(move s)} {total(r)}"
}`,
			want: "4: `s` is moved while `r` still borrows it [3: borrowed here]",
			twin: `fn main() {
  let s = [1, 2]
  let r = &s
  let t = "{total(r)} {consume(move s)}"
}`,
		},
		{
			name: "arguments of a call",
			hazard: `fn main() {
  let s = [1, 2]
  let r = &s
  let n = both(move s, r.*[0])
}`,
			want: "4: `s` is moved while `r` still borrows it [3: borrowed here]",
			twin: `fn main() {
  let s = [1, 2]
  let r = &s
  let n = both2(r.*[0], move s)
}`,
		},
		{
			// Named arguments are evaluated in the order they are written,
			// not the order of the parameters.
			name: "named arguments of a call",
			hazard: `fn main() {
  let s = [1, 2]
  let r = &s
  let n = both2(xs: move s, v: r.*[0])
}`,
			want: "4: `s` is moved while `r` still borrows it [3: borrowed here]",
			twin: `fn main() {
  let s = [1, 2]
  let r = &s
  let n = both(v: r.*[0], xs: move s)
}`,
		},
		{
			name: "the default of an or, after what it unwraps is moved",
			hazard: `fn main() {
  let m: [Int]? = Maybe::new([1, 2])
  let r = &m
  let v = pass(move m).or([totalm(r)])
}`,
			want: "4: `m` is moved while `r` still borrows it [3: borrowed here]",
			twin: `fn main() {
  let m: [Int]? = Maybe::new([1, 2])
  let r = &m
  let n = totalm(r) + pass(move m).or([]).size()
}`,
		},
		{
			name: "a move in a match arm, then a use of a borrow of it",
			hazard: `fn main() {
  let s = [1, 2]
  let r = &s
  let c = s.size() > 1
  let n = consume(match c {
    true => s,
    false => [3],
  }) + total(r)
}`,
			want: "6: `s` is moved while `r` still borrows it [3: borrowed here]",
			twin: `fn main() {
  let s = [1, 2]
  let r = &s
  let c = s.size() > 1
  let n = total(r) + consume(match c {
    true => s,
    false => [3],
  })
}`,
		},
		{
			name: "a lend for writing, then a name for an element",
			hazard: `fn main() {
  mut xs = [[1, 2], [3]]
  let first = xs[0]
  let n = set0(&mut xs) + first[0]
}`,
			want: "4: `xs` is borrowed for writing while `first` still borrows it [3: borrowed here]",
			twin: `fn main() {
  mut xs = [[1, 2], [3]]
  let first = xs[0]
  let n = first[0] + set0(&mut xs)
}`,
		},
		{
			// The call changes the list when it runs, after its operands.
			name: "a lend for writing to a call, then its other operands",
			hazard: `fn main() {
  mut xs = [[1, 2], [3]]
  let r = &xs[0]
  let n = set0(&mut xs) + r.*[0]
}`,
			want: "4: `xs` is borrowed for writing while `r` still borrows it [3: borrowed here]",
			twin: `fn main() {
  mut xs = [[1, 2], [3]]
  let first = xs[0]
  let n = set0b(&mut xs, first[0])
}`,
		},
		{
			// A catch block's value is returned: what follows the try is
			// not run after it.
			name: "a move in a catch block",
			hazard: `fn f(c: Bool) Int {
  let s = [1, 2]
  let r = &s
  let n = try fails(c) -> _ {
    consume(move s) + total(r)
  }
  n
}`,
			want: "5: `s` is moved while `r` still borrows it [3: borrowed here]",
			twin: `fn f(c: Bool) Int {
  let s = [1, 2]
  let r = &s
  let n = try fails(c) -> _ {
    consume(move s)
  }
  n + total(r)
}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := moveLines(shiftLines(Check(lowerForTest(t, decl+tt.hazard), Options{}), offset))
			if len(got) == 0 || got[0] != tt.want {
				t.Fatalf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(got, "\n  "), tt.want)
			}
			if found := Check(lowerForTest(t, decl+tt.twin), Options{}); len(found) > 0 {
				t.Fatalf("twin: diagnostics:\n  %s", strings.Join(moveLines(shiftLines(found, offset)), "\n  "))
			}
			// The verifier finds the hazard on its own.
			skipWithinRule = true
			defer func() { skipWithinRule = false }()
			internal := false
			for _, d := range Check(lowerForTest(t, decl+tt.hazard), Options{}) {
				internal = internal || d.Internal && strings.Contains(d.Message, "earlier in the statement")
			}
			if !internal {
				t.Fatalf("with the rule off, want an internal error")
			}
		})
	}
}

// A name that copies implicitly and reads an element in place copies it
// where it is bound instead, when the element is replaced part way through
// a statement that reads the name afterwards. At 2f96ab4f it went on reading
// the element in place, and read the freed string.
func TestNamesCopyWhatIsChangedWithinTheirStatement(t *testing.T) {
	const src = `fn sets0(xs: &mut [Str]) Int {
  xs[0] = "z {9}"
  1
}

fn main() {
  mut xs = ["a {1}", "b {2}"]
  let first = xs[0]
  let n = sets0(&mut xs) + "{first}".size()
}`
	program := lowerForTest(t, src)
	found, plan := CheckWithPlan(program, Options{})
	if len(found) > 0 {
		t.Fatalf("diagnostics:\n  %s", strings.Join(moveLines(found), "\n  "))
	}
	copied := false
	for i := range program.Functions {
		fn := &program.Functions[i]
		for local := range plan.Functions[fn].Copied {
			copied = copied || fn.Name == "main" && fn.Locals[local].Name == "first"
		}
	}
	if !copied {
		t.Fatalf("`first` does not copy its value")
	}
	skipWithinRule = true
	defer func() { skipWithinRule = false }()
	internal := false
	for _, d := range Check(lowerForTest(t, src), Options{}) {
		internal = internal || d.Internal && strings.Contains(d.Message, "earlier in the statement")
	}
	if !internal {
		t.Fatalf("with the rule off, want an internal error")
	}
}
