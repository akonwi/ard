package ownership

import (
	"strings"
	"testing"
)

// `&mut` of a value with no storage of its own, an empty Maybe or a
// literal, is a cell the statement owns outright: nothing else frees what
// the cell holds. At 80d25882 it was refused as `&mut` of a value the
// statement does not own, for a Maybe of a type that owns storage, though
// `&mut Maybe::new<Int>()` and `&mut Maybe::new(Note{..})` were accepted.
// A value another owner holds on some path stays refused.
func TestWritableCellsOfValuesWithNoStorage(t *testing.T) {
	const decl = `struct Note {
  title: Str,
}

fn put(m: &mut Note?) {
  m.* = Maybe::new(Note{title: "p"})
}

fn restr(s: &mut Str) {
  s.* = "r"
}

fn add(xs: &mut [Str]) {
  xs.push("p")
}
`
	offset := strings.Count(decl, "\n")
	const notOwned = "`&mut` of a value this statement does not own cannot be written through"
	tests := []struct {
		name, body string
		want       string
		lent       bool
	}{
		{name: "an empty Maybe, bound", body: `fn main() {
  let c: &mut Note? = &mut Maybe::new<Note>()
  c.* = Maybe::new(Note{title: "x"})
}`},
		{name: "an empty Maybe, given to a call", body: `fn main() {
  put(&mut Maybe::new<Note>())
}`, lent: true},
		{name: "a literal, given to a call", body: `fn main() {
  restr(&mut "lit")
}`, lent: true},
		{name: "an empty Maybe in a block", body: `fn main() {
  put(&mut { Maybe::new<Note>() })
}`, lent: true},
		{name: "a binding's value in a block", body: `fn main() {
  let xs = ["x"]
  add(&mut { xs })
}`, want: "3: " + notOwned},
		{name: "an empty Maybe or a binding's value", body: `fn main() {
  let m = Maybe::new(Note{title: "m"})
  let c = m.is_some()
  put(&mut (match c {
    true => Maybe::new<Note>(),
    false => m,
  }))
}`, want: "4: " + notOwned},
		{name: "a binding's value as an empty Maybe's default", body: `fn main() {
  let xs = ["x"]
  add(&mut Maybe::new<[Str]>().or(xs))
}`, want: "3: " + notOwned},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := moveLines(shiftLines(Check(lowerForTest(t, decl+tt.body), Options{}), offset))
			if tt.want == "" && len(got) > 0 || tt.want != "" && (len(got) == 0 || got[0] != tt.want) {
				t.Fatalf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(got, "\n  "), tt.want)
			}
			if !tt.lent {
				return
			}
			// What a call writes through the pointer is freed with the
			// statement's temporaries; the verifier finds it is not.
			skipLentStatic = true
			defer func() { skipLentStatic = false }()
			internal := false
			for _, d := range Check(lowerForTest(t, decl+tt.body), Options{}) {
				internal = internal || d.Internal && strings.Contains(d.Message, "a pointer lent for writing")
			}
			if !internal {
				t.Fatalf("with the rule off, want an internal error")
			}
		})
	}
}
