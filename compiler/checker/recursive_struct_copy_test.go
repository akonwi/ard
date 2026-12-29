package checker_test

import "testing"

// A struct whose function-typed field refers back to the struct is copied
// for each struct literal when the checker treats it as generic. Copying the
// function used to start over with no struct marked as copied, so it recursed
// until the stack overflowed instead of reporting the struct's errors.
func TestSelfReferencingFunctionFieldInGenericStruct(t *testing.T) {
	t.Run("unresolved field type", func(t *testing.T) {
		// An unresolved type leaves a type variable behind, which makes the
		// struct generic, as a failed import does for a dependency's types.
		wantError(t, checkSource(t, `
struct Node {
  id: Int,
  on_tap: fn(Node),
  extra: missing::Thing,
}

fn main() {
  let n = Node{id: 1, on_tap: fn(x: Node) {}, extra: 1}
}
`), "missing")
	})

	t.Run("undeclared generic in a parameter", func(t *testing.T) {
		wantError(t, checkSource(t, `
struct Node {
  value: $T,
  on_tap: fn(Node),
}

fn main() {
  let n = Node{value: 1, on_tap: fn(x: Node) {}}
}
`), "Generic type Node requires type arguments")
	})

	t.Run("undeclared generic in a return", func(t *testing.T) {
		wantError(t, checkSource(t, `
struct Node {
  value: $T,
  next: fn() Node,
}

fn main() {
  let n = Node{value: 1, next: fn() Node { panic("unreachable") }}
}
`), "Generic type Node requires type arguments")
	})

	t.Run("declared generic", func(t *testing.T) {
		wantClean(t, checkSource(t, `
struct Node<$T> {
  value: $T,
  on_tap: fn(Node<$T>),
}

fn main() {
  let n = Node{value: 1, on_tap: fn(x: Node<Int>) {}}
}
`))
	})
}
