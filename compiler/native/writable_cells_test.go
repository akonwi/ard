package native

import "testing"

// `&mut` of a value the statement does not own points at a cell made for
// the statement, which gets a copy of the value's descriptor and shares its
// storage. A change through it that grows or replaces that storage freed
// what the owner still held, which then freed it again: at 647b17ec each of
// these panicked with "freed an object twice". With the collector the
// change is made to the copy, and lost. Without it they are refused.
func TestWritablePointersToValuesTheStatementDoesNotOwn(t *testing.T) {
	const uses = "use ard/c\nuse ard/unsafe\n"
	const decls = `fn add(xs: &mut [Str], v: Int) {
  for i in 0..40 {
    xs.push("p {v}")
  }
}

fn mkany() Any {
  ["u {1}", "u2"]
}

`
	runRefusedCases(t, []refusedCase{
		{
			name: "the value a handle lends",
			uses: uses,
			program: decls + `fn main() {
  let h = c::handle<[Str]>(["a {1}", "b {2}"])
  add(&mut h.value(), 1)
  io::print("{h.value().size()} {h.value()[0]}")
  h.delete()
}
`,
			message: "`&mut` of the value a `c::Handle` lends cannot be written through",
			line:    13,
			stdout:  "2 a 1\n",
		},
		{
			name: "the value a handle lends, bound",
			uses: uses,
			program: decls + `fn main() {
  let h = c::handle<[Str]>(["a {1}", "b {2}"])
  let p = &mut h.value()
  p.push("c")
  io::print("{h.value().size()} {h.value()[0]}")
  h.delete()
}
`,
			message: "`&mut` of the value a `c::Handle` lends cannot be written through",
			line:    13,
			stdout:  "2 a 1\n",
		},
		{
			name: "a binding's value through or",
			uses: uses,
			program: decls + `fn main() {
  let xs = ["a {1}", "b {2}"]
  let m: [Str]? = Maybe::new()
  add(&mut m.or(xs), 1)
  io::print("{xs.size()} {xs[0]}")
}
`,
			message: "`&mut` of a value this statement does not own cannot be written through",
			line:    14,
			stdout:  "2 a 1\n",
		},
		{
			// Its value is still the Any's, which is freed as the
			// statement ends.
			name: "what an Any made for the statement holds",
			uses: uses,
			program: decls + `fn main() {
  add(&mut unsafe::cast<[Str]>(mkany()).expect("c"), 1)
  io::print("ok")
}
`,
			message: "`&mut` of a value this statement does not own cannot be written through",
			line:    12,
			stdout:  "ok\n",
		},
		{
			name: "what an Any holds",
			uses: uses,
			program: decls + `fn main() {
  let a: Any = mkany()
  add(&mut unsafe::cast<[Str]>(a).expect("c"), 1)
  io::print(unsafe::cast<[Str]>(a).expect("c")[0])
}
`,
			message: "`&mut` of a value this statement does not own cannot be written through",
			line:    13,
			stdout:  "u 1\n",
		},
	})
	runSoundCases(t, []soundCase{
		{
			name: "a new value",
			uses: uses,
			program: decls + `fn main() {
  add(&mut ["a {1}", "b {2}"], 1)
  io::print("ok")
}
`,
			stdout: "ok\n",
		},
		{
			name: "a copy of the value a handle lends",
			uses: uses,
			program: decls + `fn main() {
  let h = c::handle<[Str]>(["a {1}", "b {2}"])
  mut xs = h.value().copy()
  add(&mut xs, 1)
  io::print("{h.value().size()} {xs.size()} {h.value()[0]}")
  h.delete()
}
`,
			stdout: "2 43 a 1\n",
		},
		{
			name: "a borrow that only reads",
			uses: uses,
			program: decls + `fn count(xs: &[Str]) Int {
  xs.size()
}

fn main() {
  let h = c::handle<[Str]>(["a {1}", "b {2}"])
  let xs = ["c {1}"]
  let m: [Str]? = Maybe::new()
  io::print("{count(&h.value())} {count(&m.or(xs))}")
  h.delete()
}
`,
			stdout: "2 1\n",
		},
	})
}
