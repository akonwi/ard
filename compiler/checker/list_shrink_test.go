package checker

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/parse"
)

// pop and append are methods of a list that change it.
func TestListShrinkMethods(t *testing.T) {
	tests := []struct {
		name        string
		source      string
		singleOwner bool
		want        string
	}{
		{
			name: "they are called on a list that can be changed",
			source: `fn main() Int {
  let items: &mut [Int] = &mut []
  items.append([1, 2, 3])
  items.append([4, 5], 1)
  items.append([6, 7], end: 1)
  let last: Int? = items.pop()
  items.truncate()
  items.reserve(16)
  let roomy: [Str] = List::new(cap: 4)
  items.size() + last.or(0) + roomy.size()
}`,
		},
		{
			name: "reserve needs a list that can be changed",
			source: `fn main() {
  let items = [1, 2]
  items.reserve(4)
}`,
			want: "not a writable pointer",
		},
		{
			name: "pop needs a list that can be changed",
			source: `fn main() Int {
  let items = [1, 2]
  items.pop().or(0)
}`,
			want: "not a writable pointer",
		},
		{
			name: "append takes a list of the same items",
			source: `fn main() {
  let items: &mut [Int] = &mut []
  items.append(["a"])
}`,
			want: "Str",
		},
		{
			name: "a slice has none of them",
			source: `fn main() {
  let items = [1, 2, 3]
  mut view = items.slice().expect("all")
  let writable = &mut view
  let _ = writable.pop()
}`,
			want: "pop",
		},
		{
			name: "with the collector, what is appended need not have a copy",
			source: `fn main() Int {
  let steps: &mut [fn(Int) Int] = &mut []
  let more: [fn(Int) Int] = [fn(n: Int) Int { n + 1 }]
  steps.append(more)
}`,
		},
		{
			name: "without the collector, what is appended is copied and has to have a copy",
			source: `fn main() Int {
  let steps: &mut [fn(Int) Int] = &mut []
  let more: [fn(Int) Int] = [fn(n: Int) Int { n + 1 }]
  steps.append(more)
}`,
			singleOwner: true,
			want:        "cannot be copied",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(tt.source), "test.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := New("test.ard", result.Program, nil, CheckOptions{SingleOwnerValues: tt.singleOwner})
			c.Check()
			diagnostics := c.Diagnostics()
			if tt.want == "" {
				if len(diagnostics) != 0 {
					t.Fatalf("unexpected diagnostics: %v", diagnostics)
				}
				return
			}
			found := false
			for _, d := range diagnostics {
				found = found || strings.Contains(d.Message, tt.want) || strings.Contains(d.String(), tt.want)
			}
			if !found {
				t.Fatalf("diagnostics = %v, want one mentioning %q", diagnostics, tt.want)
			}
		})
	}
}
