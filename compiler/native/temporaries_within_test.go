package native

import (
	"fmt"
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/ownership"
)

// A temporary is freed when the statement that makes it is done, so a
// borrow a call returns of it is refused only if it is still in use after
// that statement: bound to a name used later, stored, returned or walked
// by a loop. A borrow used up within the statement (a match whose arms
// copy out of it, an argument to a call that returns nothing borrowed, an
// interpolation, a comparison, `.size()`) builds, for an argument, the
// function value called and the value a combinator is called on alike.
// At 8b8df7fb each of the within-statement uses below was refused, and
// several had been since earlier rounds; 647b17ec built them correctly.
func TestTemporariesUsedWithinTheirStatement(t *testing.T) {
	const decls = `struct H {
  f: fn() &Str,
}

struct F {
  g: fn([Str]) Slice<Str>,
}

fn mkh(n: Int) H {
  let s = "m {n}"
  H{f: fn() &Str { &s }}
}

fn mk() [Str] {
  ["a {1}", "b"]
}

fn mkl() [Str]? {
  Maybe::new(["a {1}", "b"])
}

fn mkr() [Str]!Str {
  Result::ok(["a {1}", "b"])
}

fn mke() Int![Str] {
  Result::err(["a {1}", "b"])
}

fn view(l: [Str]) Slice<Str> {
  l.slice().expect("s")
}

fn sview(l: Slice<Str>) Slice<Str> {
  l
}

fn first(p: &[Str]) &Str {
  &p[0]
}

fn callh(h: H) &Str {
  h.f()
}

fn count(s: Slice<Str>) Int {
  s.size()
}

fn via(cb: fn([Str]) Slice<Str>) Str {
  mkl().map(cb).expect("v")[0]
}

`
	// Each line is used up within its statement: built, and the same as
	// with the collector, with nothing live at the end.
	within := map[string]string{
		"an argument viewed, indexed":            `io::print(view(mk())[0])`,
		"an argument viewed, measured":           `io::print("{view(mk()).size()}")`,
		"a slice of a temporary passed on":       `io::print(sview(mk().slice().expect("s"))[0])`,
		"a borrow of a temporary passed on":      `io::print(first(&mk()).*)`,
		"a borrow of a list literal":             `io::print(first(&["a {1}"]).*)`,
		"a function value called on the spot":    `io::print(mkh(1).f().*)`,
		"an or with a new default called":        `let m: [Str: H] = ["k": mkh(1)]` + "\n  " + `io::print(m.get("k").or(mkh(9)).f().*)`,
		"a holder of a function value passed":    `io::print(callh(mkh(1)).*)`,
		"Maybe.map, an inline receiver":          `io::print(Maybe::new(mk()).map(fn(l: [Str]) Slice<Str> { l.slice().expect("s") }).expect("v")[0])`,
		"Maybe.map, a match subject copied from": "let t = match mkl().map(fn(l: [Str]) Slice<Str> { l.slice().expect(\"s\") }) {\n    s => s[0],\n    _ => \"none\",\n  }\n  io::print(t)",
		"Maybe.map, an argument":                 `io::print("{count(mkl().map(view).expect("v"))}")`,
		"Maybe.map, compared":                    `io::print("{mkl().map(view).expect("v")[0] == "a 1"}")`,
		"Maybe.and_then, interpolated":           `io::print("{mkl().and_then(fn(l: [Str]) Slice<Str>? { l.slice() }).expect("v")[1]}")`,
		"Result.map, a match subject":            "match mkr().map(view) {\n    ok(s) => io::print(s[0]),\n    err(e) => io::print(e),\n  }",
		"Result.and_then, measured":              `io::print("{mkr().and_then(fn(l: [Str]) Slice<Str>!Str { Result::ok(l.slice().expect("s")) }).expect("v").size()}")`,
		"Result.map_err, indexed":                `io::print(mke().map_err(view).expect_err("v")[0])`,
		"Maybe.map, a callback a parameter":      `io::print(via(view))`,
		"Maybe.map, a callback in a field":       `let f = F{g: view}` + "\n  " + `io::print(mkl().map(f.g).expect("v")[0])`,
	}
	for name, body := range within {
		program := soundnessPrelude + decls + "fn main() {\n  " + body + "\n}\n"
		t.Run("within, "+name, func(t *testing.T) {
			t.Parallel()
			checkBuildsUnlessRefusedFor(t, program, "")
		})
	}

	// The same borrows kept past the statement: refused with the message
	// of the operand that is gone.
	const argument = "the call returns a borrow, and one of its arguments is a value that is gone after this statement"
	const called = "the call returns a borrow, and the function value it calls is gone after this statement"
	const receiver = "the call returns a borrow, and the value it is called on is gone after this statement"
	kept := []struct{ name, body, use, want string }{
		{"an argument viewed", `let v = view(mk())`, `v[0]`, argument},
		{"a slice of a temporary passed on", `let v = sview(mk().slice().expect("s"))`, `v[0]`, argument},
		{"a borrow of a temporary passed on", `let v = first(&mk())`, `v.*`, argument},
		{"a function value called on the spot", `let v = mkh(1).f()`, `v.*`, called},
		{"a holder of a function value passed", `let v = callh(mkh(1))`, `v.*`, argument},
		{"Maybe.map", `let v = mkl().map(view)`, `v.expect("v")[0]`, receiver},
		{"Maybe.map, inline", `let v = Maybe::new(mk()).map(fn(l: [Str]) Slice<Str> { l.slice().expect("s") })`, `v.expect("v")[0]`, receiver},
		{"Maybe.map, out of a match", "let ys = [\"q\"]\n  let v = match mkl().map(view) {\n    s => s,\n    _ => ys.slice().expect(\"s\"),\n  }", `v[0]`, receiver},
		{"Maybe.map, walked by a loop", "mut last = \"\"\n  for s in mkl().map(view).expect(\"v\") {\n    last = s\n  }\n  let v = last", `v`, receiver},
		{"Result.map_err", `let v = mke().map_err(view)`, `v.expect_err("v")[0]`, receiver},
		{"Maybe.map, a callback in a field", "let f = F{g: view}\n  let v = mkl().map(f.g)", `v.expect("v")[0]`, receiver},
	}
	for _, k := range kept {
		program := soundnessPrelude + decls + "fn main() {\n  " + k.body + "\n  let junk = [\"x {3}\", \"y {4}\", \"w {5}\"]\n  io::print(" + k.use + ")\n  io::print(junk[0])\n}\n"
		want := k.want
		if strings.Contains(k.name, "walked by a loop") {
			// The loop copies each element out: nothing borrowed is
			// left once it is done.
			want = ""
		}
		t.Run("kept, "+k.name, func(t *testing.T) {
			t.Parallel()
			if want == "" {
				checkRefusedOrSound(t, program, 0)
				return
			}
			checkBuildsUnlessRefusedFor(t, program, want)
		})
	}
}

