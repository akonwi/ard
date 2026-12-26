package checker

import (
	"strings"
	"testing"

	"github.com/akonwi/ard/compiler/parse"
)

// `for own item in list` takes the list it walks. A list or a map can be
// taken. One that is part of another value is taken out of it, which leaves
// an empty one behind, so that value has to be one the function may change.
func TestLoopsThatTakeItems(t *testing.T) {
	const helpers = `struct Node {
  name: Str,
  children: [Node],
  tags: [Str: Int],
}

fn make() [Node] {
  []
}
`
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "a list in a binding", body: "fn main() {\n  let nodes = make()\n  for own node in nodes {\n    node.name\n  }\n}"},
		{name: "a list with its index", body: "fn main() {\n  let nodes = make()\n  for own node, i in nodes {\n    i + node.children.size()\n  }\n}"},
		{name: "a new list", body: "fn main() {\n  for own node in make() {\n    node.name\n  }\n}"},
		{name: "a map", body: "fn main() {\n  let tags: [Str: Int] = [:]\n  for own name, count in tags {\n    count + name.size()\n  }\n}"},
		{name: "a field of a binding that can change", body: "fn main(own node: Node) {\n  mut changed = node\n  for own child in changed.children {\n    child.name\n  }\n}"},
		{name: "a map in a field", body: "fn main(own node: Node) {\n  mut changed = node\n  for own name, count in changed.tags {\n    count + name.size()\n  }\n}"},
		{name: "a field behind a reference that can change", body: "fn main(node: &mut Node) {\n  for own child in node.children {\n    child.name\n  }\n}"},
		{name: "a list behind a reference that can change", body: "fn main(nodes: &mut [Node]) {\n  for own node in nodes {\n    node.name\n  }\n}"},
		{name: "a list read through a reference", body: "fn main() {\n  let nodes: &mut [Node] = &mut []\n  for own node in nodes.* {\n    node.name\n  }\n}"},
		{
			name: "a field of a binding that cannot change",
			body: "fn main(own node: Node) {\n  for own child in node.children {\n    child.name\n  }\n}",
			want: "cannot take",
		},
		{
			name: "a list behind a reference that cannot change",
			body: "fn main(nodes: &[Node]) {\n  for own node in nodes {\n    node.name\n  }\n}",
			want: "cannot take",
		},
		{name: "a string has no items to take", body: "fn main() {\n  for own c in \"text\" {\n    c\n  }\n}", want: "only a list or a map"},
		{name: "the cursor is still not assignable", body: "fn main() {\n  for own node in make() {\n    node.name = \"x\"\n  }\n}", want: "not a writable place"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parse.Parse([]byte(helpers+"\n"+tt.body+"\n"), "test.ard")
			if len(result.Errors) > 0 {
				t.Fatalf("parse errors: %v", result.Errors)
			}
			c := New("test.ard", result.Program, nil, CheckOptions{})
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

func TestARangeHasNoItemsToTake(t *testing.T) {
	result := parse.Parse([]byte("fn main() {\n  for own i in 1..3 {\n    i\n  }\n}\n"), "test.ard")
	if len(result.Errors) == 0 || !strings.Contains(result.Errors[0].Message, "no items to take") {
		t.Fatalf("parse errors = %v, want one about a range", result.Errors)
	}
}
