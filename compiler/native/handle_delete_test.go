package native

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// handleKinds are c::Handle values of each storage class: what owns
// nothing, what owns storage of its own, and what owns some in a part.
var handleKinds = []struct {
	name, typ, make, show string
	// want is what show prints for the value made when i is 19.
	want string
	decl string
}{
	{name: "Int", want: "19", typ: "Int", make: "i", show: `"{v}"`},
	{name: "Bool", want: "true", typ: "Bool", make: "i > 3", show: `"{v}"`},
	{name: "Float64", want: "2.5", typ: "Float64", make: "2.5", show: `"{v}"`},
	{name: "a struct of scalars", want: "21", typ: "P", make: "P{x: i, y: 2}", show: `"{v.x + v.y}"`, decl: "struct P {\n  x: Int,\n  y: Int,\n}\n\n"},
	{name: "a Maybe of a scalar", want: "19", typ: "Int?", make: "Maybe::new(i)", show: `"{v.or(0)}"`},
	{name: "an empty Maybe", want: "0", typ: "Int?", make: "Maybe::new()", show: `"{v.or(0)}"`},
	{name: "a function without captures", want: "1", typ: "fn() Int", make: "fn() Int { 1 }", show: `"{v()}"`},
	{name: "Str", want: "s 19", typ: "Str", make: `"s {i}"`, show: "v"},
	{name: "a list of Str", want: "a 19", typ: "[Str]", make: `["a {i}", "b"]`, show: "v[0]"},
	{name: "a list of Int", want: "19", typ: "[Int]", make: "[i, 2]", show: `"{v[0]}"`},
	{name: "a map", want: "1", typ: "[Str: Int]", make: `["k {i}": i]`, show: `"{v.size()}"`},
	{name: "a struct with a Str", want: "n 19", typ: "N", make: `N{s: "n {i}", x: i}`, show: "v.s", decl: "struct N {\n  s: Str,\n  x: Int,\n}\n\n"},
	{name: "a Maybe of a Str", want: "m 19", typ: "Str?", make: `Maybe::new("m {i}")`, show: `v.or("none")`},
	{name: "a function with captures", want: "f 19", typ: "fn() Str", make: `mkf(i)`, show: "v()", decl: "fn mkf(i: Int) fn() Str {\n  let s = \"f {i}\"\n  fn() Str { s }\n}\n\n"},
}

// Deleting a c::Handle frees the box its value is kept in, whether or not
// the value owns storage of its own. At f530ad7b the runtime freed the box
// only for a value with a drop, so every handle of a scalar, a struct of
// scalars or a Maybe of one leaked its box.
func TestDeletedHandlesFreeTheirValue(t *testing.T) {
	var cases []soundCase
	for _, k := range handleKinds {
		show := "fn show(v: " + k.typ + ") Str {\n  " + k.show + "\n}\n\n"
		// A delete in the statement the value is lent to waits for the
		// statement to end.
		// The delete is a closure's: a parameter cannot be annotated
		// c::Handle<P> for a struct or Maybe P (a checker limitation unrelated to ownership).
		lent := "fn shown(v: " + k.typ + ", n: Int) Str {\n  " + k.show + "\n}\n\n"
		cases = append(cases,
			soundCase{
				name: k.name + ", deleted",
				uses: "use ard/c\n",
				program: k.decl + show + `fn main() {
  mut out = ""
  for i in 0..19 {
    let h = c::handle<` + k.typ + ">(" + k.make + `)
    out = show(h.value())
    h.delete()
  }
  io::print(out)
}
`,
				stdout: k.want + "\n",
			},
			soundCase{
				name: k.name + ", deleted while lent",
				uses: "use ard/c\n",
				program: k.decl + lent + `fn main() {
  mut out = ""
  for i in 0..19 {
    let h = c::handle<` + k.typ + ">(" + k.make + `)
    let gone = fn() Int {
      h.delete()
      0
    }
    out = shown(h.value(), gone())
  }
  io::print(out)
}
`,
				stdout: k.want + "\n",
			},
		)
	}
	runSoundCases(t, cases)
}

// A handle deleted twice, or used after it is deleted, panics, and frees
// nothing a second time.
func TestHandlesDeletedTwicePanic(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	for _, k := range handleKinds {
		for _, misuse := range []struct{ name, code, message string }{
			{"deleted twice", "h.delete()\n  h.delete()", "ard/c: delete of a deleted or invalid c::Handle"},
			{"used after it is deleted", "h.delete()\n  io::print(show(h.value()))", "ard/c: use of a deleted or invalid c::Handle"},
		} {
			source := "use ard/c\n" + soundnessPrelude + k.decl + "fn show(v: " + k.typ + ") Str {\n  " + k.show + "\n}\n\n" +
				"fn main() {\n  let i = 1\n  let h = c::handle<" + k.typ + ">(" + k.make + ")\n  " + misuse.code + "\n}\n"
			for _, debug := range []bool{true, false} {
				mode := "release"
				if debug {
					mode = "debug"
				}
				t.Run(k.name+", "+misuse.name+"/"+mode, func(t *testing.T) {
					t.Parallel()
					binary := filepath.Join(t.TempDir(), "program")
					buildWithoutCollector(t, source, BuildOptions{Output: binary, Debug: debug})
					cmd := exec.Command(binary)
					var errs bytes.Buffer
					cmd.Stderr = &errs
					if err := cmd.Run(); err == nil {
						t.Fatalf("ran to the end, want a panic")
					}
					if !strings.Contains(errs.String(), misuse.message) {
						t.Fatalf("stderr = %q, want %q", errs.String(), misuse.message)
					}
				})
			}
		}
	}
}
