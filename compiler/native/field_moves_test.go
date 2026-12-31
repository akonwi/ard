package native

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/akonwi/ard/compiler/ownership"
)

// fieldMovePrelude declares a struct with a field of each kind a part can
// be, the function that makes one, and a function that shows each kind.
// Every value the programs make holds storage of its own, so a part freed
// twice, or read after it was freed, shows up under the debug build,
// which writes over what it frees, and one never freed is live at exit.
const fieldMovePrelude = `use ard/io

struct Tok {
  text: Str,
  n: Int,
}

struct Inner {
  xs: [Int],
}

struct S {
  n: Int,
  s: Str,
  l: [Int],
  i: Inner,
  m: [Int]?,
  f: fn() Int,
  t: Tok,
  o: [Str],
}

fn mk(i: Int) S {
  let xs = [i, i + 1, i + 2]
  S{n: i, s: "s{i}", l: [i, 2 * i], i: Inner{xs: [i, i]}, m: Maybe::new([i, 7]), f: fn() Int { xs.size() + i }, t: Tok{text: "t{i}", n: i}, o: ["o{i}", "p{i}"]}
}

fn show_s(v: Str) Str {
  "s={v}"
}

fn show_l(v: [Int]) Str {
  "l={v.size()}:{v.at(0).or(-1)}"
}

fn show_i(v: Inner) Str {
  "i={v.xs.size()}:{v.xs.at(1).or(-1)}"
}

fn show_m(v: [Int]?) Str {
  match v {
    xs => "m={xs.size()}:{xs.at(1).or(-1)}",
    _ => "m=none",
  }
}

fn show_f(v: fn() Int) Str {
  "f={v()}"
}

fn show_t(v: Tok) Str {
  "t={v.text}:{v.n}"
}

fn peek(s: S) Int {
  s.n + s.o.size()
}

fn sink(own s: S) Int {
  s.n
}

`

// fieldWay is a way a function holds the struct a field is moved out of:
// its parameters, the arguments a call gives them, and how the body is
// wrapped around what it does with the struct, which is named s.
type fieldWay struct {
	name   string
	params string
	args   string
	open   string
	close  string
	// pointer marks a binding that holds a pointer to the value, which a
	// borrow of the whole copies instead of making.
	pointer bool
	// mutable marks a way whose fields may be assigned.
	mutable bool
}

var fieldWays = []fieldWay{
	{name: "let", params: "c: Bool", args: "c", open: "  let s = mk(N)\n"},
	{name: "mut", params: "c: Bool", args: "c", open: "  mut s = mk(N)\n", mutable: true},
	{name: "box", params: "c: Bool", args: "c", open: "  let s = &mut mk(N)\n", pointer: true, mutable: true},
	{name: "own parameter", params: "own s: S, c: Bool", args: "mk(N), c"},
	{name: "match name", params: "src: &mut [S], c: Bool", args: "&mut [mk(N)], c", open: "  match src.pop() {\n    s => {\n", close: "    },\n    _ => NONE,\n  }\n"},
}

// fieldKind is a field of S, and whether a value of its type moves when it
// is taken (it owns storage beyond strings) and has an empty value to
// leave in its place.
type fieldKind struct {
	field string
	moves bool
	// empty is false for a kind that moves and has no empty value.
	empty bool
	// ret is the field's type, for a function that returns it.
	ret string
	// fresh is a new value of the type.
	fresh string
}

var fieldKinds = []fieldKind{
	{field: "s", ret: "Str", fresh: "\"new\""},
	{field: "l", moves: true, empty: true, ret: "[Int]", fresh: "[9, 8, 7]"},
	{field: "i", moves: true, empty: true, ret: "Inner", fresh: "Inner{xs: [5]}"},
	{field: "m", moves: true, empty: true, ret: "[Int]?", fresh: "Maybe::new([3])"},
	{field: "f", moves: true, ret: "fn() Int", fresh: "fn() Int { 0 }"},
	{field: "t", ret: "Tok", fresh: "Tok{text: \"nt\", n: 0}"},
}

// fieldAfter is what a function does with the struct around taking the
// field F out of it, with show standing for the field's show function. A
// refused one says, by a part of the message, why.
type fieldAfter struct {
	name string
	body string
	// refused is the message of the refusal when the field moves.
	refused string
	// notPointer skips the way that holds a pointer.
	notPointer bool
	// assigns marks what assigns a field, which only a mutable way may.
	assigns bool
}

