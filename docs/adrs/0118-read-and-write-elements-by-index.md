# 0118: Read and write elements by index

## Status

Accepted

## Context

A list's element was read with `xs.at(i)`, which gives a `Maybe`. Almost
every call opened the `Maybe` straight away. Counted across Akonwi's Ard
projects: cooper calls `.at(i).expect(...)` 292 times and `.at(i).or(...)`
52 times, out of 376 calls of `at`; the native tools and the Markdown
parser use `.at(i).or(0)` for nearly all of theirs. `expect` there means "this
index is in range, stop if not". `or(0)` is worse: an index out of range
reads as 0 and the program goes on.

An element was written with `xs.set(i, v)`, which gives `false` when there
is no element there. A fixed-size array had no way to be written at all,
though ADR 0047 lists indexing and assignment through an index among its
operations.

The languages Ard draws on:

- Go: `xs[i]`, which stops the program when `i` is out of range. A slice
  has no form that gives an "ok" instead.
- Rust: `xs[i]` panics; `xs.get(i)` gives an `Option`.
- Zig: `xs[i]`, checked in its safe build modes and not checked in
  `ReleaseFast`.
- Odin: `xs[i]`, checked; `#no_bounds_check` turns checks off for a block.

All four read and write an element with `xs[i]` and stop the program when
the index is out of range.

Measured on SHA-256 of 64 MB, written once in C with 32-bit words: checking
each index cost about 7%. The rest of what made the native tool slower than
C was its 64-bit words masked to 32 bits, and a module-level `let` read from
memory at each use, not the checks.

## Decision

`xs[i]` is the element at index `i` of a list, a `Slice` or a fixed-size
array, including a Go slice or array. The program stops when there is no
element there, with the message `index out of range [i] with length n` on
every target.

`xs[i] = value` writes the element at `i`, and stops the program in the
same way. A list or a slice is written where `set` may write it: through a
`&mut` pointer, or through a `mut` binding when the collector is off
(ADR 0095). An array holds its elements in place, so it is written where a
field may be: in a `mut` binding, a field of a writable place, or through a
`&mut` pointer. A copy of the array does not change. `xs[i] =+ v` and
`xs[i] =- v` are written as they are for a binding or a field.

The `[` touches what it indexes. `xs [i]` and a list at the start of the
next line are not an index.

`at` and `set` stay, for when an index may be out of range and the program
should go on.

There is no index on `Str`, where `at` gives a character and an index into
the bytes would read as one. There is none on a map, which keeps `get` and
`set` (ADR 0031). There is no form without the check.

An element is a place, as a field is: what can be written into a field of
`xs` can be written into `xs[i]`. So `grid[i][j] = v`, `points[i].x = v`,
`points[i].shift()` (a method that changes its receiver) and
`grid[i].push(v)` change the element where it is held, when `grid` or
`points` is behind a `&mut` pointer, or is an array in a writable place.

`&mut xs[i]` and `&xs[i]` point at the element where it is held, as
`&mut s.field` points at the field. They are allowed where a pointer to a
field of `xs` would be. As in Go, a list that grows past its room moves
its elements to new storage, and a pointer taken before then keeps
pointing at the old storage, which the collector keeps for as long as the
pointer lives. With the collector off, the ownership rules treat a pointer
to an element as a borrow of the whole list, so the list cannot be changed
while the pointer is in use.

## Implementation

The parser reads `IndexAccess`. The checker makes a `ListMethod` of two
kinds with no method name, `ListIndex` and `ListStore`. A read lowers to the
AIR's `ExprListAt`, which every target already compiled with the check. A
write lowers to a new `ExprListStore`. On Go it is Go's own element
assignment; native and the interpreter check the index and then store.
Under the ownership rules (ADR 0095) a read borrows the element and a write
stores the value it is given, as `set` does.

An element is a place to the checker's rules for writing and for pointers,
to native and the interpreter, which find its address, and to Go, whose
`xs[i]` is one. The ownership rules borrow the collection that holds it.

The interpreter now copies a fixed-size array's elements when it copies the
array. Until arrays could be written, sharing them was not visible.

## Consequences

- `xs.at(i).expect("...")` and `xs.at(i).or(0)` become `xs[i]` where the
  index is known to be in range.
- On the Go target a read is Go's `xs[i]`, with no `Maybe` made and opened.
- An array can be used as a buffer that changes, such as the state of a
  hash.
- A diagnostic, `not_indexable`, reports an index on anything else, and
  points a string to `at` and a map to `get` and `set`.

## Related

- ADR 0031: Go backend lowering contract
- ADR 0047: Add fixed-size array types
- ADR 0058: Represent list slices as fixed-length shared views
- ADR 0095: Adopt single-owner values for native programs without a collector
