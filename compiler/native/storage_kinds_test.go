package native

import "testing"

// Each kind of expression a value may come from is placed by where its
// value lies (ownership.storageOf), and a name for a part of one that is
// gone when its statement ends takes the part. The value a c::Handle lends
// is gone so (ADR 0137): at 647b17ec a name for an element of it read
// freed memory once the handle was deleted, and from c7fee347 to c6dd7c1f
// the verifier stopped each as an internal error. The value an `Any` made
// for the statement holds is part of it: at 647b17ec a name for an element
// of it read freed memory, and from c7fee347 the verifier stopped it.
// (Embedded text bound to a name, the program's own bytes as a literal's
// are, an internal error from 166d3cf1, is in native/testdata/embed.)
func TestValuesByWhereTheyLie(t *testing.T) {
	const decls = `struct W {
  xs: [Str],
}

fn mkany() Any {
  ["u {1}", "u2"]
}

fn churn() Int {
  let xs = ["x {3}", "y {4}", "w {5}", "v {6}"]
  xs.size()
}

`
	tests := []struct{ name, body, want string }{
		{"an element of a handle's value", `let names = c::handle<[Str]>(["a {1}", "b {2}"])
  let a = names.value()[0]
  names.delete()
  let n = churn()
  io::print(a)`, ""},
		{"an element of a slice of a handle's value", `let names = c::handle<[Str]>(["a {1}", "b {2}"])
  let a = names.value().slice().expect("s")[0]
  names.delete()
  let n = churn()
  io::print(a)`, ""},
		{"an element of a field of a handle's value", `let hw = c::handle<W>(W{xs: ["a {1}"]})
  let a = hw.value().xs[0]
  hw.delete()
  let n = churn()
  io::print(a)`, ""},
		{"a slice of a handle's value, kept", `let names = c::handle<[Str]>(["a {1}", "b {2}"])
  let v = names.value().slice().expect("s")
  io::print(v[0])
  names.delete()`, "`v` is a slice of the value a `c::Handle` lends only until the statement ends"},
		{"an element of what an Any made for the statement holds", `let a = unsafe::cast<[Str]>(mkany()).expect("c")[0]
  let n = churn()
  io::print(a)`, ""},
	}
	for _, tt := range tests {
		program := "use ard/c\nuse ard/unsafe\n" + soundnessPrelude + decls + "fn main() {\n  " + tt.body + "\n}\n"
		want := tt.want
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if want == "" {
				checkBuildsAndSound(t, program, 0)
				return
			}
			checkBuildsUnlessRefusedFor(t, program, want)
		})
	}
}