var fieldAfters = []fieldAfter{
	{name: "nothing", body: "let v = s.F\nshow(v)"},
	{name: "another field read", body: "let v = s.F\n\"{show(v)} {s.n} {s.o.size()}\""},
	{name: "another field moved", body: "let v = s.F\nlet w = s.o\n\"{show(v)} {w.size()}\""},
	{name: "taken in a tuple with another", body: "let v, w = (s.F, s.o)\n\"{show(v)} {w.size()}\""},
	{name: "returned", body: "RETURNED"},
	{name: "struct read whole", body: "let v = s.F\n\"{show(v)} {peek(WHOLE)}\"", refused: "is used after `s.F` was moved"},
	{name: "struct moved whole", body: "let v = s.F\n\"{show(v)} {sink(move s)}\"", refused: "is used after `s.F` was moved", notPointer: true},
	{name: "field read again", body: "let v = s.F\n\"{show(v)} {show(s.F)}\"", refused: "`s.F` is used after it was moved"},
	{name: "in a loop", body: "mut acc = \"\"\nfor mut k = 0; k < 2; k =+ 1 {\n  let v = s.F\n  acc = \"{acc}{show(v)}\"\n}\nacc", refused: "`s.F` was moved in an earlier pass through this loop"},
	{name: "in a loop it leaves", body: "mut acc = \"\"\nfor mut k = 0; k < 2; k =+ 1 {\n  let v = s.F\n  acc = \"{acc}{show(v)}\"\n  break\n}\nacc"},
	{name: "in a branch", body: "mut acc = \"-\"\nif c {\n  let v = s.F\n  acc = show(v)\n}\n\"{acc} {s.n} {s.o.size()}\""},
	{name: "in a branch, then whole", body: "mut acc = \"-\"\nif c {\n  let v = s.F\n  acc = show(v)\n}\n\"{acc} {peek(WHOLE)}\"", refused: "is used after `s.F` was moved"},
	{name: "closure made earlier", body: "let g = fn() Int { s.n }\nlet v = s.F\n\"{show(v)} {g()}\"", refused: "a closure reads `s`"},
	{name: "closure made later", body: "let v = s.F\nlet g = fn() Int { s.n }\n\"{show(v)} {g()}\"", refused: "a closure reads `s`"},
	{name: "borrow of the field alive", body: "let r = &s.F\nlet v = s.F\n\"{show(v)} {show(r.*)}\"", refused: "still borrows it"},
	{name: "borrow of the struct alive", body: "let r = BORROW\nlet v = s.F\n\"{show(v)} {r.n}\"", refused: "still borrows it"},
	{name: "borrow of another field alive", body: "let r = &s.o\nlet v = s.F\n\"{show(v)} {r.size()}\""},
	{name: "assigned again, then whole", body: "let v = s.F\ns.F = FRESH\n\"{show(v)} {show(s.F)} {peek(WHOLE)}\"", assigns: true},
	{name: "taken and put back", body: "s.F = s.F\n\"{show(s.F)} {peek(WHOLE)}\"", assigns: true},
	{name: "in a loop, assigned again before the next pass", body: "mut acc = \"\"\nfor mut k = 0; k < 2; k =+ 1 {\n  let v = s.F\n  acc = \"{acc}{show(v)}\"\n  s.F = FRESH\n}\n\"{acc} {peek(WHOLE)}\"", assigns: true},
	{name: "in a loop, assigned again on one path", body: "mut acc = \"\"\nfor mut k = 0; k < 2; k =+ 1 {\n  let v = s.F\n  acc = \"{acc}{show(v)}\"\n  if c {\n    s.F = FRESH\n  }\n}\nacc", refused: "`s.F` was moved in an earlier pass through this loop", assigns: true},
	{name: "in a branch, assigned again on the other", body: "mut acc = \"-\"\nif c {\n  let v = s.F\n  acc = show(v)\n} else {\n  s.F = FRESH\n}\n\"{acc} {peek(WHOLE)}\"", refused: "is used after `s.F` was moved", assigns: true},
	{name: "in a branch, assigned again after it", body: "mut acc = \"-\"\nif c {\n  let v = s.F\n  acc = show(v)\n}\ns.F = FRESH\n\"{acc} {show(s.F)} {peek(WHOLE)}\"", assigns: true},
}

// fieldCase is one program of the grid: the functions it adds to the
// prelude, the expression main prints, and its expected verdict.
type fieldCase struct {
	name    string
	funcs   string
	call    func(c string) string
	refused string
}

func indent(text, by string) string {
	lines := strings.Split(text, "\n")
	for i := range lines {
		if lines[i] != "" {
			lines[i] = by + lines[i]
		}
	}
	return strings.Join(lines, "\n")
}

