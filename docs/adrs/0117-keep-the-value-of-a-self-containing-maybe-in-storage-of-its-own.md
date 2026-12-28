# 0117: Keep the value of a self-containing Maybe in storage of its own

## Status

Accepted

## Context

ADR 0020 lets a type contain itself through a nullable, a list, a map, a
reference, a trait or a function:

```ard
struct Node {
  value: Int,
  next: Node?,
}
```

The Go target gives such a `Maybe` a pointer. The native target lays a
`Maybe<T>` out as a flag followed by a `T` in place, so `Node` would have
held a `Node` and had no size. It refused the type: "recursive structs are
not supported yet". Lists, maps, references, traits and functions are
addresses already, so only the nullable was missing.

A linked list, a tree and an expression that holds expressions are all
written this way, so a program that used one could not be built for the
native target.

## Decision

A `Maybe<T>` whose `T` contains that `Maybe` by value, directly or through
structs, unions, tuples, results, fixed arrays and other nullables, is laid
out as a flag and the address of a `T`. Every other `Maybe` is unchanged.
`air.MaybeHoldsItself` decides which is which, for the native target and
for the ownership check alike.

Only the layout changes. A program reads and writes such a `Maybe` as any
other.

### With the collector

The value goes to storage made for it when the `Maybe` is made, and that
storage is not written again. Copies of the `Maybe` share it, so binding or
passing a list of a thousand nodes copies one node. A copy that has to be
its own, because the type also holds a list or a map, gets storage of its
own as that list does.

### Without the collector

The `Maybe` owns the storage, and so a type that contains itself owns
storage. It moves when it is bound, stored or returned, as a list does, and
`.copy()` copies the whole chain. Before this the ownership check took such
a struct, when it held nothing else that owned storage, for one that is
copied wherever it goes.

The storage is freed with the `Maybe`. Two cases need more than that:

- **A `Maybe` taken apart.** `expect`, `or`, `try` and `match` move the
  value out of a `Maybe` that nothing else holds. The value has a new owner
  and the storage has none, so it is freed there. The ownership plan
  records these in `Unwrapped`, beside the `Matched` it already had.
- **A `Maybe` around a value kept elsewhere.** `Maybe::new(x)` where `x` is
  only read, and `at` and `get`, which hand out an element where the
  collection holds it, make a `Maybe` that owns nothing. Storage made for it
  would never be freed. It refers to a copy of the value on the stack of the
  call instead, as a trait value made from a borrowed value does. The
  ownership rules already keep such a `Maybe` from being stored, returned or
  captured by anything that outlives the call. The plan's `Owning` says
  which `Maybe::new` owns.

### Laying the types out

A type is referred to before it is complete by whatever its own `Maybe`
keeps: the `(Int, Chain)` of `rest: (Int, Chain)?` is made while `Chain` is.
The types are therefore put in order once they are all made, each after the
types it holds in place, which is the order C needs. A type that holds
itself in place is found there; the checker refuses one first.

## Consequences

- Linked lists, trees, unions that hold themselves, types that hold each
  other, and generic ones (`Link<$T>`) build and run on the native target,
  with the same output as the Go target.
- Reading through such a `Maybe` follows one more address than reading
  through another `Maybe` does.
- Without the collector a recursive type is a value that moves. A program
  that bound one twice and used both now has to write `.copy()`.
- A node deep in a structure cannot be written in place: `match` binds the
  value of a `Maybe`, not its place, and a field cannot be moved out of a
  binding. Building a list by putting a node in front of it works, and so
  does replacing a whole field. Taking the value out of a `Maybe` field and
  leaving it empty, and a pointer to the value inside a `Maybe`, are not in
  the language yet and are what in-place edits of a tree would need.
