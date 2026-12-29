# 0117: Order strings byte by byte

## Status

Accepted

## Context

`<`, `<=`, `>` and `>=` were refused on `Str`. A program that sorted text
compared it some other way:

- `ard/json` sorts the names of a struct's fields with a function of its
  own that walks two lists of bytes.
- Cooper's file explorer sorts names with Go's
  `strings::Compare(strings::ToLower(a), strings::ToLower(b)) < 0`, which
  builds only for the Go target.
- ADR 0089 tells a program embedded in Go to import `go:strings` and use
  `strings::Compare(a, b) < 0` to order strings "without changing Ard
  operator semantics".

The back ends already ordered strings. The native runtime has
`ard_str_cmp`, the interpreter has an instruction for each of the four
operators on strings, and Go orders its strings itself. Only the checker
refused them.

The languages Ard draws on:

- Go: `<` on strings, byte by byte; `strings.Compare` as well, which its
  documentation says is "usually clearer and always faster" written with
  the operators.
- Rust: `str` is `Ord`, so `<` works, byte by byte; `a.cmp(&b)` gives an
  `Ordering`.
- Odin: `<` on `string`, byte by byte; `strings.compare` as well.
- Zig: a string is a slice and has no `<`; `std.mem.order(u8, a, b)` and
  `std.mem.lessThan(u8, a, b)`.

None of them orders by language or locale in the core.

## Decision

`<`, `<=`, `>` and `>=` order two strings byte by byte. When one string
begins the other, the shorter comes first. Because UTF-8 keeps the order of
code points, this is also the order of the strings' characters, which
agrees with ADR 0026's order for `Rune`.

A Go type whose underlying type is a string is ordered the same way, as a
Go type over an integer already is.

There is no `compare` method that gives a three-way answer. `sort` takes a
function that returns `Bool`, so the operators are enough for it; a
three-way comparison can be added when something needs one.

Lists of bytes are not ordered by this decision. `tools/sort` and
`ard/json` compare parts of one large list of bytes, and ordering for
those waits on how a part of a list is read (see the backlog's item on
indexed access).

## Implementation

The checker builds `StrLess`, `StrLessEqual`, `StrGreater` and
`StrGreaterEqual`, which lower to the AIR's `ExprLt`, `ExprLte`, `ExprGt`
and `ExprGte`. No back end changed.

The message for an order that a type does not have now names that type,
for every type: `Type Bool does not support < ordering`. It named only
`Str` before.

## Consequences

- Text sorts with `names.sort(fn(a: Str, b: Str) Bool { a < b })` on every
  target, and without case with `to_lower()` on both sides.
- ADR 0089's advice to use `strings::Compare` is no longer needed.
- Capital letters in ASCII sort before small ones, and a string with an
  accented letter sorts after one with the same letter unaccented. A
  program that wants the order of a language needs a library for it.

## Related

- ADR 0026: Add Byte and Rune Primitive Types
- ADR 0089: Interpret AIR for Go embedding
- ADR 0113: Add string methods, join, and writing text into bytes
