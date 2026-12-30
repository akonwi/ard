package gotarget

import (
	"strings"
	"testing"
)

// truncate's size may be left out, and is then 0: truncate() empties a list
// and keeps its storage. With a size it is what it was.
func TestGoTargetListTruncateWithoutASize(t *testing.T) {
	runGoParityCases(t, []goParityCase{
		{
			name: "truncate with no size empties the list",
			input: `
				fn main() [Int] {
					let xs = &mut [10, 20, 30]
					xs.truncate()
					xs.push(40)
					xs.*
				}
			`,
		},
		{
			name: "truncate with a size still clamps it",
			input: `
				fn main() [Int] {
					let xs = &mut [10, 20, 30, 40]
					xs.truncate(to: 99)
					xs.truncate(to: 3)
					xs.truncate(-1)
					xs.push(1)
					xs.truncate(to: 0)
					xs.push(2)
					xs.*
				}
			`,
		},
		{
			name: "a size that may be absent is 0 when it is",
			input: `
				fn size(n: Int?) Int? {
					n
				}
				fn main() [Int] {
					let xs = &mut [10, 20, 30, 40]
					xs.truncate(to: size(Maybe::new(2)))
					let first = xs.size()
					xs.truncate(to: size(Maybe::new()))
					[first, xs.size()]
				}
			`,
		},
	})
}

func TestGoTargetListTruncateWithoutASizeKeepsCapacity(t *testing.T) {
	source := generatedReadBeforeCallSource(t, `use go:fmt

fn main() {
  let items = &mut List::new<Str>(cap: 8)
  items.push("a")
  items.push("b")
  items.truncate()
  items.push("c")
  fmt::Println(items.size())
}
`)
	body := generatedFunctionBody(t, source, "Main")
	if !strings.Contains(body, "clear(") {
		t.Fatalf("expected truncate to clear the dropped items:\n%s", body)
	}
	if strings.Count(body, "make(") != 1 {
		t.Fatalf("expected only the list's own make, so truncate keeps its storage:\n%s", body)
	}
	for _, boxed := range []string{"ard.Some", "ValueOrZero"} {
		if strings.Contains(body, boxed) {
			t.Fatalf("truncate() should pass a plain 0, not %s:\n%s", boxed, body)
		}
	}
}