// fieldGrid makes every program of the grid: each way of holding the
// struct, each kind of field, each thing done around the move.
func fieldGrid() []fieldCase {
	var cases []fieldCase
	n := 0
	for _, way := range fieldWays {
		for _, kind := range fieldKinds {
			for _, after := range fieldAfters {
				if after.notPointer && way.pointer || after.assigns && !way.mutable {
					continue
				}
				n++
				fn := fmt.Sprintf("case%d", n)
				whole, borrow := "s", "&s"
				if way.pointer {
					whole, borrow = "s.*", "s"
				}
				body := strings.NewReplacer("FRESH", kind.fresh, "F", kind.field, "show(", "show_"+kind.field+"(", "WHOLE", whole, "BORROW", borrow).Replace(after.body)
				var funcs string
				ret := "Str"
				if body == "RETURNED" {
					// The field is the function's result: a helper takes
					// it, and the case shows what the helper returns.
					ret = kind.ret
					body = "s." + kind.field
				}
				inner := indent(body, "  ")
				if way.close != "" {
					inner = indent(body, "      ")
				}
				open := strings.ReplaceAll(way.open, "N", fmt.Sprint(n))
				args := strings.ReplaceAll(way.args, "N", fmt.Sprint(n))
				none := "\"none\""
				if ret != "Str" {
					none = "panic(\"none\")"
				}
				funcs = fmt.Sprintf("fn %s(%s) %s {\n%s%s\n%s}\n", fn, way.params, ret, open, inner, strings.ReplaceAll(way.close, "NONE", none))
				call := func(c string) string { return fmt.Sprintf("%s(%s)", fn, strings.ReplaceAll(args, "c", c)) }
				if ret != "Str" {
					shown := "show_" + kind.field
					call = func(c string) string { return fmt.Sprintf("%s(%s(%s))", shown, fn, strings.ReplaceAll(args, "c", c)) }
				}
				refused := ""
				if kind.moves {
					refused = strings.ReplaceAll(after.refused, "F", kind.field)
					if !kind.empty && refused == "" {
						refused = "has no empty value to leave in its place"
					}
				}
				cases = append(cases, fieldCase{
					name:    fmt.Sprintf("%s/%s/%s", way.name, kind.field, after.name),
					funcs:   funcs,
					call:    call,
					refused: refused,
				})
			}
		}
	}
	return cases
}

// TestFieldMovesGrid builds the grid of moves out of a struct's fields.
// Each program the check accepts prints with the collector off, in a debug
// and a release build, what it prints with the collector, and leaves
// nothing live. Each one it refuses is refused for the reason expected.
func TestFieldMovesGrid(t *testing.T) {
	cases := fieldGrid()
	byGroup := map[string][]fieldCase{}
	var groups []string
	accepted, refused := 0, 0
	for _, tc := range cases {
		if tc.refused != "" {
			refused++
			tc := tc
			t.Run(tc.name+"/refused", func(t *testing.T) {
				t.Parallel()
				source := fieldMovePrelude + tc.funcs + "\nfn main() {\n  io::print(" + tc.call("true") + ")\n}\n"
				program, err := singleOwnerFrontendForTest("main.ard", source)
				if err != nil {
					t.Fatalf("frontend: %v\n%s", err, tc.funcs)
				}
				found := ownership.Errors(ownership.Check(program, ownership.Options{Include: FollowsOwnership}))
				var got []string
				for _, d := range found {
					got = append(got, d.Message)
				}
				// A function value has no empty value: a move of one is
				// refused for that before what follows it is looked at.
				want := tc.refused
				if len(found) == 0 || !strings.Contains(found[0].Message, want) && !strings.Contains(found[0].Message, "has no empty value") {
					t.Fatalf("diagnostics %q, want first to say %q\n%s", got, want, tc.funcs)
				}
				if found[0].Internal {
					t.Fatalf("internal error: %s", found[0].Message)
				}
			})
			continue
		}
		accepted++
		parts := strings.SplitN(tc.name, "/", 3)
		group := parts[0] + "/" + parts[1]
		if _, ok := byGroup[group]; !ok {
			groups = append(groups, group)
		}
		byGroup[group] = append(byGroup[group], tc)
	}
	sort.Strings(groups)
	for _, group := range groups {
		members := byGroup[group]
		var funcs, prints strings.Builder
		for _, tc := range members {
			funcs.WriteString(tc.funcs)
			funcs.WriteString("\n")
			for _, c := range []string{"true", "false"} {
				fmt.Fprintf(&prints, "  io::print(%q + %s)\n", tc.name+"/"+c+": ", tc.call(c))
			}
		}
		source := fieldMovePrelude + funcs.String() + "fn main() {\n" + prints.String() + "}\n"
		t.Run(group, func(t *testing.T) {
			t.Parallel()
			runAgainstCollector(t, source)
		})
	}
	if len(cases) != 576 || accepted != 336 || refused != 240 {
		t.Errorf("%d programs, %d accepted and %d refused, want 576, 336 and 240", len(cases), accepted, refused)
	}
}

