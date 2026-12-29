# 0111: Add ard/math and integer limits

## Status

Proposed

## Context

Ard had no mathematics of its own. A program imported Go's `math`, which
is the Go package imported most across the Ard programs it was counted
in: 35 imports, most of them for `MaxInt` and `MinInt`, `Max` and `Min`,
infinity, `Abs`, powers and roots, and rounding. The native target has no
Go to import, so those programs had nothing.

Go's `math.Max`, `Min` and `Abs` take `float64`. Code that wanted the
larger of two integers converted both to a float and back.

The languages Ard draws on:

- Go has the limits as constants (`math.MaxInt`), `min` and `max` as
  builtins over any ordered type, and the rest as functions in `math` on
  `float64`.
- Rust has the limits on the type (`i64::MAX`) and everything else as
  methods on the number (`a.max(b)`, `x.sqrt()`).
- Zig has `std.math.maxInt(T)`, and builtins for most of the rest
  (`@min`, `@max`, `@abs`, `@sqrt`).
- Odin has `max(int)`, builtin `min`, `max` and `abs`, and a `math`
  package for the rest.

## Decision

### Limits are on the type

`T::max` and `T::min` are the largest and smallest value of an integer
type `T`, as a constant of that type. They sit beside `T::from`, `T::try`
and `T::fit`, which are on the type already. The compiler knows their
values, so arithmetic on them that cannot fit is an error where it is
written.

### Everything else is in `ard/math`

A module, as in Go and Odin, and not methods on the number as in Rust.
The programs to be moved over call these as `math::Something(x)` today,
and the module keeps the methods of the built-in number types few.

`min`, `max` and `abs` take any number type, the two arguments of `min`
and `max` being of one type. A number written out takes the type of the
argument beside it (ADR 0108), so `math::max(0, n)` is of the type of `n`.

The rest take and return `Float64`: `sqrt`, `cbrt`, `pow`, `exp`, `log`,
`log2`, `log10`, `hypot`, `mod`, `sin`, `cos`, `tan`, `asin`, `acos`,
`atan`, `atan2`, `floor`, `ceil`, `round` and `trunc`.

`pi`, `e`, `inf` and `nan` are constants, with `is_nan` and `is_inf`.
Negative infinity is `-math::inf`.

### The same on every target

`ard/math` is in the standard library every target shares. A program can
change its imports from Go's `math` before it is built for the native
target.

## Implementation

Ard cannot say "any number type": a type parameter has no ordering. So
`min`, `max`, `abs` and the functions on `Float64` are operations the
compiler supplies. The module declares each, for its signature and its
documentation, with a body that panics; the checker turns a call into a
`MathCall`, which is `ExprMath` in AIR. The Go target lowers it to Go's
`math` and its `min` and `max` builtins, the native target to the C math
library and a comparison, and the interpreter to Go's `math`.

The constants and `is_nan` and `is_inf` are written in Ard. Infinity is
one divided by a zero the compiler cannot see is zero.

## Consequences

- `min` and `max` of integers need no conversion.
- An operation cannot be passed as a value: `math::sqrt` alone is the
  declaration, whose body panics. A function that calls it is passed.
- Not included: `ldexp`, `copysign`, `expm1` and the bits of a float,
  which the same programs use ten times between them.
- `math::abs` of the smallest value of a signed type is that value, as it
  is in Go and C.
- The functions on `Float64` do not take `Float32`.

## Related

- ADR 0108: Give a literal the type that is expected of it
