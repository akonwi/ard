package ownership

import (
	"strings"
	"testing"
)

// A name bound to what `at` or `get` returns would keep a Maybe of an
// element, which still belongs to the collection: nothing is moved, and a
// name for a Maybe cannot read the element in place as `let row = rows[0]`
// does. At 2f96ab4f the refusal said the element "cannot be moved out",
// with help to copy it, as if the program moved it.
func TestNamedLookupsSayWhatTheNameWouldKeep(t *testing.T) {
	tests := []struct {
		name, body string
		want, help string
	}{
		{"at, bound", `fn main() {
  let rows = [[1, 2], [3]]
  let first = rows.at(0)
  match first {
    row => row.size(),
    _ => 0,
  }
}`, "3: `first` would keep an element of `rows`: a name for what `at` returns cannot read the element in place",
			"match on `rows.at(..)` where it is read, write `rows[..]` when the index is known to be in range, or bind `rows.at(..).copy()`"},
		{"get, bound", `fn main() {
  let m = ["a": [1]]
  let found = m.get("a")
  found.is_some()
}`, "3: `found` would keep an element of `m`: a name for what `get` returns cannot read the element in place",
			"match on `m.get(..)` where it is read, or bind `m.get(..).copy()`"},
		{"at, assigned", `fn main() {
  let rows = [[1, 2], [3]]
  mut first: [Int]? = Maybe::new()
  first = rows.at(1)
  first.is_some()
}`, "4: `first` would keep an element of `rows`: a name for what `at` returns cannot read the element in place",
			"match on `rows.at(..)` where it is read, write `rows[..]` when the index is known to be in range, or bind `rows.at(..).copy()`"},
		{"at, unwrapped and bound", `fn main() {
  let rows = [[1], [2]]
  let first = rows.at(0).or([])
  first.size()
}`, "3: an element cannot be moved out of the collection it is read from", "write `.copy()` on the element"},
		{"matched where it is read", `fn main() {
  let rows = [[1, 2], [3]]
  match rows.at(0) {
    row => row.size(),
    _ => 0,
  }
}`, "", ""},
		{"a copy, bound", `fn main() {
  let rows = [[1, 2], [3]]
  let first = rows.at(0).copy()
  first.is_some()
}`, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			found := Check(lowerForTest(t, tt.body), Options{})
			got := moveLines(found)
			if tt.want == "" {
				if len(got) > 0 {
					t.Fatalf("diagnostics:\n  %s", strings.Join(got, "\n  "))
				}
				return
			}
			if len(got) == 0 || got[0] != tt.want {
				t.Fatalf("diagnostics:\n  %s\nwant first:\n  %s", strings.Join(got, "\n  "), tt.want)
			}
			if found[0].Help != tt.help {
				t.Errorf("help = %q, want %q", found[0].Help, tt.help)
			}
		})
	}
}