// runAgainstCollector builds source with the collector, and without it for
// debugging and for release, and requires the builds without it to print
// what the collector's does and to leave nothing live.
func runAgainstCollector(t *testing.T, source string) {
	t.Helper()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	cmd := exec.Command(buildForTest(t, source))
	cmd.Env = virtualTime()
	want, err := cmd.Output()
	if err != nil {
		t.Fatalf("collector run: %v\nstdout:\n%s", err, want)
	}
	t.Logf("source:\n%s\nthe collector's output:\n%s", source, want)
	var wg sync.WaitGroup
	for _, debug := range []bool{true, false} {
		debug := debug
		wg.Add(1)
		t.Run(fmt.Sprintf("debug=%t", debug), func(t *testing.T) {
			defer wg.Done()
			stdout, live := runFreeing(t, source, debug)
			if stdout != string(want) {
				t.Fatalf("stdout:\n%s\nwant (the collector's):\n%s", stdout, want)
			}
			if live != 0 {
				t.Errorf("%d objects live at exit, want none", live)
			}
		})
	}
	wg.Wait()
}

// fieldMoveDecls adds to the prelude what the cases below use.
const fieldMoveDecls = `struct Outer {
  inner: S,
  tag: [Str],
}

struct Deep {
  outer: Outer,
  label: [Str],
}

struct Lex {
  tokens: [Str],
  errors: [Str],
  n: Int,
}

struct Box<$T> {
  v: $T,
  xs: [Int],
}

struct P {
  a: [Int],
  b: Int,
}

impl S {
  fn total() Int {
    self.o.size()
  }
}

fn mko(i: Int) Outer {
  Outer{inner: mk(i), tag: ["tag{i}"]}
}

fn sinko(own o: Outer) Int {
  o.tag.size()
}

fn pa(own a: [Int], b: Int) Str {
  "{a.size()}/{b}"
}

fn fails(c: Bool) Int!Str {
  match c {
    true => Result::err("no"),
    false => Result::ok(1),
  }
}

fn ms(i: Int) S? {
  Maybe::new(mk(i))
}

`

// TestFieldMovesBeyondTheGrid builds the moves the grid does not make:
// several parts at once, parts at depth, a binding bound again,
// generic structs, an evaluation order that matters, and a part in flight
// when a `try` returns.
func TestFieldMovesBeyondTheGrid(t *testing.T) {
	const program = `fn scan(src: Str) ([Str], [Str]) {
  let l = &mut Lex{tokens: [src, "{src}!"], errors: ["e {src}"], n: 0}
  l.n = 3
  (l.tokens, l.errors)
}

fn rebound() Str {
  mut s = mk(1)
  let v = s.l
  s = mk(2)
  "{show_l(v)} {peek(s)} {s.l.size()}"
}

fn depth2() Str {
  let o = mko(3)
  let v = o.inner.l
  let w = o.inner.i.xs
  "{show_l(v)} {w.size()} {o.tag.size()} {o.inner.n} {show_m(o.inner.m)}"
}

fn depth3(own d: Deep) ([Int], [Str], [Str]) {
  (d.outer.inner.i.xs, d.outer.tag, d.label)
}

fn others(own o: Outer) ([Str], [Str]) {
  let v = o.inner.l
  (o.inner.o, o.tag)
}

fn generic() Str {
  let b = Box{v: [1, 2], xs: [3]}
  let a = b.v
  "{a.size()} {b.xs.size()}"
}

fn generic_part(own b: Box<$T>) [Int] {
  b.xs
}

fn temporary_subject() Str {
  match ms(6) {
    s => {
      let v = s.l
      "{show_l(v)} {s.o.size()}"
    },
    _ => "none",
  }
}

fn literal_order() Str {
  let s = mk(7)
  let p = P{b: s.l.size(), a: s.l}
  "{p.a.size()} {p.b}"
}

fn named_order() Str {
  let s = mk(8)
  pa(b: s.l.size(), a: s.l)
}

fn in_flight(own s: S, c: Bool) [Int]!Str {
  let xs, n = (s.l, try fails(c))
  Result::ok(xs)
}

fn main() {
  let tokens, errors = scan("a")
  io::print("{tokens.size()} {tokens.at(1).or("")} {errors.at(0).or("")}")
  io::print(rebound())
  io::print(depth2())
  let xs, tag, label = depth3(Deep{outer: mko(9), label: ["l"]})
  io::print("{xs.size()} {tag.at(0).or("")} {label.size()}")
  let o, t = others(mko(10))
  io::print("{o.size()} {t.size()}")
  io::print(generic())
  let gl = generic_part(Box{v: ["a", "b"], xs: [1, 2, 3]})
  let gs = generic_part(Box{v: "s", xs: [4]})
  let gn = generic_part(Box{v: [[1], [2]], xs: []})
  let ys = [5, 6]
  let gf = generic_part(Box{v: fn() Int { ys.size() }, xs: [7, 8]})
  io::print("{gl.size()} {gs.size()} {gn.size()} {gf.size()}")
  io::print(temporary_subject())
  io::print(literal_order())
  io::print(named_order())
  match in_flight(mk(11), true) {
    ok(xs) => io::print("ok {xs.size()}"),
    err(e) => io::print("err {e}"),
  }
  match in_flight(mk(12), false) {
    ok(xs) => io::print("ok {xs.size()}"),
    err(e) => io::print("err {e}"),
  }
}
`
	runAgainstCollector(t, fieldMovePrelude+fieldMoveDecls+program)
}

