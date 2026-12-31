package native

import "testing"

// A module-level binding's initializer is checked and lowered as a
// function that returns the binding's value: what it makes along the way
// and does not return is freed as it returns. At f530ad7b the initializer
// was lowered alone and freed nothing, so each left its temporaries live
// for as long as the program ran (`let S = "m {1}"` left 2 objects, S and
// the string `{1}` made). Each program here leaves exactly what its
// bindings hold.
func TestModuleInitializersFreeTheirTemporaries(t *testing.T) {
	const decls = `fn size(s: Str) Int {
  s.size()
}

fn mk() [Str] {
  ["m {1}", "n {2}"]
}

fn firstOf(xs: [Str]) Str {
  xs[0]
}

fn none() Str? {
  Maybe::new()
}

fn get() Str!Str {
  Result::ok("r {1}")
}

`
	cases := []struct {
		name, binding, show, stdout string
		// held is what the bindings hold at exit.
		held int
		// change is what main does before it shows the binding.
		change string
	}{
		{"an interpolation", `let S = "m {1}"`, "S", "m 1", 1, ""},
		{"an interpolation of two parts", `let S = "m {1} {2}"`, "S", "m 1 2", 1, ""},
		{"a mut binding's interpolation", `mut S = "g {1}"`, "S", "g 1", 1, ""},
		{"a call given a temporary", `let N = size("a {1}")`, `"{N}"`, "3", 0, ""},
		{"a call given a new list", `let F = firstOf(mk())`, "F", "m 1", 1, ""},
		{"a block with a binding", "let B = {\n  let t = \"b {1}\"\n  t.size()\n}", `"{B}"`, "3", 0, ""},
		{"a block with a binding it hands a part of", "let E = {\n  let xs = mk()\n  xs[0]\n}", "E", "m 1", 1, ""},
		{"a block that hands on its binding", "let E = {\n  let xs = mk()\n  xs\n}", "E[1]", "n 2", 3, ""},
		{"an or with a new default", `let O = none().or("d {1}")`, "O", "d 1", 1, ""},
		{"an expect", `let T = get().expect("t")`, "T", "r 1", 1, ""},
		{"a match on a temporary", "let M = match mk().size() {\n  2 => \"two\",\n  _ => \"other\",\n}", "M", "two", 0, ""},
		{"a list literal", `let L = ["a {1}", "b {2}"]`, "L[1]", "b 2", 3, ""},
		{"a list built from temporaries", `let L = [firstOf(mk()), "c"]`, "L[0]", "m 1", 2, ""},
		{"a list of constants", `let L = ["a", "b"]`, "L[1]", "b", 1, ""},
		{"a closure", `let F = fn() Str { "f {1}" }`, "F()", "f 1", 0, ""},
		{"a copy of another binding", "let A = [\"a {1}\"]\nlet B = A.copy()", "B[0]", "a 1", 4, ""},
		{"a part of a mut binding, assigned after", "mut A = [\"a {1}\"]\nlet B = A[0]", "B", "a 1", 3, `A = ["x {2}"]`},
	}
	for _, c := range cases {
		main := "fn main() {\n  " + c.change + "\n  io::print(" + c.show + ")\n}\n"
		runModuleCases(t, []soundCase{{
			name:    c.name,
			program: decls + c.binding + "\n\n" + main,
			stdout:  c.stdout + "\n",
		}}, c.held)
	}
}

// What a function may not do with a module binding, an initializer may
// not either: hand on the value of another, which still owns it, or keep a
// view of one. At f530ad7b both were accepted; the view was of the value
// assigned over, and read freed memory once the initializer freed what it
// made.
func TestModuleInitializersFollowTheRulesOfFunctions(t *testing.T) {
	runRefusedCases(t, []refusedCase{
		{
			name: "the value of another binding",
			program: `mut A = ["a {1}"]
let B = A

fn main() {
  A = ["x {2}"]
  io::print(B[0])
}
`,
			message: "`A` cannot be moved out of `A`",
			line:    2,
			stdout:  "a 1\n",
		},
		{
			name: "a view of another binding",
			program: `mut A = ["a {1}", "b {2}"]
let V = A.slice(start: 1).expect("s")

fn main() {
  A = ["x {2}"]
  io::print(V[0])
}
`,
			message: "a borrow cannot be stored in a module binding",
			line:    2,
			stdout:  "b 2\n",
		},
	})
}
