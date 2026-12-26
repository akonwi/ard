# 0104: Let a loop take the items it walks

## Status

Proposed

## Context

With the collector off (ADR 0090) a `for` loop lends each item to its
body. The body can read an item and cannot keep it: moving the loop's
variable is an error, and so is moving a list out of a field. A function
that takes a tree and hands back a changed one therefore had to copy every
node it could have reused. The Markdown parser written to try the native
target needed a helper that copied a node without its children for exactly
this, and its strings with it.

Taking the last item with `pop` (ADR 0102) is the only way to get an item
out of a list, and it yields them in reverse.

## Decision

### `for own item in list`

`own` before a loop's variable marks a loop that takes what it walks. Each
item is bound as a value the body owns: it can be passed with `move`,
stored, or left, and an item that is left is freed when the loop moves on.
`for own item, i in list` binds the index as well, and `for own key, value
in map` takes each key and value of a map.

`own` is the word a parameter uses to say the same thing, in the same
position, before the name. It stays an ordinary identifier: `for own in
list` is a loop whose variable is called `own`.

Only a list or a map can be taken. `own` on a loop over a string or a
range is an error.

### What happens to the collection

- A binding is moved, by the rules for any move. It cannot be used after
  the loop, and a parameter has to be `own`.
- A collection that is a field, or what a reference points at, is taken
  out, and an empty collection is left in its place. Nothing is moved out
  of the value it was part of, which stays whole. That value has to be
  writable: a `mut` binding, the receiver of a `fn mut` method, or what a
  `&mut` reference points at.
- A collection made where the loop is written is the loop's.

Leaving an empty collection is what lets a loop take a field at all. A
move out of a field would leave the value it belonged to half there, which
the rules do not allow anywhere else, and would not allow a method to
empty a list its receiver holds.

Leaving the loop early, by `break` or by returning, frees the items the
loop did not reach.

### With the collector on, and on the Go target

The marker changes nothing about what a program may do: no binding is
moved, and `move` is not needed in the body. One thing is the same
everywhere, because a program could tell the difference: a field, or a
collection behind a reference, is left empty.

## Implementation

The checker accepts the loop and, where the collection is part of another
value, checks that the place is writable and records the assignment that
empties it.

AIR lowers the loop to the statements an ordinary loop is made of, with a
`Take` mark on the ones that take: the binding of the collection, the
assignment that empties the place it came from, the binding of each item,
and a loop over a map. A target that collects its values runs them as they
stand. The ownership check reads the mark to treat the collection and each
item as owned. The native target, when it frees values, leaves each place
in the list or map empty as the item is taken, so that what is left of the
collection is freed without it.

## Consequences

- A tree can be rebuilt from its own nodes. The Markdown project's helper
  that copied a node is gone.
- A method can empty a collection it holds, in order, without copying.
- The items of a list held by a module-level binding cannot be taken.
- The loop's variable is not assignable, as in any loop. A body that
  changes an item binds it with `mut` first.

## Related

- ADR 0090: Adopt single-owner values for native programs without a collector
- ADR 0102: Let lists shrink and take many items at once