// TestFieldMovesRefusedBeyondTheGrid refuses what the grid does not try:
// each says why, and what to write instead.
func TestFieldMovesRefusedBeyondTheGrid(t *testing.T) {
	tests := []struct {
		name, uses, program string
		line                int
		message, help       string
	}{
		{
			name: "a part of a value of a type parameter",
			program: `fn gv(own b: Box<$T>) $T {
  b.v
}

fn f() Int {
  gv(Box{v: [1], xs: []}).size()
}
`,
			line: 2, message: "`b.v` cannot be moved out of `b`: a value of a type parameter has no empty value to leave in its place",
		},
		{
			name: "a method call on a partly moved value",
			program: `fn f() Int {
  let s = mk(1)
  let v = s.l
  s.total() + v.size()
}
`,
			line: 4, message: "`s` is used after `s.l` was moved",
		},
		{
			name: "moved into a struct literal",
			program: `fn f() Int {
  let s = mk(1)
  let v = s.l
  let o = Outer{inner: s, tag: []}
  o.tag.size() + v.size()
}
`,
			line: 4, message: "`s` is used after `s.l` was moved",
		},
		{
			name: "moved into a list",
			program: `fn f() Int {
  let s = mk(1)
  let v = s.l
  let all = [s]
  all.size() + v.size()
}
`,
			line: 4, message: "`s` is used after `s.l` was moved",
		},
		{
			name: "sent on a channel",
			program: `fn f() Int {
  let ch = Chan::new<S>()
  let s = mk(1)
  let v = s.l
  ch.send(s)
  v.size()
}
`,
			line: 5, message: "`s` is used after `s.l` was moved",
		},
		{
			name: "captured by a fiber",
			uses: "use ard/async\n",
			program: `fn f() Int {
  let s = mk(1)
  let v = s.l
  async::start(fn() {
    io::print("{s.n}")
  })
  v.size()
}
`,
			line: 3, message: "`s.l` cannot be moved out of `s`: a closure reads `s`",
		},
		{
			name: "kept by a handle",
			uses: "use ard/c\n",
			program: `fn f() Int {
  let s = mk(1)
  let v = s.l
  let h = c::handle(s)
  v.size() + h.value().n
}
`,
			line: 4, message: "`s` is used after `s.l` was moved",
		},
		{
			name: "the outer value moved after a part at depth",
			program: `fn f() Int {
  let o = mko(1)
  let v = o.inner.l
  sinko(move o) + v.size()
}
`,
			line: 4, message: "`o` is used after `o.inner.l` was moved",
		},
		{
			name: "the outer value returned after a part at depth",
			program: `fn f() Outer {
  let o = mko(1)
  let v = o.inner.i
  o
}
`,
			line: 4, message: "`o` is used after `o.inner.i` was moved",
		},
		{
			name: "a part read after the part that holds it was moved",
			program: `fn f() Int {
  let o = mko(1)
  let v = o.inner.i
  o.inner.i.xs.size() + v.xs.size()
}
`,
			line: 4, message: "`o.inner.i.xs` is used after `o.inner.i` was moved",
		},
		{
			name: "a part that holds a moved one, read",
			program: `fn f() Int {
  let o = mko(1)
  let v = o.inner.l
  peek(o.inner) + v.size()
}
`,
			line: 4, message: "`o.inner` is used after `o.inner.l` was moved",
		},
		{
			name: "a pattern name over a named subject",
			program: `fn f() Int {
  let m = ms(1)
  match m {
    s => {
      let v = s.l
      v.size()
    },
    _ => 0,
  }
}
`,
			line: 5, message: "`s.l` cannot be moved out of `s`, which names part of another value",
		},
		{
			name: "a field order that reads a moved part",
			program: `fn f() Int {
  let s = mk(1)
  let p = P{a: s.l, b: s.l.size()}
  p.b
}
`,
			line: 3, message: "`s.l` is used after it was moved",
		},
		{
			name: "a field of a moved part assigned",
			program: `fn f() Int {
  mut s = mk(1)
  let v = s.i
  s.i.xs = [1]
  v.xs.size()
}
`,
			line: 4, message: "`s.i.xs` is used after `s.i` was moved",
		},
		{
			name: "in the value of a select's arm",
			program: `fn f() Int {
  let ch = Chan::new<[Int]>()
  let s = mk(1)
  select {
    ch.send(s.l) => 0,
    _ => s.l.size(),
  }
}
`,
			line: 4, message: "`s.l` cannot be moved out of `s` in an arm of a select: every arm's value is made before one is chosen",
			help: "bind `s.l` to a name before the select, and send that",
		},
		{
			name: "out of self in a fn mut method",
			program: `impl Lex {
  fn mut take() [Str] {
    self.tokens
  }
}
`,
			line: 3, message: "`self.tokens` cannot be moved out of `self`: it belongs to the method's caller",
			help: "write `self.tokens.copy()`, or take its items with `for own` over `self.tokens`, which leaves it empty",
		},
		{
			name: "out of a parameter that is not own",
			program: `fn f(l: Lex) [Str] {
  l.tokens
}
`,
			line: 2, message: "`l.tokens` cannot be moved out of `l`: it belongs to the caller",
			help: "declare the parameter `own` so the caller gives `l` up, or write `l.tokens.copy()`",
		},
		{
			name: "out of what a pointer parameter points at",
			program: `fn f(l: &mut Lex) [Str] {
  l.tokens
}
`,
			line: 2, message: "`l.tokens` cannot be moved out of `l`: it belongs to the caller",
			help: "write `l.tokens.copy()`, or take its items with `for own` over `l.tokens`, which leaves it empty",
		},
		{
			name: "a function value",
			program: `fn f() Int {
  let s = mk(1)
  let g = s.f
  g()
}
`,
			line: 3, message: "`s.f` cannot be moved out of `s`: a function value has no empty value to leave in its place",
			help: "move `s` whole, or keep the part in a Maybe",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			head := tt.uses + fieldMovePrelude + fieldMoveDecls
			source := head + tt.program + "\nfn main() {\n}\n"
			program, err := singleOwnerFrontendForTest("main.ard", source)
			if err != nil {
				t.Fatalf("frontend: %v", err)
			}
			found := ownership.Errors(ownership.Check(program, ownership.Options{Include: FollowsOwnership}))
			offset := strings.Count(head, "\n")
			var got []string
			for _, d := range found {
				got = append(got, fmt.Sprintf("%d: %s (%s)", int(d.Pos.Line)-offset, d.Message, d.Help))
			}
			if len(found) == 0 || int(found[0].Pos.Line)-offset != tt.line || found[0].Message != tt.message || tt.help != "" && found[0].Help != tt.help {
				t.Fatalf("diagnostics:\n  %s\nwant first:\n  %d: %s (%s)", strings.Join(got, "\n  "), tt.line, tt.message, tt.help)
			}
		})
	}
}