// A callback that returns a borrow of what it captured, and not of what it
// is given, ties the result to the capture: called on a temporary, the
// result may be kept, and a change to the capture while it is held is
// refused at the change. At 8b8df7fb each was refused because the value it
// was called on was a temporary.
func TestCombinatorCallbacksBorrowingTheirCaptures(t *testing.T) {
	const decls = `fn mkl() [Str]? {
  Maybe::new(["a {1}", "b"])
}

fn mkr() [Str]!Str {
  Result::ok(["a {1}", "b"])
}

`
	type form struct{ name, setup, call, use, change string }
	forms := []form{
		{"a Str, inline", `mut s = "c {1}"`, `mkl().map(fn(l: [Str]) &Str { &s })`, `v.expect("v").*`, `s = "z {2}"`},
		{"a Str, named first", "mut s = \"c {1}\"\n  let f = fn(l: [Str]) &Str { &s }", `mkl().map(f)`, `v.expect("v").*`, `s = "z {2}"`},
		{"a list viewed, inline", `mut xs = ["c {1}", "d"]`, `mkl().map(fn(l: [Str]) Slice<Str> { xs.slice().expect("s") })`, `v.expect("v")[0]`, `xs = ["z {2}"]`},
		{"a list viewed, named first", "mut xs = [\"c {1}\", \"d\"]\n  let f = fn(l: [Str]) Slice<Str> { xs.slice().expect(\"s\") }", `mkl().map(f)`, `v.expect("v")[0]`, `xs = ["z {2}"]`},
		{"a list viewed, on an inline receiver", `mut xs = ["c {1}", "d"]`, `Maybe::new(["q {7}"]).map(fn(l: [Str]) Slice<Str> { xs.slice().expect("s") })`, `v.expect("v")[0]`, `xs = ["z {2}"]`},
		{"a list viewed, Result.and_then", `mut xs = ["c {1}", "d"]`, `mkr().and_then(fn(l: [Str]) Slice<Str>!Str { Result::ok(xs.slice().expect("s")) })`, `v.expect("v")[0]`, `xs = ["z {2}"]`},
		{"a pointer", `let p = &mut ["c {1}", "d"]`, `mkl().map(fn(l: [Str]) &[Str] { p })`, `v.expect("v").*[0]`, `p.* = ["z {2}"]`},
	}
	for _, f := range forms {
		for _, changed := range []bool{false, true} {
			body := f.setup + "\n  let v = " + f.call
			if changed {
				body += "\n  " + f.change
			}
			program := soundnessPrelude + decls + "fn main() {\n  " + body + "\n  let junk = [\"x {3}\", \"y {4}\", \"w {5}\"]\n  io::print(" + f.use + ")\n  io::print(junk[0])\n}\n"
			name := fmt.Sprintf("%s, changed %v", f.name, changed)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				if !changed {
					checkBuildsUnlessRefusedFor(t, program, "")
					return
				}
				air, err := singleOwnerFrontendForTest("main.ard", program)
				if err != nil {
					t.Fatalf("frontend: %v", err)
				}
				found := ownership.Check(air, ownership.Options{Include: FollowsOwnership})
				if len(found) == 0 || found[0].Internal || !strings.Contains(found[0].Message, "while `v` still borrows it") {
					t.Fatalf("diagnostics %v, want the change refused while `v` borrows it", found)
				}
			})
		}
	}
}
