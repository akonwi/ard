# 0102: Let lists shrink and take many items at once

## Status

Proposed

## Context

A list could grow by one item with `push` and `prepend`, and never shrink.
Writing a Markdown parser on the native target showed what that costs:

- A stack needs a count kept beside the list, and a write that is a `set`
  below the count and a `push` at it.
- A buffer cannot be emptied to be filled again. A new list is made each
  time, and grows from nothing each time. `truncate()` answers this.
- Copying part of one list onto another is a `push` for each item. Most of
  what separated the parser's HTML writer from a C one was bytes appended
  one at a time.

## Decision

Lists have three more methods. Each changes the list, so each needs a
writable pointer, as `push` does (ADR 0073).

- `pop() T?` takes the last item off the list and returns it, or `none`
  for an empty list.
- `append(items: [T], start: Int?, end: Int?) Int` adds the items of
  another list, or those from `start` up to `end`, and returns the new
  size. A bound outside the other list is brought in to it, and a range
  that ends before it starts adds nothing. A list may be appended to
  itself.
- `reserve(count: Int)` makes room for at least `count` more items, so
  that adding them does not grow the list. A new list is made with room
  by `List::new(cap: n)`; `reserve` is for a list that already has items.

`append` brings bounds in where `slice` returns `none` for bounds that are
out of range, because `append` has no result to say so with and adding
nothing is a fair meaning for nothing to add.

A slice has none of the three: its length is fixed.

There is no `clear()`. Go's `clear` on a slice zeroes its items and keeps
its length, which is not emptying it, and the name would read as Go's to
anyone who knows it. `truncate()`, with its size left out, empties a list
and keeps its storage.

### Without the collector

In a program that gives every value one owner (ADR 0090):

- The item `pop` returns is the caller's.
- `truncate` frees the items it drops.
- `append` adds copies, since the other list keeps its items. A list of
  items that cannot be copied cannot be appended, which the checker
  reports, as it does for `.copy()`.

## Consequences

- There is no `insert` or `remove`. A stack and a reused buffer need
  neither of them.
- On the Go target these are Go's own slice operations, and a list that
  shares storage with another (ADR 0073) shares what `truncate` and `pop`
  do to that storage.

## Related

- ADR 0073: Adopt explicit pointer types
- ADR 0090: Adopt single-owner values for native programs without a collector