// runWithMissedReads builds source with the collector off as if the check
// had missed every read of a moved part (ownership's UncheckedPartReads),
// runs it, and returns what it wrote and how many objects were live at
// exit.
func runWithMissedReads(t *testing.T, source string, debug bool) (string, int) {
	t.Helper()
	stdout, stderr, err := runMissingReads(t, source, debug)
	if err != nil {
		t.Fatalf("run: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	var collections, live int
	if _, err := fmt.Sscanf(stderr, "ard: %d collections, %d objects live", &collections, &live); err != nil {
		t.Fatalf("stderr = %q: %v", stderr, err)
	}
	return stdout, live
}

// runMissingReads is runWithMissedReads, returning what the program wrote
// to its error output and how it exited instead.
func runMissingReads(t *testing.T, source string, debug bool) (string, string, error) {
	t.Helper()
	program, err := singleOwnerFrontendForTest("main.ard", source)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	found, plan := ownership.CheckWithPlan(program, ownership.Options{Include: FollowsOwnership, UncheckedPartReads: true})
	// The plan's verification finds the reads the check let through.
	internal := 0
	for _, d := range ownership.Errors(found) {
		if !d.Internal {
			t.Fatalf("ownership: %s at line %d", d.Message, d.Pos.Line)
		}
		internal++
	}
	if internal == 0 {
		t.Fatalf("the plan's verification found no read of a moved part")
	}
	binary := filepath.Join(t.TempDir(), "program")
	if err := Build(program, BuildOptions{Output: binary, Debug: debug, NoCollector: true, Drops: dropPlanOf(plan)}); err != nil {
		t.Fatalf("build: %v", err)
	}
	cmd := exec.Command(binary)
	cmd.Env = virtualTime("ARD_GC_TRACE=1")
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err = cmd.Run()
	return out.String(), errs.String(), err
}

// TestMissedReadsOfMovedPartsFailSoft shows what a program would do if
// the check missed a read of a part moved out of a value, and the plan's
// verification, which finds each such read, were off: the part was
// left as the zeroes of its type, which for every kind of part that may
// be moved is an empty value of that type. Read, it is an empty string,
// list or map, a Maybe with nothing in it, a struct or an array of such
// values, a Result that is an error with an empty value, or a union whose
// first case is one; changed, a list grows as a new one does, and a map,
// which is left with no table, stops the program cleanly with a panic;
// freed, it frees nothing. So the program reads an empty value, frees
// nothing twice and leaves nothing live, or panics. A function value and a trait value have no such
// value: a part of either kind is never moved (emptiable).
func TestMissedReadsOfMovedPartsFailSoft(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	const program = `use ard/io

struct Inner {
  xs: [Int],
  name: Str,
}

struct Other {
  ys: [Str],
}

type U = Inner | Other

struct All {
  l: [Int],
  mp: [Str: [Int]],
  st: Inner,
  m: [Int]?,
  r: [Int]!Str,
  a: [[Int]; 2],
  u: U,
  mf: Maybe<fn() Int>,
  n: Int,
}

fn mk() All {
  let ys = [11, 12]
  All{l: [1, 2], mp: ["k": [3]], st: Inner{xs: [4], name: "in"}, m: Maybe::new([5]), r: Result::ok([6, 7]), a: [[8], [9, 9]], u: Inner{xs: [10], name: "un"}, mf: Maybe::new(fn() Int { ys.size() }), n: 1}
}

fn show_mf(mf: Maybe<fn() Int>) Str {
  match mf {
    f => "some {f()}",
    _ => "none",
  }
}

fn show_u(u: U) Str {
  match u {
    Inner(it) => "inner {it.xs.size()} '{it.name}'",
    Other(it) => "other {it.ys.size()}",
  }
}

fn show(x: All) Str {
  let m = match x.m {
    v => "some {v.size()}",
    _ => "none",
  }
  let r = match x.r {
    ok(v) => "ok {v.size()}",
    err(e) => "err '{e}'",
  }
  "l={x.l.size()} mp={x.mp.size()} st={x.st.xs.size()}'{x.st.name}' m={m} r={r} a={x.a.at(0).or([]).size()},{x.a.at(1).or([]).size()} u={show_u(x.u)} mf={show_mf(x.mf)} n={x.n}"
}

fn main() {
  let write_map = WRITE
  let x = mk()
  let l = x.l
  let mp = x.mp
  let st = x.st
  let m = x.m
  let r = x.r
  let a = x.a
  let u = x.u
  let mf = x.mf
  io::print("taken: {l.size()} {mp.size()} {st.xs.size()} {m.is_some()} {r.is_ok()} {a.size()} {show_u(u)} {show_mf(mf)}")
  io::print("left: {show(x)}")
  io::print("again: {x.l.size()} {x.mp.get("k").is_some()} {x.st.xs.at(0).or(-1)}")
  mut y = mk()
  let l2 = y.l
  let mp2 = y.mp
  let st2 = y.st
  y.l.push(3)
  y.st.xs.push(4)
  io::print("changed: {y.l.size()} {l2.size()} {y.mp.size()} {mp2.size()} {y.st.xs.size()} {st2.xs.size()}")
  if write_map {
    y.mp.set("z", [1, 2])
    io::print("not reached")
  }
}
`
	const want = "taken: 2 1 1 true true 2 inner 1 'un' some 2\n" +
		"left: l=0 mp=0 st=0'' m=none r=err '' a=0,0 u=inner 0 '' mf=none n=1\n" +
		"again: 0 false -1\n" +
		"changed: 1 2 0 1 1 1\n"
	for _, debug := range []bool{true, false} {
		t.Run(fmt.Sprintf("debug=%t", debug), func(t *testing.T) {
			t.Parallel()
			stdout, live := runWithMissedReads(t, strings.ReplaceAll(program, "WRITE", "false"), debug)
			if stdout != want {
				t.Fatalf("stdout:\n%s\nwant:\n%s", stdout, want)
			}
			if live != 0 {
				t.Errorf("%d objects live at exit, want none", live)
			}
		})
		t.Run(fmt.Sprintf("a map written/debug=%t", debug), func(t *testing.T) {
			t.Parallel()
			stdout, stderr, err := runMissingReads(t, strings.ReplaceAll(program, "WRITE", "true"), debug)
			if err == nil || !strings.Contains(stderr, "panic: assignment to entry in nil map") || stdout != want {
				t.Fatalf("err = %v\nstdout:\n%s\nstderr:\n%s\nwant a panic after:\n%s", err, stdout, stderr, want)
			}
		})
	}
}

// TestPartsWithNoEmptyValueAreNotMoved refuses to move a function value or
// a trait value out of a struct, even with the reads after it unchecked:
// the zeroes it would be left as are no function to call. (A struct cannot
// hold a pointer, so no part is one.)
func TestPartsWithNoEmptyValueAreNotMoved(t *testing.T) {
	const program = `use ard/io

trait Shape {
  fn area() Int
}

struct Sq {
  side: Int,
}

impl Shape for Sq {
  fn area() Int {
    self.side * self.side
  }
}

struct Holder {
  f: fn() Int,
  sh: Shape,
  n: Int,
}

fn f() Int {
  let h = Holder{f: fn() Int { 1 }, sh: Sq{side: 2}, n: 3}
  let g = h.f
  g()
}

fn s() Int {
  let h = Holder{f: fn() Int { 1 }, sh: Sq{side: 2}, n: 3}
  let sh = h.sh
  sh.area()
}

fn main() {
  io::print("{f()} {s()}")
}
`
	src, err := singleOwnerFrontendForTest("main.ard", program)
	if err != nil {
		t.Fatalf("frontend: %v", err)
	}
	found := ownership.Errors(ownership.Check(src, ownership.Options{Include: FollowsOwnership, UncheckedPartReads: true}))
	var got []string
	for _, d := range found {
		got = append(got, fmt.Sprintf("%d: %s", d.Pos.Line, d.Message))
	}
	want := []string{
		"25: `h.f` cannot be moved out of `h`: a function value has no empty value to leave in its place",
		"31: `h.sh` cannot be moved out of `h`: a trait value has no empty value to leave in its place",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("diagnostics:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// TestPartsThatCopyAreTakenAtTheLastUse counts the strings a program copies
// taking a part that copies implicitly, a string or a struct of strings,
// out of a value. Read at the last use of the binding that holds the
// value, the part is taken out and nothing is copied; read where the
// binding is still used afterwards, it is copied, a hundred times over.
func TestPartsThatCopyAreTakenAtTheLastUse(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	run := func(body string) string {
		return "fn main() {\n  mut list: [Str] = []\n  for mut i = 0; i < 100; i =+ 1 {\n    list.push(" + body + ")\n  }\n  io::print(\"{list.size()} {list.at(99).or(\\\"\\\")}\")\n}\n"
	}
	tests := []struct {
		name, decls, body, stdout string
		copies                    int
	}{
		{
			name:   "returned from a binding",
			decls:  "fn text_of(i: Int) Str {\n  let t = make(i)\n  t.text\n}\n\n",
			body:   "text_of(i)",
			stdout: "100 t99\n",
		},
		{
			name:   "returned from an own parameter",
			body:   "own_text(make(i))",
			stdout: "100 t99\n",
		},
		{
			name:   "at depth",
			decls:  "fn deep(i: Int) Str {\n  let h = keep(make(i))\n  h.tok.text\n}\n\n",
			body:   "deep(i)",
			stdout: "100 t99\n",
		},
		{
			name:   "a struct of strings",
			decls:  "fn tok_of(i: Int) Str {\n  let p = Pair{a: make(i), b: make(i + 1)}\n  let t = p.b\n  t.text\n}\n\n",
			body:   "tok_of(i)",
			stdout: "100 t100\n",
		},
		{
			name:   "through a match name",
			decls:  "fn first(i: Int) Str {\n  let ts = &mut [make(i)]\n  match ts.pop() {\n    t => t.text,\n    _ => \"\",\n  }\n}\n\n",
			body:   "first(i)",
			stdout: "100 t99\n",
		},
		{
			name:   "the binding read after",
			decls:  "fn and_n(i: Int) Str {\n  let t = make(i)\n  let s = t.text\n  \"{s}{t.n}\"\n}\n\n",
			body:   "and_n(i)",
			stdout: "100 t9999\n",
			copies: 100,
		},
		{
			name:   "two parts in one statement",
			decls:  "fn cat(own a: Str, own b: Str) Str {\n  \"{a}{b}\"\n}\n\nfn both_texts(i: Int) Str {\n  let p = Pair{a: make(i), b: make(i + 1)}\n  cat(p.a.text, p.b.text)\n}\n\n",
			body:   "both_texts(i)",
			stdout: "100 t99t100\n",
			copies: 200,
		},
		{
			name:   "in a loop around it",
			decls:  "fn twice(i: Int) Str {\n  let t = make(i)\n  mut out = \"\"\n  for mut k = 0; k < 2; k =+ 1 {\n    let s = t.text\n    out = \"{out}{s}\"\n  }\n  out\n}\n\n",
			body:   "twice(i)",
			stdout: "100 t99t99\n",
			copies: 200,
		},
	}
	for _, tt := range tests {
		for _, debug := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/debug=%t", tt.name, debug), func(t *testing.T) {
				t.Parallel()
				counts := runCountingStrings(t, lastUsePrelude+tt.decls+run(tt.body), debug)
				if counts.stdout != tt.stdout {
					t.Fatalf("stdout = %q, want %q", counts.stdout, tt.stdout)
				}
				if counts.copiedBytes != tt.copies {
					t.Errorf("copied %d strings with bytes, want %d", counts.copiedBytes, tt.copies)
				}
				if counts.live != 0 {
					t.Errorf("%d objects live at exit, want none", counts.live)
				}
			})
		}
	}
}
