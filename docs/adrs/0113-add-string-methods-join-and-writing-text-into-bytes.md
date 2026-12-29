# 0113: Add string methods, Str::join, and writing text into bytes

## Status

Proposed

## Context

A string had thirteen methods: `size`, `at`, `slice`, `bytes`, `runes`,
`is_empty`, `contains`, `starts_with`, `ends_with`, `replace`,
`replace_all`, `trim` and `to_str`. Anything else came from Go's `strings`
package, imported 26 times across the Ard programs that were counted, for
changing case, joining, splitting, repeating, taking off a prefix and
finding a place. Those programs also used Go's `strings.Builder` and
`bytes.Buffer`, 36 times, to put text together.

The native target has no Go to import.

The languages Ard draws on:

- Go has these as functions in `strings`, `strings.Join(list, sep)`, and
  a `strings.Builder` type.
- Rust has them as methods on `str`, `list.join(sep)` as a method on the
  list, and no builder: a `String` grows.
- Zig has functions in `std.mem`, and builds text in an
  `std.ArrayList(u8)`.
- Odin has functions in `strings`, and a `strings.Builder`.

## Decision

### Methods on Str

Where the existing thirteen are: `to_lower`, `to_upper`, `repeat`,
`trim_prefix`, `trim_suffix`, `trim_start`, `trim_end`, `index_of` and
`last_index_of`.

`index_of` and `last_index_of` return a place that may be absent, counted
in bytes. Bytes are what `slice` takes, so a string is cut where something
was found without converting.

`to_lower` and `to_upper` change case for every alphabet that has it, by
Unicode's simple case mapping. The native runtime carries Go's table for
it, generated from Go's `unicode` package, so a string has the same case
on every target.

### Splitting and joining are functions on Str

`Str::split(input, separator)` and `Str::join(parts, separator)`, beside
`Str::from`.

ADR 0026 took the `split` method off strings and said splitting would be
`Str::split(input, delimiter)`, in a prelude module that the later reset
of the standard library (ADR 0034) removed. This restores it as that
decision wrote it. It keeps the pieces that are empty, as Go's does, and
with an empty separator gives the string's characters.

`join` is its counterpart and is written the same way. A method on the
list, as Rust has, was considered and turned down.

### A list of bytes is the builder

There is no builder and no buffer type. A `[Byte]` list grows, has `push`,
`append` and `reserve` (ADR 0107), and becomes a string with `Str::from`.
It gains one method, `write(text)`, which adds the bytes of a string. This
is Rust's and Zig's answer.

### The same on every target

All of it is built in, like the rest of `Str`.

## Implementation

The nine methods, `Str::split` and `Str::join` are one kind of expression in AIR,
`ExprStrOp`, named by its payload; `write` is `ExprListWrite`. The Go
target lowers them to Go's `strings`, the native target to functions of
its runtime, and the interpreter to Go's `strings`.

## Consequences

- `strings` is no longer needed for the calls those programs make, apart
  from `strings.NewReader`, which waits for something to read from.
- White space is Unicode's, for `trim`, `trim_start` and `trim_end`, on
  every target. `trim` on the Go target took off only the space
  character before this, where the native target and the interpreter took
  off all white space; it now agrees with them. A program built for Go
  that relied on a tab or a line ending surviving `trim` changes.
- The interpreter does not turn a list of bytes back into a string with
  `Str::from`, so text built in one cannot be finished there.
- A string cannot be repeated a negative number of times: the program
  stops.

## Related

- ADR 0026: Add Byte and Rune Primitive Types
- ADR 0107: Let lists shrink and take many items at once
- ADR 0111: Add ard/math and integer limits
