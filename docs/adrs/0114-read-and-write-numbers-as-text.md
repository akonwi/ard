# 0114: Read and write numbers as text

## Status

Proposed

## Context

Ard could write a number as text one way, `to_str()` or interpolation,
and could not read one at all. A float was always written with two digits
after the point: `2.5` as `2.50`, and `0.001` as `0.00`, which is a
different number.

Programs imported Go's `strconv` and `fmt` for the rest. Counted across
the Ard programs to be moved to the native target, that was `Atoi` three
times, `ParseUint` in base 16 once, and 22 calls of `Printf`. Of those 22,
21 used `%d`, `%t` or `%s`, which a string with a value written in it
already is. One used `%08x`.

So there was no call for a `Printf`. What was missing was reading a
number, writing one in another base or with chosen digits, and padding.

The languages Ard draws on:

- Go: `strconv.Atoi`, `ParseInt(s, base, bits)`, `ParseFloat`;
  `FormatInt(n, base)`, `FormatFloat(f, 'f', digits, 64)`.
- Rust: `s.parse::<i64>()`, `i64::from_str_radix(s, 16)`; bases and digits
  in format strings, `{:x}` and `{:.3}`.
- Zig: `std.fmt.parseInt(T, s, base)`, `parseFloat`; `{x}` and `{d:.3}`.
- Odin: `strconv.parse_int(s, base)`, `parse_f64`; `%x` and `%.3f`.

All of them write a float, by default, with the fewest digits that read
back as the same number.

## Decision

### A float is written with the digits it needs

`to_str()` of a float, and a float written in a string, give the fewest
digits that read back as the same number: `2.5`, `100`, `0.001`. This
replaces two digits after the point, which lost what came after them. It
is what Go's `%v` writes, exponent and all, on every target.

### `T::parse` reads a number

`T::parse(text)` is a number of type `T`, or nothing. It sits on the type
with `T::from`, `T::try` and `T::fit`. An integer type takes a base from 2
to 36 as `T::parse(text, base: 16)`.

It is nothing when the text is not a number, when anything surrounds the
digits, and when the number does not fit the type: `Byte::parse("300")`
is nothing. An integer of a type with a sign may begin with `-` or `+`.
There is no prefix for a base and no grouping of digits. A float is read
in decimal, with or without an exponent.

### `T::format` writes one another way

`T::format(value, base: n)` for an integer and `T::format(value, digits:
n)` for a float. The base or the count of digits has to be given: with
neither, `to_str()` is the way.

These are functions on the type and not parameters of `to_str`. `to_str`
is the method of the `ToString` trait, which takes nothing; a parameter
on it would be a parameter on every type that has it. On the type, format
and parse read as a pair.

### Padding is a method of a string

`pad_start(width, fill)` and `pad_end(width, fill)`, counted in
characters. With `T::format` they cover what `%08x` did. Go, Zig and Odin
pad only inside format strings, which Ard has not got; the names are
JavaScript's.

### No Printf

A string with values written in it does what a format string does, and is
checked when the program is compiled.

## Implementation

Reading, writing and padding are operations of `ExprStrOp` (ADR 0113).
The Go target and the interpreter use functions added to the runtime
package generated programs carry; the native target has its own in C.
Both are tested against the same program.

## Consequences

- A program that wrote floats and relied on two digits after the point
  now writes more of them, or fewer. `Float64::format(x, digits: 2)` is
  what it had.
- A base outside 2 to 36 gives nothing from `parse` and stops the program
  in `format`, as does a negative count of digits.
- `T::format` of a float does not take a base, nor of an integer a count
  of digits.

## Related

- ADR 0072: Tier Numeric Conversions by Lossiness
- ADR 0113: Add string methods, Str::join, and writing text into bytes
