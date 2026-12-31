package ownership

import (
	"strings"
	"testing"
)

// `&` of a value bound to a name puts the value in a cell the name owns
// (Boxes), which is freed with the value in it. At 2f96ab4f `&` of a value
// another owner holds was accepted there, as it is within the statement,
// and the value was freed twice: by the cell and by its owner.
func TestKeptCellsHoldValuesTheStatementOwns(t *testing.T) {
	const decl = `use ard/c
use ard/unsafe

fn mk() [Str] {
  ["n {1}"]
}

fn mkany() Any {
  ["a {1}"]
}

fn show(p: &[Str]) Int {
  p.size()
}

fn id(p: &[Str]) &[Str] {
  p
}
`
	offset := strings.Count(decl, "\n")
	const notOwned = "`&` of a value this statement does not own cannot be kept past the statement"
	refused := []struct {
		name, body, want string
	}{
		{"a binding through or", `fn main() {
  let xs = ["x {1}"]
  let m: [Str]? = Maybe::new()
  let p = &m.or(xs)
  show(p)
}`, "4: " + notOwned},
		{"a binding as the default of an empty Maybe", `fn main() {
  let xs = ["x {1}"]
  let p = &Maybe::new<[Str]>().or(xs)
  show(p)
}`, "3: " + notOwned},
		{"a block's binding", `fn main() {
  let xs = ["x {1}"]
  mut p = &{ xs }
  show(p)
}`, "3: " + notOwned},
		{"a binding on one path", `fn main() {
  let xs = ["x {1}"]
  let cond = xs.size() > 0
  let p = &(match cond {
    true => xs,
    false => mk(),
  })
  show(p)
}`, "4: " + notOwned},
		{"a pattern's name", `fn main() {
  let m: [Str]? = Maybe::new(["x {1}"])
  let p = &(match m {
    v => v,
    _ => mk(),
  })
  show(p)
}`, "3: " + notOwned},
		{"what an Any holds", `fn main() {
  let a: Any = mkany()
  let p = &unsafe::cast<[Str]>(a).expect("c")
  show(p)
}`, "3: " + notOwned},
		{"captured", `fn main() {
  let xs = ["x {1}"]
  let m: [Str]? = Maybe::new()
  let p = &m.or(xs)
  let f = fn() Int {
    show(p)
  }
  f()
}`, "4: " + notOwned},
		{"the value a handle lends", `fn main() {
  let h = c::handle<[Str]>(["h {1}"])
  let p = &h.value()
  show(p)
  h.delete()
}`, "3: `&` of the value a `c::Handle` lends cannot be kept past the statement"},
	}
	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			found := Check(lowerForTest(t, decl+tt.body), Options{})
			got := moveLines(shiftLines(found, offset))
			if len(got) == 0 || got[0] != tt.want {
				t.Fatalf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(got, "\n  "), tt.want)
			}
			// The verifier finds the cell freed with a value it does
			// not own on its own.
			skipKeptCellRule = true
			defer func() { skipKeptCellRule = false }()
			found = Check(lowerForTest(t, decl+tt.body), Options{})
			internal := false
			for _, d := range found {
				internal = internal || d.Internal && strings.Contains(d.Message, "disagrees with itself")
			}
			if !internal {
				t.Fatalf("with the rule off, diagnostics %v, want an internal error", found)
			}
		})
	}
	accepted := []struct {
		name, body string
	}{
		{"a new value", `fn main() {
  let p = &mk()
  show(p)
}`},
		{"a new value through or", `fn main() {
  let p = &Maybe::new(mk()).or(mk())
  show(p)
}`},
		{"a literal", `fn main() {
  let p = &"lit"
  p.size()
}`},
		{"an empty Maybe", `fn main() {
  let p = &Maybe::new<[Str]>()
  p.*.is_some()
}`},
		{"a binding read within the statement", `fn main() {
  let xs = ["x {1}"]
  let m: [Str]? = Maybe::new()
  show(&m.or(xs))
  show(&{ xs })
}`},
		{"the value a handle lends, read within the statement", `fn main() {
  let h = c::handle<[Str]>(["h {1}"])
  show(&h.value())
  h.delete()
}`},
		{"a name for the value first", `fn main() {
  let xs = ["x {1}"]
  let m: [Str]? = Maybe::new()
  let v = m.or(xs)
  let p = &v
  show(p)
}`},
	}
	for _, tt := range accepted {
		t.Run(tt.name, func(t *testing.T) {
			if found := Check(lowerForTest(t, decl+tt.body), Options{}); len(found) > 0 {
				t.Fatalf("diagnostics:\n  %s", strings.Join(moveLines(shiftLines(found, offset)), "\n  "))
			}
		})
	}
	// Within the statement the pointer is to a copy nothing frees; one the
	// call hands back and the caller keeps is to a value gone after it.
	found := Check(lowerForTest(t, decl+`fn main() {
  let xs = ["x {1}"]
  let m: [Str]? = Maybe::new()
  let k = id(&m.or(xs))
  show(k)
}`), Options{})
	got := moveLines(shiftLines(found, offset))
	if want := "4: the call returns a borrow, and one of its arguments is a value that is gone after this statement [4: `k` still borrows it here]"; len(got) == 0 || got[0] != want {
		t.Fatalf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(got, "\n  "), want)
	}
}

// shiftLines counts the lines of diagnostics from after the first offset.
func shiftLines(diagnostics []Diagnostic, offset int) []Diagnostic {
	for i := range diagnostics {
		diagnostics[i].Pos.Line -= int32(offset)
		if diagnostics[i].Related.Line > 0 {
			diagnostics[i].Related.Line -= int32(offset)
		}
	}
	return diagnostics
}
