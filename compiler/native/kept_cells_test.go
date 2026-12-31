package native

import "testing"

// `&` of a value bound to a name puts the value in a cell the name owns,
// which is freed with the value in it. At 2f96ab4f `&` of a value another
// owner holds was accepted there and each of these panicked with "freed an
// object twice". With the collector the cell shares the owner's storage.
func TestKeptPointersToValuesTheStatementDoesNotOwn(t *testing.T) {
	const uses = "use ard/c\n"
	const decls = `fn show(p: &[Str]) Int {
  p.size()
}

`
	const message = "`&` of a value this statement does not own cannot be kept past the statement"
	runRefusedCases(t, []refusedCase{
		{
			name: "a binding through or",
			uses: uses,
			program: decls + `fn main() {
  let xs = ["a {1}", "b {2}"]
  let m: [Str]? = Maybe::new()
  let p = &m.or(xs)
  io::print("{show(p)} {xs[0]}")
}
`,
			message: message,
			line:    8,
			stdout:  "2 a 1\n",
		},
		{
			name: "a block's binding",
			uses: uses,
			program: decls + `fn main() {
  let xs = ["a {1}", "b {2}"]
  let p = &{ xs }
  io::print("{show(p)} {xs[0]}")
}
`,
			message: message,
			line:    7,
			stdout:  "2 a 1\n",
		},
		{
			name: "the value a handle lends",
			uses: uses,
			program: decls + `fn main() {
  let h = c::handle<[Str]>(["a {1}", "b {2}"])
  let p = &h.value()
  io::print("{show(p)}")
  h.delete()
}
`,
			message: "`&` of the value a `c::Handle` lends cannot be kept past the statement",
			line:    7,
			stdout:  "2\n",
		},
	})
	runSoundCases(t, []soundCase{
		{
			name: "read within the statement",
			uses: uses,
			program: decls + `fn main() {
  let xs = ["a {1}", "b {2}"]
  let m: [Str]? = Maybe::new()
  let h = c::handle<[Str]>(["c {1}"])
  io::print("{show(&m.or(xs))} {show(&{ xs })} {show(&h.value())} {xs[0]}")
  h.delete()
}
`,
			stdout: "2 2 1 a 1\n",
		},
		{
			name: "kept, of values the statement owns",
			uses: uses,
			program: decls + `fn mk() [Str] {
  ["n {1}"]
}

fn main() {
  let p = &Maybe::new(mk()).or(mk())
  let s = &"lit"
  let e = &Maybe::new<[Str]>()
  io::print("{show(p)} {s.*} {e.*.is_some()}")
}
`,
			stdout: "1 lit false\n",
		},
		{
			name: "a name for the value first",
			uses: uses,
			program: decls + `fn main() {
  let xs = ["a {1}", "b {2}"]
  let m: [Str]? = Maybe::new()
  let v = m.or(xs)
  let p = &v
  io::print("{show(p)} {p.*[0]}")
}
`,
			stdout: "2 a 1\n",
		},
	})
}
